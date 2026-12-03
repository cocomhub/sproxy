// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// ls_subdir_test.go 钉住「`sclient list --subdir <dir>` 真的生效」
// （2026-12 接线核对：flag 定义了却从未被读取，文档与 help 都承诺可用）。
//
// 缺陷形态：`resolveListSubdir(args)` 只看位置参数 ⇒ 用户传 `--subdir dir1` 时
// `subdir` 解析为 ""，**静默列出当前目录**（无任何提示）；既有测试只断言 flag 存在
// （`Flags().Lookup`），因此长期未被发现。

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
)

// TestResolveListSubdir subdir 解析优先级：flag > 位置参数 > 空。
func TestResolveListSubdir(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		flag string
		args []string
		want string
	}{
		{"仅 flag", "dir1", nil, "dir1"},
		{"仅位置参数", "", []string{"dir2"}, "dir2"},
		{"两者都给：flag 优先", "dir1", []string{"dir2"}, "dir1"},
		{"都没有", "", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := newSubdirTestCmd(t)
			if tc.flag != "" {
				if err := cmd.Flags().Set("subdir", tc.flag); err != nil {
					t.Fatalf("Set flag: %v", err)
				}
			}
			if got := resolveListSubdir(cmd, tc.args); got != tc.want {
				t.Fatalf("resolveListSubdir = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestLsCmd_SubdirFlagReachesServer 执行级：`--subdir dir1` 必须真的作为 subdir 参数
// 打到服务端（否则就是「解析出来但没接线」）。
func TestLsCmd_SubdirFlagReachesServer(t *testing.T) {
	t.Parallel()
	gotSubdir := make(chan string, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/files" {
			http.NotFound(w, r)
			return
		}
		select {
		case gotSubdir <- r.URL.Query().Get("subdir"):
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"files":[],"total":0}`)
	}))
	t.Cleanup(ts.Close)

	factory := clientfactory.NewMock(client.NewFileClient(ts.URL), nil)
	cmd := NewCmdLs(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{})
	cmd.SetArgs([]string{"--subdir", "dir1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("ls --subdir dir1: %v", err)
	}

	select {
	case got := <-gotSubdir:
		// 客户端会把 subdir 规范化为绝对形态（前导 "/"），语义等价。
		if strings.TrimPrefix(got, "/") != "dir1" {
			t.Fatalf("服务端收到的 subdir = %q, want \"dir1\"（flag 未到达 API）", got)
		}
	default:
		t.Fatal("未发出 /api/files 请求")
	}
}

// newSubdirTestCmd 构造仅带 subdir flag 的测试命令（隔离被测解析逻辑）。
func newSubdirTestCmd(t *testing.T) *cobra.Command {
	t.Helper()
	cmd := NewCmdLs(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: io.Discard}, &state.State{})
	return cmd
}
