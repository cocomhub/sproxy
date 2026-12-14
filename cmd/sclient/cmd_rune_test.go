// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/contextcfg"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// ---- testConfigProvider ----

type testConfigProvider struct {
	cfg *client.Config
	err error
}

func (p *testConfigProvider) LoadConfig() (*client.Config, error) {
	return p.cfg, p.err
}

// ---- Search command RunE 测试 ----

func TestSearchCommand_HappyPath(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/files/search" {
			t.Errorf("expected path /api/files/search, got %s", r.URL.Path)
		}
		if r.URL.Query().Get("q") != "report" {
			t.Errorf("expected q=report, got %s", r.URL.Query().Get("q"))
		}
		w.Write([]byte(`{"files":[{"name":"report.pdf","size":100}],"total":1}`))
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdSearch(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"report"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("search command failed: %v", err)
	}
	if !strings.Contains(buf.String(), "report.pdf") {
		t.Errorf("expected output to contain report.pdf, got: %s", buf.String())
	}
}

func TestSearchCommand_NoResults(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"files":[],"total":0}`))
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdSearch(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"nonexistent"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("search command failed: %v", err)
	}
	if !strings.Contains(buf.String(), "no files found") {
		t.Errorf("expected 'no files found' message, got: %s", buf.String())
	}
}

func TestSearchCommand_ServerError(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal error", http.StatusInternalServerError)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdSearch(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{"keyword"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when server returns 500")
	}
}

// ---- Mv command RunE 测试 ----

func TestMvCommand_HappyPath(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files/stat":
			w.Header().Set("X-File-Checksum", "abc123")
			w.Header().Set("X-File-Size", "5")
			w.Header().Set("X-File-IsDir", "false")
			w.WriteHeader(http.StatusOK)
		case "/rename":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"message":"renamed"}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdMv(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, st)
	cmd.SetArgs([]string{"old.txt", "new.txt"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mv command failed: %v", err)
	}
	if !strings.Contains(buf.String(), "已重命名") {
		t.Errorf("expected rename success message, got: %s", buf.String())
	}
}

func TestMvCommand_ServerError(t *testing.T) {
	t.Parallel()
	// 真造「服务端错误」：stat 成功（拿到 checksum），但 **rename 返回 500**。
	// 此前 mock 对所有路径都回 200 且 `_ = cmd.Execute()` —— 名为 ServerError 却从未
	// 产生错误，断言也没有，等于不测。
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rename" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"success":false,"message":"rename boom"}`))
			return
		}
		w.Header().Set("X-File-Checksum", "abc123")
		w.Header().Set("X-File-Size", "5")
		w.Header().Set("X-File-IsDir", "false")
		w.WriteHeader(http.StatusOK)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdMv(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, st)
	cmd.SetArgs([]string{"old.txt", "new.txt"})
	if err := cmd.Execute(); err == nil {
		t.Fatalf("rename 500 时 mv 必须返回错误（输出=%q）", buf.String())
	}
	if strings.Contains(buf.String(), "已重命名") {
		t.Fatalf("失败时不得打印成功文案，got %q", buf.String())
	}
}

// ---- Stat command 文件元信息迁移至 meta（见 meta_test.go） ----

// ---- Batch-delete command RunE 测试 ----

