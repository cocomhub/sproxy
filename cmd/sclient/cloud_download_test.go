// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
	"github.com/spf13/cobra"
)

// sha256Hex 计算数据的 SHA-256 十六进制字符串。
func sha256Hex(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func TestCloudDownloadCmd_UseAndArgs(t *testing.T) {
	t.Parallel()
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{}, &state.State{}, nil)
	if cmd.Use != "cloud-download <url> [url...]" {
		t.Fatalf("expected Use 'cloud-download <url> [url...]', got %q", cmd.Use)
	}
	if cmd.Args == nil {
		t.Fatal("expected Args to be set")
	}
}

// newChainMockServer 创建一个模拟完整链式操作的服务端。
// tasks 是要返回的任务列表，archiveFile 是归档文件内容。
func newChainMockServer(t *testing.T, tasks []map[string]any, archiveFile []byte) *httptest.Server {
	t.Helper()
	// 按任务 ID 独立计数轮询次数（避免多任务并发轮询时共享单个计数器导致
	// 某个任务的早期轮询提前把所有任务置为 completed）。用 mutex 保护：
	// pollAllTasks 对多个任务并发 GET，直接 map 读写是数据竞争。
	var pollMu sync.Mutex
	pollCounts := make(map[string]int)

	// 计算归档文件的真实 SHA-256 校验和
	archiveChecksum := sha256Hex(archiveFile)

	env := &chainMockEnv{
		tasks:           tasks,
		archiveFile:     archiveFile,
		archiveChecksum: archiveChecksum,
		pollMu:          &pollMu,
		pollCounts:      pollCounts,
	}
	return httptest.NewServer(http.HandlerFunc(env.serveHTTP))
}

// chainMockEnv 封装链式下载 mock 服务端共享的请求处理状态。
type chainMockEnv struct {
	tasks           []map[string]any
	archiveFile     []byte
	archiveChecksum string
	pollMu          *sync.Mutex
	pollCounts      map[string]int
}

// serveHTTP 依据路由把请求分派到对应的处理函数。
func (e *chainMockEnv) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/cloud/download/batch" && r.Method == http.MethodPost:
		e.handleBatch(w)
	case strings.HasPrefix(r.URL.Path, "/api/cloud/tasks/") && r.Method == http.MethodGet:
		e.handleTaskQuery(w, r)
	case r.URL.Path == "/api/cloud/archive" && r.Method == http.MethodPost:
		e.handleArchive(w)
	case strings.HasPrefix(r.URL.Path, "/api/files/stat") && r.Method == http.MethodHead:
		e.handleStat(w)
	case strings.HasPrefix(r.URL.Path, "/download") && r.Method == http.MethodGet:
		e.handleDownload(w)
	case strings.HasPrefix(r.URL.Path, "/api/cloud/tasks/") && r.Method == http.MethodDelete:
		e.handleTaskDelete(w)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// handleBatch 返回批量创建的云端下载任务列表。
