// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
)

// TestJobsFlag_MustBePositive 锁定 `--jobs` 显式取值必须 >= 1：
// `--jobs 0` / `-1` 此前静默按串行跑（还会触发「可用 --jobs 4」的提示，自相矛盾）。
func TestJobsFlag_MustBePositive(t *testing.T) {
	t.Parallel()
	ios := cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}
	for _, bad := range []string{"0", "-1"} {
		st := &state.State{}
		up := NewCmdUpload(nil, ios, st)
		up.SetArgs([]string{"--jobs", bad, "somefile.bin"})
		if err := up.Execute(); err == nil || !strings.Contains(err.Error(), "--jobs") {
			t.Fatalf("upload --jobs %s 应被拒：%v", bad, err)
		}
		dn := NewCmdDownload(nil, ios, &state.State{})
		dn.SetArgs([]string{"--jobs", bad, "a.bin", "out.bin"})
		if err := dn.Execute(); err == nil || !strings.Contains(err.Error(), "--jobs") {
			t.Fatalf("download --jobs %s 应被拒：%v", bad, err)
		}
	}
	// 默认（未显式设置）不校验；显式 1 合法。
	st := &state.State{}
	up := NewCmdUpload(clientfactory.NewMock(client.NewFileClient("http://127.0.0.1:1"), nil), ios, st)
	up.SetArgs([]string{"--jobs", "1", "somefile.bin"})
	// 这一步会因文件不存在而报错，但不应是 --jobs 的错。
	if err := up.Execute(); err != nil && strings.Contains(err.Error(), "--jobs") {
		t.Fatalf("--jobs 1 应合法：%v", err)
	}
}

// TestNegativeChunkFlagsRejected 锁定分块参数的负数取值被拒：
// 0 是「用默认」哨兵（`--chunk-size 0` 自动、`--concurrency 0` 默认 4），但负数此前被 `>0`
// 判断静默回落到默认（用户以为设了值）。
func TestNegativeChunkFlagsRejected(t *testing.T) {
	t.Parallel()
	ios := cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}
	st := &state.State{}
	up := NewCmdUpload(nil, ios, st)
	up.SetArgs([]string{"--chunked", "--chunk-size", "-1", "somefile.bin"})
	if err := up.Execute(); err == nil || !strings.Contains(err.Error(), "chunk-size") {
		t.Fatalf("upload --chunk-size -1 应被拒：%v", err)
	}
	dn := NewCmdDownload(nil, ios, &state.State{})
	dn.SetArgs([]string{"--chunked", "--concurrency", "-2", "a.bin", "out.bin"})
	if err := dn.Execute(); err == nil || !strings.Contains(err.Error(), "concurrency") {
		t.Fatalf("download --concurrency -2 应被拒：%v", err)
	}
	// 0 仍合法（= 默认），不应报负数错。
	dn2 := NewCmdDownload(nil, ios, &state.State{})
	dn2.SetArgs([]string{"--concurrency", "0", "a.bin", "out.bin"})
	if err := dn2.Execute(); err == nil {
		t.Fatal("缺 --chunked 应报错（chunk-only）")
	} else if strings.Contains(err.Error(), "不能为负数") {
		t.Fatalf("0 不应被判为负数：%v", err)
	}
}

// TestShouldSuggestJobs 锁定「可用 --jobs 4」提示只在用户**未显式**设置 `--jobs` 时出现：
// 显式 `--jobs 1` 是用户的选择（带宽/配额可控）⇒ 不再反向安利（此前会自相矛盾地提示）。
func TestShouldSuggestJobs(t *testing.T) {
	t.Parallel()
	newCmd := func(changed bool) *cobra.Command {
		c := &cobra.Command{}
		c.Flags().Int("jobs", 1, "")
		if changed {
			_ = c.Flags().Set("jobs", "1")
		}
		return c
	}
	if !shouldSuggestJobs(newCmd(false), 1, 2) {
		t.Fatal("未显式设置 + 串行 + 多文件 ⇒ 应提示")
	}
	if shouldSuggestJobs(newCmd(true), 1, 2) {
		t.Fatal("显式 --jobs 1 不应再提示")
	}
	if shouldSuggestJobs(newCmd(false), 4, 2) {
		t.Fatal("已并发不提示")
	}
	if shouldSuggestJobs(newCmd(false), 1, 1) {
		t.Fatal("单文件不提示")
	}
}
