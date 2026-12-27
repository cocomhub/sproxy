// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
)

func TestShareCmd_Usage(t *testing.T) {
	t.Parallel()
	cmd := NewCmdShare(clientfactory.NewMock(nil, nil), cli.IOStreams{}, nil)
	if cmd.Use != "share" {
		t.Errorf("expected Use=share, got %s", cmd.Use)
	}
	if cmd.Short != "文件分享管理" {
		t.Errorf("expected Short=文件分享管理, got %s", cmd.Short)
	}
}

func TestShareCmd_HasSubcommands(t *testing.T) {
	t.Parallel()
	cmd := NewCmdShare(clientfactory.NewMock(nil, nil), cli.IOStreams{}, nil)
	cmds := cmd.Commands()
	names := make(map[string]bool)
	for _, c := range cmds {
		names[c.Name()] = true
	}
	for _, name := range []string{"create", "list", "revoke"} {
		if !names[name] {
			t.Errorf("expected subcommand %s, not found", name)
		}
	}
}

func TestShareCreateCmd_Flags(t *testing.T) {
	t.Parallel()
	cmd := NewCmdShareCreate(clientfactory.NewMock(nil, nil), cli.IOStreams{}, nil)
	f := cmd.Flags()
	ttl, err := f.GetString("ttl")
	if err != nil || ttl != "24h" {
		t.Errorf("expected --ttl default 24h, got %v", ttl)
	}
	maxDL, _ := f.GetInt("max-downloads")
	if maxDL != 0 {
		t.Errorf("expected --max-downloads default 0, got %d", maxDL)
	}
	oneTime, _ := f.GetBool("one-time")
	if oneTime {
		t.Errorf("expected --one-time default false")
	}
}

func TestShareCmd_Integration(t *testing.T) {
	// 不使用 t.Parallel() — 与 cmd_test.go 中其他集成测试保持一致

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// POST 与 GET 共用 /api/shares（集合语义），按方法分派。
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/shares":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"token":"test123","filename":"file.txt","created_at":"2026-07-24T12:00:00Z","expires_at":"2026-07-25T12:00:00Z","max_downloads":0,"downloads":0,"one_time":false}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/shares":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"shares":[{"token":"test123","filename":"file.txt","created_at":"2026-07-24T12:00:00Z","expires_at":"2026-07-25T12:00:00Z","max_downloads":0,"downloads":0,"one_time":false,"expired":false}]}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer ts.Close()

	svc := client.NewFileClient(ts.URL)
	factory := clientfactory.NewMock(svc, nil)

	// 测试 share create
	var buf strings.Builder
	cmd := NewCmdShareCreate(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{"file.txt", "--ttl", "24h"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("share create failed: %v", err)
	}
	if !strings.Contains(buf.String(), "test123") {
		t.Errorf("expected output to contain token, got: %s", buf.String())
	}

	// 测试 share list
	var buf2 strings.Builder
	cmd2 := NewCmdShareList(factory, cli.IOStreams{Out: &buf2, ErrOut: io.Discard})
	cmd2.SetArgs(nil)
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("share list failed: %v", err)
	}
	if !strings.Contains(buf2.String(), "file.txt") {
		t.Errorf("expected output to contain filename, got: %s", buf2.String())
	}
}

func TestShareCmd_Revoke(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" && r.URL.Path == "/api/shares/test123" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true,"message":"分享链接已撤销"}`))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer ts.Close()

	svc := client.NewFileClient(ts.URL)
	factory := clientfactory.NewMock(svc, nil)

	var buf strings.Builder
	cmd := NewCmdShareRevoke(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"test123"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("share revoke failed: %v", err)
	}

	if !strings.Contains(buf.String(), "test123") {
		t.Errorf("expected output to contain token, got: %s", buf.String())
	}
}