func TestBatchDeleteCommand(t *testing.T) {
	t.Parallel()
	// Create a local file for checksum computation by batch-delete
	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "a.txt")
	if err := os.WriteFile(srcFile, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/files/stat" {
			// Return the actual checksum of "hello"
			w.Header().Set("X-File-Checksum", "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824")
			w.Header().Set("X-File-Size", "5")
			w.Header().Set("X-File-IsDir", "false")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"Success":true,"Message":"deleted"}`))
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdBatchDelete(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, st)
	cmd.SetArgs([]string{srcFile})
	_ = cmd.Execute()
}

func TestBatchDeleteCommand_AllFail(t *testing.T) {
	t.Parallel()
	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "a.txt")
	if err := os.WriteFile(srcFile, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/files/stat" {
			w.Header().Set("X-File-Checksum", "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824")
			w.Header().Set("X-File-Size", "5")
			w.Header().Set("X-File-IsDir", "false")
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "delete failed", http.StatusInternalServerError)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdBatchDelete(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, st)
	cmd.SetArgs([]string{srcFile})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when all deletes fail")
	}
}

// ---- Archive command RunE 测试 ----

func TestArchiveCommand(t *testing.T) {
	t.Parallel()
	dst := filepath.Join(t.TempDir(), "out.tar.gz")

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("fake archive data"))
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdArchive(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"-o", dst, "test.txt"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("archive command failed: %v", err)
	}
}

func TestArchiveCommand_ServerError(t *testing.T) {
	t.Parallel()
	dst := filepath.Join(t.TempDir(), "out.tar.gz")

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "server error", http.StatusInternalServerError)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdArchive(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"-o", dst, "test.txt"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when server returns 500")
	}
}

// ---- Archive-dir command RunE 测试 ----

func TestArchiveDirCommand_HappyPath(t *testing.T) {
	t.Parallel()
	dst := filepath.Join(t.TempDir(), "backup.tar.gz")

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("fake archive data"))
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdArchiveDir(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"-o", dst, "mydir"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("archive-dir command failed: %v", err)
	}
}

func TestArchiveDirCommand_ServerError(t *testing.T) {
	t.Parallel()
	dst := filepath.Join(t.TempDir(), "backup.tar.gz")

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "server error", http.StatusInternalServerError)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdArchiveDir(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"-o", dst, "mydir"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when server returns 500")
	}
}

// ---- Genkey 测试已迁移到 genkey_test.go ----
// TestGenkeyCommand 已移除，使用 TestNewCmdGenkey 替代

// ---- Version 测试已迁移到新工厂函数 ----
// TestVersionCommand_Run 已移除，版本命令不再通过 rootCmd 注册

func TestTunnelCommand_MissingKey(t *testing.T) {
	t.Parallel()
	svc := client.NewFileClient("http://127.0.0.1:18083")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdTunnel(factory, cli.IOStreams{ErrOut: io.Discard})
	cmd.SetArgs([]string{"http://example.com"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when tunnel_key is missing")
	}
}

func TestTunnelCommand_WithConfigKey(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tunnel" {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"status":200}`))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL, client.WithTunnel(testutil.TestAccessKey(), testutil.TestKey()))
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdTunnel(factory, cli.IOStreams{ErrOut: &buf, Out: &buf})
	cmd.SetArgs([]string{"http://any-host.local/data"})
	err := cmd.Execute()
	if err != nil && strings.Contains(err.Error(), "tunnel_key") {
		t.Errorf("unexpected missing key error after config: %v", err)
	}
}

func TestTunnelCommand_HeaderFlag(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL, client.WithTunnel(testutil.TestAccessKey(), testutil.TestKey()))
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdTunnel(factory, cli.IOStreams{ErrOut: &buf, Out: &buf})
	cmd.SetArgs([]string{"-H", "X-Custom: value", "http://example.com/data"})
	err := cmd.Execute()
	if err != nil && strings.Contains(err.Error(), "tunnel_key") {
		t.Errorf("unexpected missing key error: %v", err)
	}
}

func TestTunnelCommand_MethodFlag(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL, client.WithTunnel(testutil.TestAccessKey(), testutil.TestKey()))
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdTunnel(factory, cli.IOStreams{ErrOut: &buf, Out: &buf})
	cmd.SetArgs([]string{"-X", "POST", "http://example.com/data"})
	err := cmd.Execute()
	if err != nil && strings.Contains(err.Error(), "tunnel_key") {
		t.Errorf("unexpected missing key error: %v", err)
	}
}

func TestTunnelCommand_DataFlag(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL, client.WithTunnel(testutil.TestAccessKey(), testutil.TestKey()))
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdTunnel(factory, cli.IOStreams{ErrOut: &buf, Out: &buf})
	cmd.SetArgs([]string{"-d", `{"key":"val"}`, "http://example.com/data"})
	err := cmd.Execute()
	if err != nil && strings.Contains(err.Error(), "tunnel_key") {
		t.Errorf("unexpected missing key error: %v", err)
	}
}