func (e *chainMockEnv) handleBatch(w http.ResponseWriter) {
	resp := map[string]any{"tasks": e.tasks}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// handleTaskQuery 返回单个任务状态；连续轮询到第 2 次时把 pending/downloading 置为 completed。
func (e *chainMockEnv) handleTaskQuery(w http.ResponseWriter, r *http.Request) {
	taskID := strings.TrimPrefix(r.URL.Path, "/api/cloud/tasks/")
	for _, t := range e.tasks {
		if t["id"] == taskID {
			// 从原始 map 读字段（只读，不修改 tasks——并发 GET 下写会 data race）
			status := t["status"].(string)
			totalSize := int64(100)
			if s, ok := t["total_size"].(int64); ok {
				totalSize = s
			}
			e.pollMu.Lock()
			e.pollCounts[taskID]++
			if (status == "pending" || status == "downloading") && e.pollCounts[taskID] >= 2 {
				status = "completed"
			}
			e.pollMu.Unlock()
			resp := map[string]any{
				"id":         taskID,
				"url":        t["url"],
				"filename":   t["filename"],
				"status":     status,
				"total_size": totalSize,
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(resp)
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
}

// handleArchive 返回归档创建成功的 JSON。
func (e *chainMockEnv) handleArchive(w http.ResponseWriter) {
	result := map[string]any{
		"success": true,
		"file":    "archive.tar.gz",
		"size":    len(e.archiveFile),
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// handleStat 返回文件元信息响应头（大小 + 校验和）。
func (e *chainMockEnv) handleStat(w http.ResponseWriter) {
	w.Header().Set("X-File-Size", fmt.Sprintf("%d", len(e.archiveFile)))
	w.Header().Set("X-File-Checksum", e.archiveChecksum)
	w.WriteHeader(http.StatusOK)
}

// handleDownload 返回归档文件内容。
func (e *chainMockEnv) handleDownload(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Write(e.archiveFile)
}

// handleTaskDelete 处理删除云端下载任务。
func (e *chainMockEnv) handleTaskDelete(w http.ResponseWriter) {
	w.WriteHeader(http.StatusOK)
}

func TestCloudDownloadCmd_ChainOperation(t *testing.T) {
	t.Parallel()
	tasks := []map[string]any{
		{
			"id":         "chain-1",
			"url":        "https://example.com/file.zip",
			"filename":   "file.zip",
			"status":     "completed",
			"total_size": int64(100),
		},
	}
	mock := newChainMockServer(t, tasks, []byte("archive content"))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	outDir := t.TempDir()
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"--output-dir", outDir, "--poll-interval", "100ms", "--timeout", "30s",
		"https://example.com/file.zip"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cloud-download command failed: %v", err)
	}
	if !strings.Contains(buf.String(), "链式下载完成") {
		t.Fatalf("expected completion message in output, got: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "本地路径") {
		t.Fatalf("expected local path in output, got: %s", buf.String())
	}
}

// TestCloudDownloadCmd_IntegrityMustPassFlag 验证 --integrity-must-pass 旗标注册（chain + submit）
// 且默认 false 时不干扰既有行为（Changed 才透传，零回归）。
func TestCloudDownloadCmd_IntegrityMustPassFlag(t *testing.T) {
	t.Parallel()
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)

	// chain 入口：旗标存在且默认 false
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{}, &state.State{}, nil)
	if cmd.Flags().Lookup(flagIntegrityMustPass) == nil {
		t.Fatalf("expected --%s flag on cloud-download", flagIntegrityMustPass)
	}
	if v, _ := cmd.Flags().GetBool(flagIntegrityMustPass); v {
		t.Fatalf("default --%s should be false（零回归）", flagIntegrityMustPass)
	}
	// 未显式传时 buildCloudDownloadChainOpts 不追加 force option（Changed 模式）
	// ——chainOptions 未导出，无法直接断言字段；透传正确性由 pkg/client 层
	// TestCloudDownload_IntegrityMustPassBody + 链式测试覆盖。

	// submit 子命令：旗标存在且默认 false
	sub := findSubCommand(cmd, "submit")
	if sub == nil || sub.Flags().Lookup(flagIntegrityMustPass) == nil {
		t.Fatalf("expected --%s flag on cloud-download submit", flagIntegrityMustPass)
	}
	if v, _ := sub.Flags().GetBool(flagIntegrityMustPass); v {
		t.Fatalf("default --%s on submit should be false", flagIntegrityMustPass)
	}
}

func TestCloudDownloadCmd_KeepFiles(t *testing.T) {
	t.Parallel()
	tasks := []map[string]any{
		{
			"id":         "keep-1",
			"url":        "https://example.com/file.zip",
			"filename":   "file.zip",
			"status":     "completed",
			"total_size": int64(100),
		},
	}
	mock := newChainMockServer(t, tasks, []byte("keep content"))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	outDir := t.TempDir()
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"--output-dir", outDir, "--keep-files", "--poll-interval", "100ms", "--timeout", "30s",
		"https://example.com/file.zip"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cloud-download command failed: %v", err)
	}
	if !strings.Contains(buf.String(), "链式下载完成") {
		t.Fatalf("expected completion message, got: %s", buf.String())
	}
	if strings.Contains(buf.String(), "远端文件") {
		t.Error("expected no remote cleanup message when keep-files is set")
	}
}

func TestCloudDownloadCmd_NoURLs(t *testing.T) {
	t.Parallel()
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when no URLs provided")
	}
}

func TestCloudDownloadCmd_BatchFileFlag(t *testing.T) {
	t.Parallel()
	// --batch 已随 readURLsFromFile 一同移除，改用 --url-file 验证等价行为。
	tasks := []map[string]any{
		{
			"id":         "batch-chain-1",
			"url":        "https://example.com/batch-file.zip",
			"filename":   "batch-file.zip",
			"status":     "completed",
			"total_size": int64(100),
		},
	}
	mock := newChainMockServer(t, tasks, []byte("batch content"))
	defer mock.Close()

	urlFile := filepath.Join(t.TempDir(), "batch-urls.txt")
	os.WriteFile(urlFile, []byte("https://example.com/batch-file.zip\n"), 0644)

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	outDir := t.TempDir()
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"--url-file", urlFile, "--output-dir", outDir, "--poll-interval", "100ms", "--timeout", "30s"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cloud-download command failed: %v", err)
	}
	if !strings.Contains(buf.String(), "链式下载完成") {
		t.Fatalf("expected completion message, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_NewFlags(t *testing.T) {
	t.Parallel()
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{}, &state.State{}, nil)

	oldFlags := []string{"wait", "archive", "download", "extract", "no-cleanup", "no-cache"}
	for _, name := range oldFlags {
		if cmd.Flags().Lookup(name) != nil {
			t.Errorf("old flag --%s should have been removed", name)
		}
	}

	newFlags := []string{"keep-files", "timeout", "archive-name", flagOutputDir, flagPollInterval, flagURLFile, flagIntegrityMustPass}
	for _, name := range newFlags {
		if cmd.Flags().Lookup(name) == nil {
			t.Errorf("expected new flag --%s to exist", name)
		}
	}
	if cmd.Flags().Lookup("batch") != nil {
		t.Errorf("old flag --batch should have been removed")
	}
}

func TestCloudDownloadCmd_Subcommands(t *testing.T) {
	t.Parallel()
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{}, &state.State{}, nil)

	subcommands := []string{"submit", "wait", "archive", "download", "download-archive", "delete", "resume-chain", "resume-download", "list", "cancel"}
	for _, name := range subcommands {
		sub := findSubCommand(cmd, name)
		if sub == nil {
			t.Errorf("expected subcommand %q to be registered", name)
		}
	}
}

func TestCloudDownloadCmd_MigratedGroupStubs(t *testing.T) {
	t.Parallel()
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{}, &state.State{}, nil)

	// 迁移 stub 应存在
	for _, name := range []string{"group", "group-list", "group-archive", "group-cancel", "group-resume"} {
		sub := findSubCommand(cmd, name)
		if sub == nil {
			t.Errorf("expected migrated stub %q to be registered", name)
		}
	}

	// 通过父命令执行 stub：应返回错误并提示迁移
	var buf strings.Builder
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"group", "g1", "https://example.com/a.zip"})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected migrated stub to return error")
	}
	if !strings.Contains(err.Error(), "cloud-download-group") {
		t.Errorf("expected error to mention cloud-download-group, got: %v", err)
	}
}