func TestShareCreateCmd_ServerError(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/shares" && r.Method == http.MethodPost {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": "internal error"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdShareCreate(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, nil)
	cmd.PersistentFlags().String("server", "", "")
	cmd.Flags().Set("ttl", "24h")
	cmd.SetArgs([]string{"test.txt"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when server returns 500")
	}
}

// TestShareCreate_VolumeURI 卷 URI 寻址：`share create vault:/docs/x.txt` 必须
// ① 剥掉 URI 前缀把纯路径作为 filename；② 把卷名放进请求体 `volume`（外部/加密卷分享依赖它）。
func TestShareCreate_VolumeURI(t *testing.T) {
	var gotBody map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/shares" || r.Method != http.MethodPost {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"tok","filename":"docs/x.txt","created_at":"2026-07-24T12:00:00Z","expires_at":"2026-07-25T12:00:00Z","volume":"vault"}`))
	}))
	defer ts.Close()

	svc := client.NewFileClient(ts.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdShareCreate(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{"vault:/docs/x.txt"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("share create vault:/docs/x.txt: %v", err)
	}
	if got, _ := gotBody["filename"].(string); got != "docs/x.txt" {
		t.Fatalf("filename 应为卷内相对路径 docs/x.txt（服务端 ValidateFilePath 拒绝前导 /）, got %q（请求体 %v）", got, gotBody)
	}
	if got, _ := gotBody["volume"].(string); got != "vault" {
		t.Fatalf("请求体 volume = %q, want vault（外部/加密卷分享必须带卷名）", got)
	}
	if !strings.Contains(buf.String(), "vault") {
		t.Fatalf("输出应显示源卷, got %q", buf.String())
	}
}

// TestShareCreate_ResolvesCurrentDir 锁定相对路径按 `cd` 当前目录解析（与 delete/download/meta 同口径）：
// 此前 share create 直接把 args[0] 当卷内相对路径发给服务端 ⇒ 在子目录里 `share create x.txt`
// 会被解析成卷根 x.txt（或 404「文件不存在」）。
func TestShareCreate_ResolvesCurrentDir(t *testing.T) {
	t.Parallel()
	var gotBody map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/shares" || r.Method != http.MethodPost {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"tok","filename":"docs/x.txt"}`))
	}))
	defer ts.Close()

	svc := client.NewFileClient(ts.URL)
	factory := clientfactory.NewMock(svc, nil)
	st := &state.State{CurrentDir: "docs"}
	var buf strings.Builder
	cmd := NewCmdShareCreate(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, st)
	cmd.SetArgs([]string{"x.txt"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("share create x.txt (cwd=docs): %v", err)
	}
	if got, _ := gotBody["filename"].(string); got != "docs/x.txt" {
		t.Fatalf("相对路径应拼当前目录 docs/x.txt, got %q", got)
	}
}

// TestShareCreate_RejectsInvalidTTL 锁定 `--ttl` 非法/非正必须报错：
// 旧实现 ParseDuration 失败/<=0 时静默回落默认 24h（`--ttl 7d`、笔误、`--ttl 0` 都悄悄变 24h）。
func TestShareCreate_RejectsInvalidTTL(t *testing.T) {
	t.Parallel()
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"tok"}`))
	}))
	defer ts.Close()
	factory := clientfactory.NewMock(client.NewFileClient(ts.URL), nil)
	for _, ttl := range []string{"7d", "abc", "0", "-1h"} {
		cmd := NewCmdShareCreate(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
		cmd.SetArgs([]string{"file.txt", "--ttl", ttl})
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--ttl") {
			t.Fatalf("--ttl %q 应报错并提及 --ttl, got %v", ttl, err)
		}
	}
	if calls != 0 {
		t.Fatalf("非法 --ttl 不应发起请求, calls=%d", calls)
	}
}

// TestShareCreate_RejectsNegativeMaxDownloads 锁定 `--max-downloads <0` 必须报错：
// 旧实现 `>0` 判断会把负数静默变 0（= 不限），与服务端 #2603 拒绝负数的契约不一致。
func TestShareCreate_RejectsNegativeMaxDownloads(t *testing.T) {
	t.Parallel()
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"tok"}`))
	}))
	defer ts.Close()
	factory := clientfactory.NewMock(client.NewFileClient(ts.URL), nil)
	cmd := NewCmdShareCreate(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, nil)
	cmd.SetArgs([]string{"file.txt", "--max-downloads", "-1"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "max-downloads") {
		t.Fatalf("--max-downloads -1 应报错, got %v", err)
	}
	if calls != 0 {
		t.Fatalf("负数 --max-downloads 不应发起请求, calls=%d", calls)
	}
}
