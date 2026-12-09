// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
)

// stubStatCfg 是 ConfigProvider 的最小替身（stat 只读 ServerURL）。
type stubStatCfg struct{}

func (stubStatCfg) LoadConfig() (*client.Config, error) {
	return &client.Config{ServerURL: "https://127.0.0.1:1"}, nil
}

// TestStat_RejectsFilePath 锁定「stat 不静默忽略文件参数」：
// 曾传入 filename 却只打印 client 状态（用户以为查了该文件）。文件元信息在 `meta`。
func TestStat_RejectsFilePath(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	cmd := NewCmdStat(nil, cli.IOStreams{Out: &out, ErrOut: &errOut}, stubStatCfg{})
	cmd.SetArgs([]string{"a.mp4"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil {
		t.Fatalf("stat <file> 必须报错并指路 meta，实际无错误；输出=%q", out.String())
	}
	if !strings.Contains(err.Error(), "sclient meta a.mp4") {
		t.Fatalf("错误必须指路 `sclient meta a.mp4`，实得: %v", err)
	}
}

// TestStat_NoArgsPrintsClientState 无参仍显示本地 client 状态（既有行为零回归）。
func TestStat_NoArgsPrintsClientState(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	cmd := NewCmdStat(nil, cli.IOStreams{Out: &out, ErrOut: io.Discard}, stubStatCfg{})
	cmd.SetArgs(nil)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("stat 无参不应报错: %v", err)
	}
	if !strings.Contains(out.String(), "server_url:") {
		t.Fatalf("应输出 client 状态，实得: %q", out.String())
	}
}