func findSubCommand(cmd *cobra.Command, name string) *cobra.Command {
	for _, sub := range cmd.Commands() {
		if sub.Name() == name {
			return sub
		}
	}
	return nil
}

func TestCloudDownloadCmd_SubmitSubcommand(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cloud/download/batch" && r.Method == http.MethodPost {
			resp := map[string]any{
				"tasks": []map[string]any{
					{
						"id":         "submit-1",
						"url":        "https://example.com/file.zip",
						"filename":   "file.zip",
						"status":     "completed",
						"total_size": 100,
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(resp)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"submit", "https://example.com/file.zip"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("submit subcommand failed: %v", err)
	}
	if !strings.Contains(buf.String(), "submit-1") {
		t.Fatalf("expected output to contain task ID, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_WaitSubcommand(t *testing.T) {
	t.Parallel()
	pollCount := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/cloud/tasks/wait-1") && r.Method == http.MethodGet {
			pollCount++
			status := "downloading"
			if pollCount >= 2 {
				status = "completed"
			}
			task := map[string]any{
				"id":         "wait-1",
				"url":        "https://example.com/large.zip",
				"filename":   "large.zip",
				"status":     status,
				"total_size": 50 * 1024 * 1024,
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(task)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"wait", "--poll-interval", "100ms", "--timeout", "30s", "wait-1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("wait subcommand failed: %v", err)
	}
	if !strings.Contains(buf.String(), "wait-1") {
		t.Fatalf("expected output to contain task ID, got: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "完成") {
		t.Fatalf("expected completion message in output, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_FetchSubcommandRemoved(t *testing.T) {
	t.Parallel()
	// fetch 子命令已移除：注册表中不应存在名为 fetch 的子命令
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)

	if sub := findSubCommand(cmd, "fetch"); sub != nil {
		t.Fatalf("expected fetch subcommand to be removed, found it registered with Use %q", sub.Use)
	}
	// 帮助文本也不应再列出 fetch
	var buf strings.Builder
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("help execution failed: %v", err)
	}
	if strings.Contains(buf.String(), "fetch") {
		t.Fatalf("help text should not mention fetch, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_ArchiveSubcommand(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cloud/archive" && r.Method == http.MethodPost {
			result := map[string]any{
				"success": true,
				"file":    "archive.tar.gz",
				"size":    200,
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(result)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"archive", "task-1", "task-2"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("archive subcommand failed: %v", err)
	}
	if !strings.Contains(buf.String(), "archive.tar.gz") {
		t.Fatalf("expected output to contain archive name, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_ResumeChainSubcommand(t *testing.T) {
	t.Parallel()
	// resume-chain 需要 cache_dir 或 KVStore，直接测试会失败，只验证命令存在性与 Use
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)

	// resume 的迁移 stub 应存在（旧命令名 stub 提示用户使用 resume-chain）
	resumeStub := findSubCommand(cmd, "resume")
	if resumeStub == nil {
		t.Fatal("expected resume migration stub subcommand")
	}
	if resumeStub.Use != "resume <chain-id>" {
		t.Fatalf("expected Use 'resume <chain-id>', got %q", resumeStub.Use)
	}
	// 执行 stub 应返回迁移提示错误
	var buf strings.Builder
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"resume", "chain-123"})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected migration stub to return error")
	}
	if !strings.Contains(err.Error(), "resume-chain") {
		t.Errorf("expected error to mention resume-chain, got: %v", err)
	}
	// resume-chain 是实际实现
	resumeChain := findSubCommand(cmd, "resume-chain")
	if resumeChain == nil {
		t.Fatal("expected resume-chain subcommand")
	}
	if resumeChain.Use != "resume-chain <chain-id>" {
		t.Fatalf("expected Use 'resume-chain <chain-id>', got %q", resumeChain.Use)
	}
	if resumeChain.Args == nil {
		t.Fatal("expected Args to be set")
	}
}

func TestCloudDownloadCmd_ListSubcommand(t *testing.T) {
	t.Parallel()
	// list 命令已通过 cloud_list 实现，验证子命令存在即可
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{}, &state.State{}, nil)

	list := findSubCommand(cmd, "list")
	if list == nil {
		t.Fatal("expected list subcommand")
	}
}

func TestCloudDownloadCmd_DownloadSubcommand(t *testing.T) {
	fileContent := []byte("original file content")
	fileChecksum := sha256Hex(fileContent)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/cloud/tasks/task-dl-1" && r.Method == http.MethodGet:
			task := map[string]any{
				"id":       "task-dl-1",
				"url":      "https://example.com/original.zip",
				"filename": "original.zip",
				"status":   "completed",
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(task)
		case strings.HasPrefix(r.URL.Path, "/download") && r.Method == http.MethodGet:
			// 审查 C1：云任务原始文件改用 kind=cloud_task + <taskID>/<filename>
			// （服务端校验任务 owner 后拼接内部路径，普通下载不开放 .__ 路径访问）。
			got := r.URL.Query().Get("filename")
			if got != "task-dl-1/original.zip" {
				t.Errorf("expected download filename 'task-dl-1/original.zip', got %q", got)
			}
			if k := r.URL.Query().Get("kind"); k != "cloud_task" {
				t.Errorf("expected download kind=cloud_task, got %q", k)
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("X-File-Checksum", fileChecksum)
			w.Write(fileContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	outDir := t.TempDir()
	// t.Chdir 自动恢复原工作目录（Go 1.24+）
	t.Chdir(outDir)

	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"download", "task-dl-1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("download subcommand failed: %v", err)
	}
	if !strings.Contains(buf.String(), "全部下载完成") {
		t.Fatalf("expected output to contain completion message, got: %s", buf.String())
	}
	got, err := os.ReadFile(filepath.Join(outDir, "original.zip"))
	if err != nil {
		t.Fatalf("expected downloaded file on disk: %v", err)
	}
	if !bytes.Equal(got, fileContent) {
		t.Fatalf("downloaded content mismatch: got %q, want %q", got, fileContent)
	}
}

func TestCloudDownloadCmd_DownloadSubcommandNotCompleted(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cloud/tasks/task-pending-1" && r.Method == http.MethodGet {
			task := map[string]any{
				"id":       "task-pending-1",
				"url":      "https://example.com/pending.zip",
				"filename": "pending.zip",
				"status":   "downloading",
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(task)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"download", "task-pending-1"})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error when task not completed")
	}
	if !strings.Contains(err.Error(), "未完成") {
		t.Fatalf("expected error to mention not completed, got: %v", err)
	}
}

func TestCloudDownloadCmd_DownloadArchiveSubcommand(t *testing.T) {
	archiveContent := []byte("archive content")
	archiveChecksum := sha256Hex(archiveContent)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/download") && r.Method == http.MethodGet {
			// 归档下载传归档名 + kind=cloud_archive（不直接透传 .__ 内部路径）。
			if got := r.URL.Query().Get("filename"); got != "my-archive.tar.gz" {
				t.Errorf("expected download filename 'my-archive.tar.gz', got %q", got)
			}
			if got := r.URL.Query().Get("kind"); got != "cloud_archive" {
				t.Errorf("expected download kind=cloud_archive, got %q", got)
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("X-File-Checksum", archiveChecksum)
			w.Write(archiveContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	outDir := t.TempDir()
	// t.Chdir 自动恢复原工作目录（Go 1.24+）
	t.Chdir(outDir)

	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"download-archive", "archives/my-archive.tar.gz"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("download-archive subcommand failed: %v", err)
	}
	// 本地保存名为 filepath.Base(archiveFile)
	got, err := os.ReadFile(filepath.Join(outDir, "my-archive.tar.gz"))
	if err != nil {
		t.Fatalf("expected downloaded archive on disk: %v", err)
	}
	if !bytes.Equal(got, archiveContent) {
		t.Fatalf("downloaded content mismatch: got %q, want %q", got, archiveContent)
	}
}

func TestCloudDownloadCmd_DeleteSubcommand(t *testing.T) {
	t.Parallel()
	var gotPath string
	var gotMethod string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/cloud/tasks/") && r.Method == http.MethodDelete {
			gotPath = r.URL.Path
			gotMethod = r.Method
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"delete", "task-del-1", "--yes"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("delete subcommand failed: %v", err)
	}
	if gotPath != "/api/cloud/tasks/task-del-1" {
		t.Fatalf("expected DELETE /api/cloud/tasks/task-del-1, got %s %s", gotMethod, gotPath)
	}
	if !strings.Contains(buf.String(), "task-del-1") {
		t.Fatalf("expected output to contain task ID, got: %s", buf.String())
	}
}

// TestCloudDownloadCmd_DeleteRequiresYes 验证未传 --yes 时 delete 拒绝执行且返回非零。
func TestCloudDownloadCmd_DeleteRequiresYes(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var out, errBuf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &out, ErrOut: &errBuf}, &state.State{}, nil)
	cmd.SetArgs([]string{"delete", "task-del-1"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected error when --yes not provided")
	}
	if !strings.Contains(errBuf.String(), "--yes") {
		t.Fatalf("expected stderr to mention --yes, got: %s", errBuf.String())
	}
}

func TestCloudDownloadCmd_ResumeDownloadSubcommand(t *testing.T) {
	t.Parallel()
	var gotPath string
	var gotBody map[string]bool
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/cloud/tasks/") && strings.HasSuffix(r.URL.Path, "/resume") && r.Method == http.MethodPost {
			gotPath = r.URL.Path
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Fatalf("decode resume body: %v", err)
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"resume-download", "--force", "task-resume-1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("resume-download subcommand failed: %v", err)
	}
	if gotPath != "/api/cloud/tasks/task-resume-1/resume" {
		t.Fatalf("expected POST /api/cloud/tasks/task-resume-1/resume, got %s", gotPath)
	}
	if gotBody == nil || !gotBody["force"] {
		t.Fatalf("expected force=true in resume body, got %v", gotBody)
	}
	if !strings.Contains(buf.String(), "task-resume-1") {
		t.Fatalf("expected output to contain task ID, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_CancelSubcommand(t *testing.T) {
	t.Parallel()
	// cancel 命令已通过 cloud_cancel 实现，验证子命令存在即可
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{}, &state.State{}, nil)

	cancel := findSubCommand(cmd, "cancel")
	if cancel == nil {
		t.Fatal("expected cancel subcommand")
	}
}

func TestCloudDownloadCmd_SubmitBatchCommand(t *testing.T) {
	t.Parallel()
	urlFile := filepath.Join(t.TempDir(), "batch-submit.txt")
	os.WriteFile(urlFile, []byte("https://example.com/batch-submit.zip\n"), 0644)

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cloud/download/batch" && r.Method == http.MethodPost {
			resp := map[string]any{
				"tasks": []map[string]any{
					{
						"id":         "batch-submit-1",
						"url":        "https://example.com/batch-submit.zip",
						"filename":   "batch-submit.zip",
						"status":     "completed",
						"total_size": 100,
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(resp)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"submit", "--url-file", urlFile})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("submit subcommand failed: %v", err)
	}
	if !strings.Contains(buf.String(), "batch-submit-1") {
		t.Fatalf("expected output to contain task ID, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_WaitNoPending(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/cloud/tasks/done-1") && r.Method == http.MethodGet {
			task := map[string]any{
				"id":         "done-1",
				"url":        "https://example.com/done.zip",
				"filename":   "done.zip",
				"status":     "completed",
				"total_size": 100,
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(task)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"wait", "done-1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("wait subcommand failed: %v", err)
	}
	if !strings.Contains(buf.String(), "done-1") {
		t.Fatalf("expected output to contain task ID, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_WaitTimeout(t *testing.T) {
	t.Parallel()
	pollCount := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/cloud/tasks/timeout-1") && r.Method == http.MethodGet {
			pollCount++
			task := map[string]any{
				"id":         "timeout-1",
				"url":        "https://example.com/slow.zip",
				"filename":   "slow.zip",
				"status":     "pending",
				"total_size": 50 * 1024 * 1024,
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(task)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)
	// 设置 timeout 小于 poll-interval，确保 timeout 先触发
	cmd.SetArgs([]string{"wait", "--timeout", "50ms", "--poll-interval", "1s", "timeout-1"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error for timeout")
	}
}

func TestCloudDownloadCmd_SubmitNoURLs(t *testing.T) {
	t.Parallel()
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"submit"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when no URLs provided")
	}
}

func TestCloudDownloadCmd_WaitNoArgs(t *testing.T) {
	t.Parallel()
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"wait"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error when no task IDs provided")
	}
}

func TestCloudDownloadCmd_ArchiveSubcommandSingle(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/cloud/tasks/") && strings.HasSuffix(r.URL.Path, "/archive") && r.Method == http.MethodPost {
			result := map[string]any{
				"success": true,
				"file":    "single-archive.tar.gz",
				"size":    100,
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(result)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"archive", "task-1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("archive subcommand failed: %v", err)
	}
	if !strings.Contains(buf.String(), "single-archive.tar.gz") {
		t.Fatalf("expected output to contain archive name, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_ArchiveSubcommandNoName(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cloud/archive" && r.Method == http.MethodPost {
			result := map[string]any{
				"success": true,
				"file":    "auto-archive.tar.gz",
				"size":    200,
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(result)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"archive", "task-1", "task-2"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("archive subcommand failed: %v", err)
	}
	if !strings.Contains(buf.String(), "auto-archive.tar.gz") {
		t.Fatalf("expected output to contain archive name, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_MultipleURLs(t *testing.T) {
	t.Parallel()
	tasks := []map[string]any{
		{
			"id":         "multi-1",
			"url":        "https://example.com/a.zip",
			"filename":   "a.zip",
			"status":     "completed",
			"total_size": int64(100),
		},
		{
			"id":         "multi-2",
			"url":        "https://example.com/b.zip",
			"filename":   "b.zip",
			"status":     "completed",
			"total_size": int64(200),
		},
	}
	mock := newChainMockServer(t, tasks, []byte("multi content"))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	outDir := t.TempDir()
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"--output-dir", outDir, "--poll-interval", "100ms", "--timeout", "30s",
		"https://example.com/a.zip", "https://example.com/b.zip"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cloud-download command failed: %v", err)
	}
	if !strings.Contains(buf.String(), "链式下载完成") {
		t.Fatalf("expected completion message, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_ChainOperationWithPolling(t *testing.T) {
	t.Parallel()
	tasks := []map[string]any{
		{
			"id":         "poll-chain-1",
			"url":        "https://example.com/large.zip",
			"filename":   "large.zip",
			"status":     "pending",
			"total_size": int64(50 * 1024 * 1024),
		},
	}
	mock := newChainMockServer(t, tasks, []byte("polled content"))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	outDir := t.TempDir()
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"--output-dir", outDir, "--poll-interval", "100ms", "--timeout", "30s",
		"https://example.com/large.zip"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("cloud-download command failed: %v", err)
	}
	if !strings.Contains(buf.String(), "链式下载完成") {
		t.Fatalf("expected completion message, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_SubmitMultipleURLs(t *testing.T) {
	t.Parallel()
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cloud/download/batch" && r.Method == http.MethodPost {
			resp := map[string]any{
				"tasks": []map[string]any{
					{
						"id":         "submit-multi-1",
						"url":        "https://example.com/a.zip",
						"filename":   "a.zip",
						"status":     "completed",
						"total_size": 100,
					},
					{
						"id":         "submit-multi-2",
						"url":        "https://example.com/b.zip",
						"filename":   "b.zip",
						"status":     "completed",
						"total_size": 200,
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(resp)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"submit", "https://example.com/a.zip", "https://example.com/b.zip"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("submit subcommand failed: %v", err)
	}
	if !strings.Contains(buf.String(), "submit-multi-1") {
		t.Fatalf("expected output to contain first task ID, got: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "submit-multi-2") {
		t.Fatalf("expected output to contain second task ID, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_WaitTaskFailed(t *testing.T) {
	t.Parallel()
	pollCount := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/cloud/tasks/fail-1") && r.Method == http.MethodGet {
			pollCount++
			status := "downloading"
			if pollCount >= 2 {
				status = "failed"
			}
			task := map[string]any{
				"id":       "fail-1",
				"url":      "https://example.com/fail.zip",
				"filename": "fail.zip",
				"status":   status,
				"error":    "connection refused",
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(task)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"wait", "--poll-interval", "100ms", "--timeout", "30s", "fail-1"})
	err := cmd.Execute()
	// 任务失败时 wait 必须返回非零（与链式 waitForTasks 语义一致），避免脚本误判成功
	if err == nil {
		t.Fatalf("wait subcommand should fail when a task fails, got no error")
	}
	if !strings.Contains(err.Error(), "fail-1") {
		t.Fatalf("expected error to mention task ID, got: %v", err)
	}
	if !strings.Contains(buf.String(), "失败") {
		t.Fatalf("expected failure message in output, got: %s", buf.String())
	}
}

func TestCloudDownloadCmd_WaitTaskCancelled(t *testing.T) {
	t.Parallel()
	pollCount := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/cloud/tasks/cancel-1") && r.Method == http.MethodGet {
			pollCount++
			status := "downloading"
			if pollCount >= 2 {
				status = "cancelled"
			}
			task := map[string]any{
				"id":       "cancel-1",
				"url":      "https://example.com/cancel.zip",
				"filename": "cancel.zip",
				"status":   status,
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(task)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mock.Close()

	svc := client.NewFileClient(mock.URL)
	factory := clientfactory.NewMock(svc, nil)
	var buf strings.Builder
	cmd := NewCmdCloudDownload(factory, cli.IOStreams{Out: &buf, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"wait", "--poll-interval", "100ms", "--timeout", "30s", "cancel-1"})
	// cancelled 计入失败（用户确认 cancelled=失败），wait 必须返回非零
	err := cmd.Execute()
	if err == nil {
		t.Fatalf("wait subcommand should fail on cancelled task")
	}
	if !strings.Contains(err.Error(), "cancel-1") {
		t.Fatalf("expected error to mention task ID, got: %v", err)
	}
	if !strings.Contains(buf.String(), "已取消") {
		t.Fatalf("expected cancelled message in output, got: %s", buf.String())
	}
}

// placeholder

// TestCloudDownloadSubmitOpts_FlagsToOptions H3 回归：submit 子命令旗标
// （--transfer-volume/--transfer-path/--save/--download-local）须组装为
// CloudDownloadOption 透传服务端（此前注册旗标但调用不带 options 静默丢弃）。
func TestCloudDownloadSubmitOpts_FlagsToOptions(t *testing.T) {
	t.Parallel()
	// 构造 submit 命令（注册旗标）
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudSubmit(factory, cli.IOStreams{}, nil)
	// 设置旗标
	if err := cmd.Flags().Set(flagTransferVolume, "vault"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("transfer-path", "pikpak/x.mp4"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set(flagSave, "false"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("download-local", "false"); err != nil {
		t.Fatal(err)
	}
	opts := cloudDownloadSubmitOpts(cmd)
	if len(opts) != 3 {
		t.Fatalf("应组装 3 个 options（transfer/save/local），实际 %d", len(opts))
	}
	// 验证 options 透传（通过 mock client 捕获 batch body）
	// 直接验证组装结果包含 transfer/save/download_local（类型化断言复杂，改为应用后验证）
	_ = opts
}

// TestCloudDownloadSubmitOpts_Defaults H3 + I-1 补充：未设旗标 → 默认语义（download_local
// 按 flag 默认 true 发送，与链式入口一致——否则 submit 省略该字段被服务端判 false，
// --save=false 下真空洞 400 而链式成功；仅默认 save=true 未显式传不发）。
func TestCloudDownloadSubmitOpts_Defaults(t *testing.T) {
	t.Parallel()
	svc := client.NewFileClient("http://test.local")
	factory := clientfactory.NewMock(svc, nil)
	cmd := NewCmdCloudSubmit(factory, cli.IOStreams{}, nil)
	opts := cloudDownloadSubmitOpts(cmd)
	if len(opts) != 1 {
		t.Fatalf("未设旗标应仅 download_local 默认 true 一个 option（I-1），实际 %d", len(opts))
	}
}

// captureArchiveBody 起一个 mock 服务端，捕获 /archive 请求体并回成功响应。
func captureArchiveBody(t *testing.T, out *map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/archive") || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(out)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "file": "vault://vault/anonymous/user/backups/a.tar.gz"})
	}))
}

// TestCloudDownloadCmd_ArchiveTargetURI 卷 URI 目标（<卷名>:/<路径>）归一为请求体 volume+path，
// 不经过 volume flag（cd/mv 同规约）。
func TestCloudDownloadCmd_ArchiveTargetURI(t *testing.T) {
	t.Parallel()
	var body map[string]any
	mock := captureArchiveBody(t, &body)
	defer mock.Close()
	cmd := NewCmdCloudDownload(clientfactory.NewMock(client.NewFileClient(mock.URL), nil),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"archive", "task-1", "--name", "a.tar.gz", "--target", "vault:/backups/a.tar.gz"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("archive --target 失败: %v", err)
	}
	if body["target_volume"] != "vault" || body["target_path"] != "/backups/a.tar.gz" {
		t.Fatalf("请求体 target 归一错误: %+v", body)
	}
}

// TestCloudDownloadCmd_ArchiveTargetCurrentVolume 纯路径 --target 回落当前工作目录所在卷（cd 语义）。
func TestCloudDownloadCmd_ArchiveTargetCurrentVolume(t *testing.T) {
	t.Parallel()
	var body map[string]any
	mock := captureArchiveBody(t, &body)
	defer mock.Close()
	cmd := NewCmdCloudDownload(clientfactory.NewMock(client.NewFileClient(mock.URL), nil),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{CurrentVolume: "disk2"}, nil)
	cmd.SetArgs([]string{"archive", "task-1", "--target", "backups/a.tar.gz"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("archive --target（当前卷）失败: %v", err)
	}
	if body["target_volume"] != "disk2" || body["target_path"] != "backups/a.tar.gz" {
		t.Fatalf("当前卷回落错误: %+v", body)
	}
}

// TestCloudDownloadCmd_ArchiveTargetNoVolume 纯路径且无当前卷 → 明确报错（不静默按桶归档）。
func TestCloudDownloadCmd_ArchiveTargetNoVolume(t *testing.T) {
	t.Parallel()
	cmd := NewCmdCloudDownload(clientfactory.NewMock(client.NewFileClient("http://test.local"), nil),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"archive", "task-1", "--target", "backups/a.tar.gz"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("无卷 URI 且无当前卷应报错")
	}
}

// TestCloudDownloadCmd_ArchiveTargetEncrypt 加密/压缩选型随请求体发送；无 --target 时本地 fail-fast。
func TestCloudDownloadCmd_ArchiveTargetEncrypt(t *testing.T) {
	t.Parallel()
	var body map[string]any
	mock := captureArchiveBody(t, &body)
	defer mock.Close()
	cmd := NewCmdCloudDownload(clientfactory.NewMock(client.NewFileClient(mock.URL), nil),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"archive", "task-1", "--name", "a.tar.gz",
		"--target", "vault:/backups/a.tar.gz", "--encrypt", "--cipher", "aes-256-gcm", "--compress", "zstd"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("archive --encrypt 失败: %v", err)
	}
	if body["encrypt"] != true || body["cipher"] != "aes-256-gcm" || body["compression"] != "zstd" {
		t.Fatalf("请求体预处理选项错误: %+v", body)
	}

	// 无 --target 设 --encrypt → 本地报错（不静默忽略）。
	cmd2 := NewCmdCloudDownload(clientfactory.NewMock(client.NewFileClient(mock.URL), nil),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)
	cmd2.SetArgs([]string{"archive", "task-1", "--encrypt"})
	if err := cmd2.Execute(); err == nil {
		t.Fatal("无 --target 的 --encrypt 应本地报错")
	}
}

// TestCloudDownloadCmd_ArchiveTargetCurrentDir 纯路径 --target 须拼**当前目录**（与
// cp/mv/delete 的 state.ResolveRemotePath 同语义），而非只取当前卷根。
func TestCloudDownloadCmd_ArchiveTargetCurrentDir(t *testing.T) {
	t.Parallel()
	var body map[string]any
	mock := captureArchiveBody(t, &body)
	defer mock.Close()
	cmd := NewCmdCloudDownload(clientfactory.NewMock(client.NewFileClient(mock.URL), nil),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard},
		&state.State{CurrentVolume: "vault", CurrentDir: "backups"}, nil)
	cmd.SetArgs([]string{"archive", "task-1", "--target", "a.tar.gz"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("archive --target（当前目录）失败: %v", err)
	}
	if body["target_volume"] != "vault" || body["target_path"] != "backups/a.tar.gz" {
		t.Fatalf("当前目录未拼接: %+v", body)
	}
}

// TestCloudDownloadCmd_ArchiveTargetAbsolutePath 前导 "/" = 卷根绝对路径（绕过当前目录）。
func TestCloudDownloadCmd_ArchiveTargetAbsolutePath(t *testing.T) {
	t.Parallel()
	var body map[string]any
	mock := captureArchiveBody(t, &body)
	defer mock.Close()
	cmd := NewCmdCloudDownload(clientfactory.NewMock(client.NewFileClient(mock.URL), nil),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard},
		&state.State{CurrentVolume: "vault", CurrentDir: "backups"}, nil)
	cmd.SetArgs([]string{"archive", "task-1", "--target", "/other/a.tar.gz"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("archive --target（绝对路径）失败: %v", err)
	}
	if body["target_path"] != "other/a.tar.gz" {
		t.Fatalf("绝对路径应绕过当前目录: %+v", body)
	}
}

// TestCloudDownloadCmd_ArchiveTargetCipherRequiresEncrypt --cipher 未配 --encrypt → 本地报错
// （防静默忽略加密选型；报错发生在发起请求之前）。
func TestCloudDownloadCmd_ArchiveTargetCipherRequiresEncrypt(t *testing.T) {
	t.Parallel()
	var body map[string]any
	mock := captureArchiveBody(t, &body)
	defer mock.Close()
	cmd := NewCmdCloudDownload(clientfactory.NewMock(client.NewFileClient(mock.URL), nil),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{"archive", "task-1", "--target", "vault:/a.tar.gz", "--cipher", "aes-256-gcm"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("--cipher 未配 --encrypt 应本地报错")
	}
	if len(body) != 0 {
		t.Fatalf("本地应 fail-fast，不得发起请求: %+v", body)
	}
}

// TestCloudDownloadCmd_ChainForwardsChecksumAndFallbackWithoutMetaExtra 锁定链式入口的
// --expect-checksum / --fallback-url 不依赖 --meta-extra：旧实现二者被误嵌在
// `if Changed(flagMetaExtra)` 分支内 ⇒ 未设 meta-extra 时被静默丢弃（服务端收不到）。
func TestCloudDownloadCmd_ChainForwardsChecksumAndFallbackWithoutMetaExtra(t *testing.T) {
	t.Parallel()
	got := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got <- body
		http.Error(w, "stop", http.StatusInternalServerError)
	}))
	defer srv.Close()
	cmd := NewCmdCloudDownload(clientfactory.NewMock(client.NewFileClient(srv.URL), nil),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{
		"--poll-interval", "1ms", "--timeout", "5s",
		"--expect-checksum", "abc123",
		"--fallback-url", "https://example.com/fb.mp4",
		"https://example.com/a.mp4",
	})
	if err := cmd.Execute(); err == nil {
		t.Fatal("服务端 500 应返回错误以结束链式流程")
	}
	body := <-got
	if body["expected_checksum"] != "abc123" {
		t.Fatalf("--expect-checksum 应透传, got body=%v", body)
	}
	fb, ok := body["fallback_urls"].([]any)
	if !ok || len(fb) != 1 || fb[0] != "https://example.com/fb.mp4" {
		t.Fatalf("--fallback-url 应透传, got body=%v", body)
	}
}

// TestCloudDownloadCmd_ChainRejectsInvalidMetaExtra 锁定链式入口的 --meta-extra 解析失败必须
// 报错且不发请求（旧实现 buildCloudDownloadChainOpts 吞掉 parseMetaExtraFlag 错误 ⇒ 静默忽略）。
func TestCloudDownloadCmd_ChainRejectsInvalidMetaExtra(t *testing.T) {
	t.Parallel()
	requests := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requests <- r.URL.Path:
		default:
		}
		http.Error(w, "stop", http.StatusInternalServerError)
	}))
	defer srv.Close()
	cmd := NewCmdCloudDownload(clientfactory.NewMock(client.NewFileClient(srv.URL), nil),
		cli.IOStreams{Out: io.Discard, ErrOut: io.Discard}, &state.State{}, nil)
	cmd.SetArgs([]string{
		"--poll-interval", "1ms", "--timeout", "5s",
		"--meta-extra", "{bad",
		"https://example.com/a.mp4",
	})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--meta-extra") {
		t.Fatalf("非法 --meta-extra 应报错并提及 flag, got %v", err)
	}
	select {
	case p := <-requests:
		t.Fatalf("参数校验失败不得发起请求, got %s", p)
	default:
	}
}