func TestTunnelCommand_ErrorOnNoTunnelKey(t *testing.T) {
	t.Parallel()
	svc := client.NewFileClient("http://127.0.0.1:18083")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdTunnel(factory, cli.IOStreams{ErrOut: io.Discard})
	cmd.SetArgs([]string{"http://example.com/data"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when tunnel_key is missing")
	}
}

// ---- Batch-rename command RunE 测试 ----

func TestBatchRenameCommand_AllSuccess(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// batch-rename 先 stat 获取 checksum
		if r.URL.Path == "/api/files/stat" || r.Method == "HEAD" {
			w.Header().Set("X-File-Checksum", "abc123def456")
			w.Header().Set("X-File-Size", "42")
			w.Header().Set("X-File-IsDir", "false")
			w.WriteHeader(http.StatusOK)
			return
		}
		// 然后 POST /api/batch/rename：响应必须是 {"results":[...]} 格式，否则客户端
		// 解析不到 Results，所有操作都会显示"服务端未返回结果"而失败
		w.Header().Set("Content-Type", "application/json")
		var req client.BatchRenameRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		results := make([]client.BatchOperationResult, 0, len(req.Operations))
		for _, op := range req.Operations {
			results = append(results, client.BatchOperationResult{Filename: op.To, Success: true, Message: "renamed"})
		}
		json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdBatchRename(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"old1.txt", "new1.txt", "old2.txt", "new2.txt"})
	err := cmd.Execute()
	if err != nil {
		t.Fatalf("batch-rename command failed: %v", err)
	}
}

func TestBatchRenameCommand_StatFails(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdBatchRename(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard})
	cmd.SetArgs([]string{"old.txt", "new.txt"})
	// 断言**必须有错误**：此前是 `if err != nil { t.Logf(...) }` ⇒ 成功也算通过
	// （而 stat 404 时必须失败，否则批量重命名会对不存在的文件报成功）。
	if err := cmd.Execute(); err == nil {
		t.Fatalf("stat 404 时 batch-rename 必须失败，输出=%q", buf.String())
	}
}

func TestBatchRenameCommand_OddArgs(t *testing.T) {
	t.Parallel()
	cmd := NewCmdBatchRename(clientfactory.NewMock(nil, nil), cli.IOStreams{ErrOut: io.Discard})
	cmd.SetArgs([]string{"old.txt", "new.txt", "orphan.txt"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error for odd number of args")
	}
}

// ---- 补充 error path 测试 ----

func TestUploadCommand_ServerError(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "test.txt")
	if err := os.WriteFile(srcFile, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "server error", http.StatusInternalServerError)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdUpload(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, st)
	cmd.SetArgs([]string{srcFile})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when server returns 500")
	}
}

func TestDownloadCommand_ServerError(t *testing.T) {
	t.Parallel()
	dst := filepath.Join(t.TempDir(), "out.txt")

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdDownload(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, st)
	cmd.SetArgs([]string{"test.txt", dst})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when server returns 404")
	}
}

func TestDeleteCommand_ServerError(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Stat returns OK, Delete returns error
		if r.URL.Path == "/api/files/stat" {
			w.Header().Set("X-File-Checksum", "abc123")
			w.Header().Set("X-File-Size", "5")
			w.Header().Set("X-File-IsDir", "false")
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "delete failed", http.StatusInternalServerError)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdDelete(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, st)
	cmd.SetArgs([]string{"/test.txt"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when delete returns 500")
	}
}

func TestListCommand_ServerError(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal error", http.StatusInternalServerError)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdLs(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, st)
	cmd.SetArgs(nil)
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when server returns 500")
	}
}

// ---- Config command error paths ----

