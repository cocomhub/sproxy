// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// tag_test.go 钉住 `sclient tag` 的客户端合并语义（服务端是**整表覆盖**，
// 故 add/remove 必须在客户端读-改-写）与命令注册。

import (
	"slices"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
)

func TestTagApply(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		cur    []string
		delta  []string
		remove bool
		want   []string
	}{
		{"加标签去重排序", []string{"b"}, []string{"a", "b", "a"}, false, []string{"a", "b"}},
		{"空 delta 保持原样", []string{"x"}, nil, false, []string{"x"}},
		{"删标签", []string{"a", "b", "c"}, []string{"b"}, true, []string{"a", "c"}},
		{"删不存在的标签幂等", []string{"a"}, []string{"z"}, true, []string{"a"}},
		{"空白被忽略", nil, []string{" ", "a", ""}, false, []string{"a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tagApply(tc.cur, tc.delta, tc.remove)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("tagApply = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestTagCmd_Registered 命令族与子命令齐全（含 set/clear 的"整表"语义入口）。
func TestTagCmd_Registered(t *testing.T) {
	t.Parallel()
	ios := cli.IOStreams{}
	cmd := NewCmdTag(clientfactory.NewMock(nil, nil), ios, &state.State{})
	if cmd.Use != "tag" {
		t.Fatalf("Use = %q", cmd.Use)
	}
	names := map[string]bool{}
	for _, c := range cmd.Commands() {
		names[c.Name()] = true
	}
	for _, want := range []string{"show", "add", "remove", "set", "clear"} {
		if !names[want] {
			t.Fatalf("缺少子命令 %q，got %v", want, names)
		}
	}
}
