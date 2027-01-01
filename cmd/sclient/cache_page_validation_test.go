// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// TestCachePageFlagsRejectInvalid 锁定 cache files/entries 的 --limit/--offset 显式校验：
// 非法值必须本地报错（旧实现拼进 query 由服务端静默回落默认，用户以为已生效）。
func TestCachePageFlagsRejectInvalid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		which string
		args  []string
		want  string
	}{
		{"files_limit_zero", "files", []string{"p", "--limit", "0"}, "--limit"},
		{"files_limit_neg", "files", []string{"p", "--limit", "-1"}, "--limit"},
		{"files_offset_neg", "files", []string{"p", "--offset", "-1"}, "--offset"},
		{"entries_limit_zero", "entries", []string{"p", "--limit", "0"}, "--limit"},
		{"entries_limit_neg", "entries", []string{"p", "--limit", "-2"}, "--limit"},
		{"entries_offset_neg", "entries", []string{"p", "--offset", "-5"}, "--offset"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ios, _, _ := newCacheTestStreams()
			var cmd = newCmdCacheFiles(fakeFactory{base: "http://127.0.0.1:1"}, ios)
			if tc.which == "entries" {
				cmd = newCmdCacheEntries(fakeFactory{base: "http://127.0.0.1:1"}, ios)
			}
			cmd.SetArgs(tc.args)
			cmd.SetOut(ios.Out)
			cmd.SetErr(ios.ErrOut)
			err := cmd.Execute()
			if err == nil {
				t.Fatalf("%s: 应拒绝非法分页参数", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s: err=%q 应含 %q", tc.name, err.Error(), tc.want)
			}
		})
	}
}