func TestConfigCommand_UnknownSubcommand(t *testing.T) {
	t.Parallel()
	cfgSvc := &cliConfigProvider{cfgFile: filepath.Join(t.TempDir(), "config.yaml")}

	var buf strings.Builder
	cmd := NewCmdConfig(nil, cli.IOStreams{ErrOut: &buf}, new(string), cfgSvc)
	cmd.SetArgs([]string{"unknown"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error for unknown subcommand")
	}
}

func TestConfigCommand_SetMissingValue(t *testing.T) {
	t.Parallel()
	cfgSvc := &cliConfigProvider{cfgFile: filepath.Join(t.TempDir(), "config.yaml")}

	var buf strings.Builder
	cmd := NewCmdConfig(nil, cli.IOStreams{ErrOut: &buf}, new(string), cfgSvc)
	cmd.SetArgs([]string{"set", "server_url"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when set has no value")
	}
}

// ---- Pwd command（已迁移）----

func TestPwdCommand(t *testing.T) {
	t.Parallel()
	var buf strings.Builder
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdPwd(st, cli.IOStreams{Out: &buf})

	cmd.SetArgs(nil)
	cmd.Run(cmd, nil)

	if !strings.Contains(buf.String(), "/") {
		t.Errorf("expected pwd to output '/', got: %s", buf.String())
	}
}

func TestPwdCommand_WithCurrentDir(t *testing.T) {
	t.Parallel()
	var buf strings.Builder
	st := &state.State{CurrentDir: "subdir"}
	cmd := NewCmdPwd(st, cli.IOStreams{Out: &buf})

	cmd.SetArgs(nil)
	cmd.Run(cmd, nil)

	if !strings.Contains(buf.String(), "subdir") {
		t.Errorf("expected pwd to contain 'subdir', got: %s", buf.String())
	}
}

// ---- Mkdir command（已迁移）----

func TestMkdirCommand_HappyPath(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mkdir" {
			t.Errorf("expected path /mkdir, got %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"success":true,"message":"created"}`))
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdMkdir(factory, cli.IOStreams{Out: &buf}, st)

	cmd.SetArgs([]string{"newdir"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mkdir command failed: %v", err)
	}
	if !strings.Contains(buf.String(), "目录已创建") {
		t.Errorf("expected success message, got: %s", buf.String())
	}
}

func TestMkdirCommand_ServerError(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "server error", http.StatusInternalServerError)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf, errBuf strings.Builder
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdMkdir(factory, cli.IOStreams{Out: &buf, ErrOut: &errBuf}, st)

	cmd.SetArgs([]string{"newdir"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when server returns 500")
	}
}

// ---- Cd command（已迁移）----

func TestCdCommand_PrintCurrent(t *testing.T) {
	t.Parallel()
	var buf strings.Builder
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdCd(st, cli.IOStreams{Out: &buf})

	cmd.SetArgs(nil)
	_ = cmd.RunE(cmd, nil)

	if !strings.Contains(buf.String(), "/") {
		t.Errorf("expected cd output '/', got: %s", buf.String())
	}
}

func TestCdCommand_WithCurrentDir(t *testing.T) {
	t.Parallel()
	var buf strings.Builder
	st := &state.State{CurrentDir: "subdir"}
	cmd := NewCmdCd(st, cli.IOStreams{Out: &buf})

	cmd.SetArgs(nil)
	_ = cmd.RunE(cmd, nil)

	if !strings.Contains(buf.String(), "subdir") {
		t.Errorf("expected cd output '/subdir', got: %s", buf.String())
	}
}

func TestCdCommand_ChangeToSubdir(t *testing.T) {
	t.Parallel()
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdCd(st, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{"newdir"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cd command failed: %v", err)
	}
	if st.CurrentDir != "newdir" {
		t.Fatalf("expected currentDir 'newdir', got %q", st.CurrentDir)
	}
}

func TestCdCommand_ChangeToRoot(t *testing.T) {
	t.Parallel()
	st := &state.State{CurrentDir: "subdir"}
	cmd := NewCmdCd(st, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{"/"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cd command failed: %v", err)
	}
	if st.CurrentDir != "" {
		t.Fatalf("expected currentDir '', got %q", st.CurrentDir)
	}
}

func TestCdCommand_ChangeToParent(t *testing.T) {
	t.Parallel()
	st := &state.State{CurrentDir: "subdir"}
	cmd := NewCmdCd(st, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{".."})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cd command failed: %v", err)
	}
	if st.CurrentDir != "" {
		t.Fatalf("expected currentDir '', got %q", st.CurrentDir)
	}
}

func TestCdCommand_ChangeToParentFromNested(t *testing.T) {
	t.Parallel()
	st := &state.State{CurrentDir: "a/b/c"}
	cmd := NewCmdCd(st, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{".."})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cd command failed: %v", err)
	}
	if st.CurrentDir != "a/b" {
		t.Fatalf("expected currentDir 'a/b', got %q", st.CurrentDir)
	}
}

func TestCdCommand_ChangeToDot(t *testing.T) {
	t.Parallel()
	st := &state.State{CurrentDir: "subdir"}
	cmd := NewCmdCd(st, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{"."})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cd command failed: %v", err)
	}
	if st.CurrentDir != "subdir" {
		t.Fatalf("expected currentDir 'subdir', got %q", st.CurrentDir)
	}
}

func TestCdCommand_InvalidPath(t *testing.T) {
	t.Parallel()
	var errBuf strings.Builder
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdCd(st, cli.IOStreams{Out: io.Discard, ErrOut: &errBuf})
	cmd.SetArgs([]string{"../outside"})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("越界路径应返回错误（非零退出码）")
	}
	// 保留稳定 stderr 文案（脚本可依赖）；同时返回错误。
	if !strings.Contains(errBuf.String(), "无效的路径") {
		t.Errorf("expected error message '无效的路径' on stderr, got %q", errBuf.String())
	}
	if st.CurrentDir != "" {
		t.Fatalf("expected currentDir to remain unchanged '', got %q", st.CurrentDir)
	}
}

func TestCdCommand_FromRootToParent(t *testing.T) {
	t.Parallel()
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdCd(st, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{".."})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cd command failed: %v", err)
	}
	if st.CurrentDir != "" {
		t.Fatalf("expected currentDir '', got %q", st.CurrentDir)
	}
}

func TestCdCommand_ChangeToNested(t *testing.T) {
	t.Parallel()
	st := &state.State{CurrentDir: "subdir"}
	cmd := NewCmdCd(st, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{"nested"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cd command failed: %v", err)
	}
	if st.CurrentDir != "subdir/nested" {
		t.Fatalf("expected currentDir 'subdir/nested', got %q", st.CurrentDir)
	}
}

func TestCdCommand_CleanDots(t *testing.T) {
	t.Parallel()
	st := &state.State{CurrentDir: ""}
	cmd := NewCmdCd(st, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard})
	cmd.SetArgs([]string{"././subdir"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cd command failed: %v", err)
	}
	if st.CurrentDir != "subdir" {
		t.Fatalf("expected currentDir 'subdir', got %q", st.CurrentDir)
	}
}

// ---- resolveOutputPath 测试 ----

func TestResolveOutputPath_SpecifiedFile(t *testing.T) {
	t.Parallel()
	got, err := resolveOutputPath("http://example.com/data/file.txt", "/tmp/out.txt", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "/tmp/out.txt" {
		t.Errorf("expected /tmp/out.txt, got %s", got)
	}
}

func TestResolveOutputPath_FromURLPath(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()

	got, err := resolveOutputPath("http://example.com/data/report.pdf", "", baseDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != filepath.Join(baseDir, "report.pdf") {
		t.Errorf("expected %s, got %s", filepath.Join(baseDir, "report.pdf"), got)
	}
}

func TestResolveOutputPath_RootPathDefaultsToIndexHTML(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()

	got, err := resolveOutputPath("http://example.com/", "", baseDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != filepath.Join(baseDir, "index.html") {
		t.Errorf("expected %s, got %s", filepath.Join(baseDir, "index.html"), got)
	}
}

func TestResolveOutputPath_InvalidURL(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()

	_, err := resolveOutputPath("://invalid-url\t", "", baseDir)
	if err == nil {
		t.Error("expected error for invalid URL")
	}
}

func TestResolveOutputPath_ConflictAppendsSuffix(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()

	// Create a file that conflicts
	conflict := filepath.Join(baseDir, "data.txt")
	if err := os.WriteFile(conflict, []byte("existing"), 0644); err != nil {
		t.Fatal(err)
	}

	got, err := resolveOutputPath("http://example.com/data.txt", "", baseDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	expected := filepath.Join(baseDir, "data.txt.1")
	if got != expected {
		t.Errorf("expected %s, got %s", expected, got)
	}
}

// ---- Config show RunE 测试 ----
// 注意：config 命令有 remote 子命令，直接调用 SetArgs 会被 cobra 解析为子命令查找
// 因此测试直接调用 RunE 函数

func TestConfigShowCmd_Integration(t *testing.T) {
	t.Parallel()
	// 统一 context：config show 从 config.yaml 合成视图读取。
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	ccfg := contextcfg.NewDefault()
	ccfg.CurrentContext = "sg"
	ccfg.Environments = append(ccfg.Environments, &contextcfg.Environment{Name: "sg", ServerURL: "http://test:18083"})
	ccfg.Users = append(ccfg.Users, &contextcfg.User{Name: "sg"})
	ccfg.Contexts = append(ccfg.Contexts, &contextcfg.Context{Name: "sg", Environment: "sg", User: "sg"})
	if err := contextcfg.Save(ccfg, cfgPath); err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	cmd := NewCmdConfig(clientfactory.NewMock(nil, nil), cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &cfgPath, &cliConfigProvider{cfgFile: cfgPath})
	err := cmd.RunE(cmd, []string{"show"})
	if err != nil {
		t.Fatalf("config show command failed: %v", err)
	}
	if !strings.Contains(buf.String(), "http://test:18083") {
		t.Errorf("expected output to contain server URL, got: %s", buf.String())
	}
}
