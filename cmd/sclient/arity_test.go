// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cli"
)

// TestDownload_RejectsExtraArgs 锁定「download 3+ 参数不再被静默忽略」：
// 此前 MinimumNArgs(1) + 只读 args[0]/args[1] ⇒ 多余参数静默丢弃（用户以为批量下载）。
func TestDownload_RejectsExtraArgs(t *testing.T) {
	t.Parallel()
	cmd := NewCmdDownload(nil, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{"a.txt", "b.txt", "c.txt"})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("3+ 参数必须报错（不静默忽略）")
	}
	if !strings.Contains(err.Error(), "-r") {
		t.Fatalf("错误应指路 `download <远端目录> <本地目录> -r`，实得: %v", err)
	}
}

// TestBackup_RejectsExtraArgs backup 只接受 <卷> [目标文件]；3+ 参数必须报错。
func TestBackup_RejectsExtraArgs(t *testing.T) {
	t.Parallel()
	cmd := NewCmdBackup(nil, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{"v1", "dest.tar", "extra"})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("3+ 参数必须报错")
	}
}
