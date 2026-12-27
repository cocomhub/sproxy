// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"strings"
	"testing"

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
