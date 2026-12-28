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
)

// TestLs_RejectsNegativePagingFlags `ls --offset -1` / `--limit -1` 必须报错：
// 旧实现 `offset>0 || limit>0` 判分页 ⇒ 负数被当「未设置」静默返回全量。
func TestLs_RejectsNegativePagingFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--offset", "-1"}, "--offset"},
		{[]string{"--limit", "-1"}, "--limit"},
	} {
		factory := clientfactory.NewMock(nil, nil)
		cmd := NewCmdLs(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{})
		cmd.SetArgs(tc.args)
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("ls %v 应报错并提及 %s, got %v", tc.args, tc.want, err)
		}
	}
}

// TestCloudGroupList_RejectsNegativePagingFlags `cloud-download-group list` 分页负数必须报错
// （默认 offset=-1 哨兵合法；`-2` / `--limit -1` 静默变全量）。
func TestCloudGroupList_RejectsNegativePagingFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--offset", "-2"}, "--offset"},
		{[]string{"--limit", "-1"}, "--limit"},
	} {
		factory := clientfactory.NewMock(nil, nil)
		cmd := NewCmdCloudGroupList(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
		cmd.SetArgs(tc.args)
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("group list %v 应报错并提及 %s, got %v", tc.args, tc.want, err)
		}
	}
}

// TestIssues_RejectsNegativeLimit `issues --limit -1` 必须报错（旧实现等价 0=全部，静默忽略负数）。
func TestIssues_RejectsNegativeLimit(t *testing.T) {
	t.Parallel()
	factory := clientfactory.NewMock(nil, nil)
	cmd := NewCmdIssues(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{"--limit", "-1"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--limit") {
		t.Fatalf("issues --limit -1 应报错并提及 --limit, got %v", err)
	}
}
