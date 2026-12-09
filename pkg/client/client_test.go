// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/internal/size"
	"github.com/cocomhub/sproxy/pkg/telemetry"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// mockUploadHandler returns an http.HandlerFunc that handles POST /upload requests
// for the mock server, verifying checksums and writing uploaded files to dir.
func mockUploadHandler(t *testing.T, dir string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		cs := r.Header.Get("X-File-Checksum")
		if cs == "" {
			http.Error(w, `{"success":false,"message":"missing X-File-Checksum"}`, http.StatusBadRequest)
			return
		}
		if err := r.ParseMultipartForm(10 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f, h, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer f.Close()

		out, err := os.Create(filepath.Join(dir, filepath.Base(h.Filename)))
		if err != nil {
			t.Error("创建输出文件失败:", err)
			http.Error(w, `{"success":false,"message":"failed to create file"}`, http.StatusInternalServerError)
			return
		}
		defer out.Close()
		serverCS, ok := streamUploadToFile(t, w, f, out, cs)
		if !ok {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success":       true,
			"message":       "ok",
			"file_checksum": serverCS,
		})
	}
}

// streamUploadToFile 流式把上传分片写入文件并累计 SHA-256，最后与服务端校验一致。
// 返回 (serverCS, true) 表示写入并校验通过；失败时写错误响应返回 (_, false)。
func streamUploadToFile(t *testing.T, w http.ResponseWriter, f io.Reader, out *os.File, cs string) (string, bool) {
	t.Helper()
	hasher := sha256.New()
	buf := make([]byte, 4096)
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			if _, err := out.Write(buf[:n]); err != nil {
				t.Error("写入文件失败:", err)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return "", false
			}
			hasher.Write(buf[:n])
		}
		if rerr != nil {
			break
		}
	}
	serverCS := hex.EncodeToString(hasher.Sum(nil))
	if serverCS != cs {
		http.Error(w, `{"success":false,"message":"checksum mismatch"}`, http.StatusBadRequest)
		return "", false
	}
	return serverCS, true
}

// mockListFilesHandler returns an http.HandlerFunc that handles GET /api/files requests
// for the mock server, listing files in dir with optional offset/limit pagination.
func mockListFilesHandler(t *testing.T, dir string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		var allFiles []FileInfo
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			info, _ := e.Info()
			allFiles = append(allFiles, FileInfo{Name: e.Name(), Size: info.Size()})
		}

		offset := 0
		limit := 0
		fmt.Sscanf(r.URL.Query().Get("offset"), "%d", &offset)
		fmt.Sscanf(r.URL.Query().Get("limit"), "%d", &limit)

		var files []FileInfo
		if limit > 0 && offset < len(allFiles) {
			end := min(offset+limit, len(allFiles))
			files = allFiles[offset:end]
		} else {
			files = allFiles
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"files": files, "total": len(allFiles)})
	}
}

// newMockServer 构造一个最小化的 sproxy 风格服务端，仅实现测试所需的路由。
// 返回服务器与一个工作目录（已在 t.TempDir() 中）。
func newMockServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /upload", mockUploadHandler(t, dir))
	mux.HandleFunc("GET /download", mockDownloadHandler(dir))
	mux.HandleFunc("POST /delete", mockDeleteHandler(dir))
	mux.HandleFunc("GET /api/files", mockListFilesHandler(t, dir))
	mux.HandleFunc("POST /rename", mockRenameHandler(dir))
	mux.HandleFunc("HEAD /api/files/stat", mockStatHandler(dir))
	mux.HandleFunc("GET /api/files/search", mockSearchHandler(dir))
	mux.HandleFunc("POST /api/batch/delete", mockBatchDeleteHandler(dir))
	mux.HandleFunc("POST /api/batch/rename", mockBatchRenameHandler(dir))

	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, dir
}

// mockDownloadHandler 处理 GET /download（返回文件内容与 checksum 头）。
func mockDownloadHandler(dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("filename")
		if name == "" {
			http.Error(w, "missing filename", http.StatusBadRequest)
			return
		}
		data, err := os.ReadFile(filepath.Join(dir, filepath.Base(name)))
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		sum := sha256.Sum256(data)
		w.Header().Set("X-File-Checksum", hex.EncodeToString(sum[:]))
		w.Write(data)
	}
}

// mockDeleteHandler 处理 POST /delete（校验 checksum 后删除）。
func mockDeleteHandler(dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cs := r.Header.Get("X-File-Checksum")
		if cs == "" {
			http.Error(w, `{"success":false,"message":"missing checksum"}`, http.StatusBadRequest)
			return
		}
		name := r.URL.Query().Get("filename")
		if err := os.Remove(filepath.Join(dir, filepath.Base(name))); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "message": "deleted"})
	}
}

// mockRenameHandler 处理 POST /rename（校验 checksum 后重命名）。
func mockRenameHandler(dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		from := r.URL.Query().Get("from")
		to := r.URL.Query().Get("to")
		if r.Header.Get("X-File-Checksum") == "" {
			http.Error(w, "missing checksum", http.StatusBadRequest)
			return
		}
		fromPath := filepath.Join(dir, filepath.Base(from))
		toPath := filepath.Join(dir, filepath.Base(to))
		_ = os.MkdirAll(filepath.Dir(toPath), 0755)
		if err := os.Rename(fromPath, toPath); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":true,"message":"renamed"}`))
	}
}

// mockStatHandler 处理 HEAD /api/files/stat（返回元信息头）。
func mockStatHandler(dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("filename")
		info, err := os.Stat(filepath.Join(dir, filepath.Base(name)))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("X-File-Size", fmt.Sprintf("%d", info.Size()))
		w.Header().Set("X-File-MTime", fmt.Sprintf("%d", info.ModTime().UnixNano()))
		if !info.IsDir() {
			data, _ := os.ReadFile(filepath.Join(dir, filepath.Base(name)))
			sum := sha256.Sum256(data)
			w.Header().Set("X-File-Checksum", hex.EncodeToString(sum[:]))
		}
		w.WriteHeader(http.StatusOK)
	}
}

// mockSearchHandler 处理 GET /api/files/search（按子串匹配）。
func mockSearchHandler(dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		if q == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []FileInfo{}})
			return
		}
		q = strings.ToLower(q)
		var matches []FileInfo
		filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(dir, path)
			if strings.Contains(strings.ToLower(rel), q) {
				info, _ := d.Info()
				matches = append(matches, FileInfo{Name: filepath.ToSlash(rel), Size: info.Size()})
			}
			return nil
		})
		_ = json.NewEncoder(w).Encode(map[string]any{"files": matches})
	}
}

// mockBatchDeleteHandler 处理 POST /api/batch/delete（逐文件删除并汇总结果）。
func mockBatchDeleteHandler(dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req := decodeBatchRequest[struct {
			Files []struct {
				Filename string `json:"filename"`
				Checksum string `json:"checksum"`
			} `json:"files"`
		}](r)
		if req == nil {
			http.Error(w, `{"results":[]}`, http.StatusBadRequest)
			return
		}
		var results []map[string]any
		for _, f := range req.Files {
			p := filepath.Join(dir, filepath.Base(f.Filename))
			err := os.Remove(p)
			r := map[string]any{"filename": f.Filename, "success": true, "message": "deleted"}
			if err != nil {
				r["success"] = false
				r["message"] = err.Error()
			}
			results = append(results, r)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}
}

// mockBatchRenameHandler 处理 POST /api/batch/rename（逐操作重命名并汇总结果）。
func mockBatchRenameHandler(dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req := decodeBatchRequest[struct {
			Operations []struct {
				From     string `json:"from"`
				To       string `json:"to"`
				Checksum string `json:"checksum"`
			} `json:"operations"`
		}](r)
		if req == nil {
			http.Error(w, `{"results":[]}`, http.StatusBadRequest)
			return
		}
		var results []map[string]any
		for _, op := range req.Operations {
			if op.Checksum == "" {
				results = append(results, map[string]any{
					"filename": op.From, "success": false, "message": "missing checksum",
				})
				continue
			}
			fromPath := filepath.Join(dir, filepath.Base(op.From))
			toPath := filepath.Join(dir, filepath.Base(op.To))
			_ = os.MkdirAll(filepath.Dir(toPath), 0755)
			err := os.Rename(fromPath, toPath)
			r := map[string]any{"filename": op.From, "success": true, "message": "renamed"}
			if err != nil {
				r["success"] = false
				r["message"] = err.Error()
			}
			results = append(results, r)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}
}

// decodeBatchRequest 从请求体解码 POST 批量接口的 JSON；解码失败返回 nil。
func decodeBatchRequest[T any](r *http.Request) *T {
	body, _ := io.ReadAll(r.Body)
	r.Body.Close()
	var req T
	if err := json.Unmarshal(body, &req); err != nil {
		return nil
	}
	return &req
}

func TestFileClientAccessKey(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	// 配置了 AccessKey/SK → 对应访问器返回该值
	c := NewFileClient("http://example.invalid", WithAccessKey("test-ak", "test-sk"))
	if got := c.AccessKey(); got != "test-ak" {
		t.Fatalf("AccessKey() = %q, want test-ak", got)
	}
	if got := c.AccessKeySecret(); got != "test-sk" {
		t.Fatalf("AccessKeySecret() = %q, want test-sk", got)
	}
	// 未配置 → 空串
	plain := NewFileClient("http://example.invalid")
	if got := plain.AccessKeySecret(); got != "" {
		t.Fatalf("AccessKeySecret() = %q, want empty", got)
	}
}

func TestFileClient_Upload_HappyPath(t *testing.T) {
	t.Parallel()
	ts, _ := newMockServer(t)

	srcDir := t.TempDir()
	src := filepath.Join(srcDir, "a.txt")
	if err := os.WriteFile(src, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}

	c := NewFileClient(ts.URL)
	res, err := c.Upload(t.Context(), src, "a.txt")
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if !res.Success {
		t.Fatalf("upload failed: %+v", res)
	}
}

func TestFileClient_Upload_MissingFile(t *testing.T) {
	t.Parallel()
	ts, _ := newMockServer(t)
	c := NewFileClient(ts.URL)
	if _, err := c.Upload(t.Context(), "/non/existent/path", "x.txt"); err == nil {
		t.Fatal("expected error when local file missing")
	}
}

func TestFileClient_Download_RoundTrip(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)
	// 在服务端目录预放一个文件
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("world"), 0644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "got.txt")
	c := NewFileClient(ts.URL)
	if err := c.Download(t.Context(), "b.txt", out); err != nil {
		t.Fatalf("Download: %v", err)
	}
	got, _ := os.ReadFile(out)
	if string(got) != "world" {
		t.Fatalf("want world, got %q", got)
	}
}

func TestFileClient_Download_NotFound(t *testing.T) {
	t.Parallel()
	ts, _ := newMockServer(t)
	c := NewFileClient(ts.URL)
	out := filepath.Join(t.TempDir(), "nope.txt")
	if err := c.Download(t.Context(), "nope.txt", out); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestFileClient_List(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)
	_ = os.WriteFile(filepath.Join(dir, "x.txt"), []byte("1"), 0644)
	_ = os.WriteFile(filepath.Join(dir, "y.txt"), []byte("22"), 0644)

	c := NewFileClient(ts.URL)
	files, err := c.List(t.Context(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("want 2 files, got %d", len(files))
	}
	if files[0].Name != "x.txt" || files[1].Name != "y.txt" {
		t.Fatalf("unexpected file names: %v, %v", files[0].Name, files[1].Name)
	}
}

func TestFileClient_Stat(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)
	_ = os.WriteFile(filepath.Join(dir, "s.txt"), []byte("xy"), 0644)

	c := NewFileClient(ts.URL)
	info, err := c.Stat(t.Context(), "s.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Size != 2 {
		t.Fatalf("want size 2, got %d", info.Size)
	}
	if info.Checksum == "" {
		t.Fatal("expected non-empty checksum")
	}
}

func TestFileClient_Stat_NotFound(t *testing.T) {
	t.Parallel()
	ts, _ := newMockServer(t)
	c := NewFileClient(ts.URL)
	if _, err := c.Stat(t.Context(), "missing.txt"); err == nil {
		t.Fatal("expected error")
	}
}

func TestFileClient_Rename(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)
	_ = os.WriteFile(filepath.Join(dir, "old.txt"), []byte("z"), 0644)

	c := NewFileClient(ts.URL)
	info, err := c.Stat(t.Context(), "old.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if err := c.Rename(t.Context(), "old.txt", "new.txt", info.Checksum); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.txt")); err != nil {
		t.Fatalf("expected new.txt to exist: %v", err)
	}
}

func TestFileClient_Delete_RemoteChecksum(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)
	// 预上传一个文件
	if err := os.WriteFile(filepath.Join(dir, "del.txt"), []byte("delete me"), 0644); err != nil {
		t.Fatal(err)
	}

	c := NewFileClient(ts.URL)
	// 不传 localPath，依赖远端 stat 获取 checksum
	if err := c.Delete(t.Context(), "del.txt", ""); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// 确认文件已从服务端删除
	if _, err := os.Stat(filepath.Join(dir, "del.txt")); !os.IsNotExist(err) {
		t.Fatal("expected file to be deleted on server")
	}
}

func TestFileClient_Delete_LocalCheckMatch(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)
	if err := os.WriteFile(filepath.Join(dir, "match.txt"), []byte("content"), 0644); err != nil {
		t.Fatal(err)
	}

	// 创建本地文件，内容与服务端一致
	srcDir := t.TempDir()
	localPath := filepath.Join(srcDir, "match.txt")
	if err := os.WriteFile(localPath, []byte("content"), 0644); err != nil {
		t.Fatal(err)
	}

	c := NewFileClient(ts.URL)
	if err := c.Delete(t.Context(), "match.txt", localPath); err != nil {
		t.Fatalf("Delete with --check-local should succeed: %v", err)
	}
}

func TestFileClient_Delete_LocalCheckMismatch(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)
	if err := os.WriteFile(filepath.Join(dir, "mismatch.txt"), []byte("remote content"), 0644); err != nil {
		t.Fatal(err)
	}

	// 创建本地文件，内容不同
	srcDir := t.TempDir()
	localPath := filepath.Join(srcDir, "mismatch.txt")
	if err := os.WriteFile(localPath, []byte("local content"), 0644); err != nil {
		t.Fatal(err)
	}

	c := NewFileClient(ts.URL)
	if err := c.Delete(t.Context(), "mismatch.txt", localPath); err == nil {
		t.Fatal("expected error when --check-local content mismatches")
	}
}

func TestFileClient_Delete_FileNotFound(t *testing.T) {
	t.Parallel()
	ts, _ := newMockServer(t)
	c := NewFileClient(ts.URL)
	if err := c.Delete(t.Context(), "nonexistent.txt", ""); err == nil {
		t.Fatal("expected error for nonexistent file")
	}
}

func TestFileClient_Rename_RequiresChecksum(t *testing.T) {
	t.Parallel()
	ts, _ := newMockServer(t)
	c := NewFileClient(ts.URL)
	err := c.Rename(t.Context(), "a", "b", "")
	if err == nil || !strings.Contains(err.Error(), "fromChecksum") {
		t.Fatalf("expected fromChecksum required error, got %v", err)
	}
}

// TestClient_Search 测试 Search 方法的基本搜索功能。
func TestClient_Search(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)

	// 在服务端目录创建测试文件
	for _, name := range []string{"alpha.txt", "beta.txt", "gamma.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}

	c := NewFileClient(ts.URL)

	// 搜索 "beta" -> 只返回 beta.txt
	files, err := c.Search(t.Context(), "beta")
	if err != nil {
		t.Fatalf("Search beta: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("want 1 file, got %d", len(files))
	}
	if files[0].Name != "beta.txt" {
		t.Fatalf("want beta.txt, got %s", files[0].Name)
	}

	// 搜索空字符串 -> 返回空列表
	files, err = c.Search(t.Context(), "")
	if err != nil {
		t.Fatalf("Search empty: %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("want 0 files for empty search, got %d", len(files))
	}
}

// TestClient_BatchDelete 测试 BatchDelete 方法。
func TestClient_BatchDelete(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)

	// 在服务端目录创建多个测试文件
	for _, name := range []string{"del1.txt", "del2.txt", "keep.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// 先 stat 获取 checksum
	c := NewFileClient(ts.URL)
	info1, err := c.Stat(t.Context(), "del1.txt")
	if err != nil {
		t.Fatalf("Stat del1.txt: %v", err)
	}
	info2, err := c.Stat(t.Context(), "del2.txt")
	if err != nil {
		t.Fatalf("Stat del2.txt: %v", err)
	}

	results, err := c.BatchDelete(t.Context(), []BatchDeleteFile{
		{Filename: "del1.txt", Checksum: info1.Checksum},
		{Filename: "del2.txt", Checksum: info2.Checksum},
	})
	if err != nil {
		t.Fatalf("BatchDelete: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("want 2 results, got %d", len(results))
	}
	for _, r := range results {
		if !r.Success {
			t.Fatalf("expected success for %s: %s", r.Filename, r.Message)
		}
	}

	// 确认文件已被删除
	if _, err := os.Stat(filepath.Join(dir, "del1.txt")); !os.IsNotExist(err) {
		t.Fatal("expected del1.txt to be deleted")
	}
	if _, err := os.Stat(filepath.Join(dir, "del2.txt")); !os.IsNotExist(err) {
		t.Fatal("expected del2.txt to be deleted")
	}
	// keep.txt 应保留
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatal("expected keep.txt to remain")
	}
}

// TestClient_BatchDelete_ContinueOnError 测试批量删除中单个失败不影响其余。
func TestClient_BatchDelete_ContinueOnError(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)

	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}

	c := NewFileClient(ts.URL)
	info, errStat := c.Stat(t.Context(), "a.txt")
	if errStat != nil {
		t.Fatalf("Stat a.txt: %v", errStat)
	}

	// 在批量删除中包含不存在的文件
	results, err := c.BatchDelete(t.Context(), []BatchDeleteFile{
		{Filename: "a.txt", Checksum: info.Checksum},
		{Filename: "nonexistent.txt", Checksum: "deadbeef"},
	})
	if err != nil {
		t.Fatalf("BatchDelete: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("want 2 results, got %d", len(results))
	}

	// 第一个应该成功
	if !results[0].Success {
		t.Fatalf("expected a.txt to succeed: %s", results[0].Message)
	}
	// 不存在的文件应该失败
	if results[1].Success {
		t.Fatal("expected nonexistent.txt to fail")
	}
}

// TestClient_BatchRename 测试 BatchRename 方法。
func TestClient_BatchRename(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)

	for _, name := range []string{"old1.txt", "old2.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}

	c := NewFileClient(ts.URL)
	info1, err1 := c.Stat(t.Context(), "old1.txt")
	if err1 != nil {
		t.Fatalf("Stat old1.txt: %v", err1)
	}
	info2, err2 := c.Stat(t.Context(), "old2.txt")
	if err2 != nil {
		t.Fatalf("Stat old2.txt: %v", err2)
	}

	results, err := c.BatchRename(t.Context(), []BatchRenameOp{
		{From: "old1.txt", To: "new1.txt", Checksum: info1.Checksum},
		{From: "old2.txt", To: "new2.txt", Checksum: info2.Checksum},
	})
	if err != nil {
		t.Fatalf("BatchRename: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("want 2 results, got %d", len(results))
	}
	for _, r := range results {
		if !r.Success {
			t.Fatalf("expected success for %s: %s", r.Filename, r.Message)
		}
	}

	// 验证新文件名存在，旧文件名不存在
	if _, err := os.Stat(filepath.Join(dir, "new1.txt")); err != nil {
		t.Fatal("expected new1.txt to exist")
	}
	if _, err := os.Stat(filepath.Join(dir, "new2.txt")); err != nil {
		t.Fatal("expected new2.txt to exist")
	}
	if _, err := os.Stat(filepath.Join(dir, "old1.txt")); !os.IsNotExist(err) {
		t.Fatal("expected old1.txt to be gone")
	}
	if _, err := os.Stat(filepath.Join(dir, "old2.txt")); !os.IsNotExist(err) {
		t.Fatal("expected old2.txt to be gone")
	}
}

// TestClient_BatchRename_MissingChecksum 测试缺少 checksum 时批量重命名继续处理。
func TestClient_BatchRename_MissingChecksum(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)

	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}

	c := NewFileClient(ts.URL)
	info, err := c.Stat(t.Context(), "a.txt")
	if err != nil {
		t.Fatalf("Stat a.txt: %v", err)
	}

	// 第一条合法，第二条缺 checksum
	results, err := c.BatchRename(t.Context(), []BatchRenameOp{
		{From: "a.txt", To: "a_renamed.txt", Checksum: info.Checksum},
		{From: "b.txt", To: "b_renamed.txt", Checksum: ""},
	})
	if err != nil {
		t.Fatalf("BatchRename: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("want 2 results, got %d", len(results))
	}
	if !results[0].Success {
		t.Fatalf("expected a.txt to succeed: %s", results[0].Message)
	}
	if results[1].Success {
		t.Fatal("expected b.txt (empty checksum) to fail")
	}

	// a.txt 已改名，b.txt 不变
	if _, err := os.Stat(filepath.Join(dir, "a_renamed.txt")); err != nil {
		t.Fatal("expected a_renamed.txt to exist")
	}
	if _, err := os.Stat(filepath.Join(dir, "b.txt")); err != nil {
		t.Fatal("expected b.txt to remain")
	}
}

// TestClient_ListWithPagination 测试分页列表功能。
func TestClient_ListWithPagination(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)

	// 创建 6 个文件
	for i := range 6 {
		name := fmt.Sprintf("file_%d.txt", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}

	c := NewFileClient(ts.URL)

	// limit=3，第一页
	files, total, err := c.ListWithPagination(t.Context(), 0, 3)
	if err != nil {
		t.Fatalf("ListWithPagination: %v", err)
	}
	if len(files) != 3 {
		t.Fatalf("want 3 files on first page, got %d", len(files))
	}
	if total < 6 {
		t.Fatalf("expected total >= 6, got %d", total)
	}

	// limit=3，第二页 -> 应返回 3 个文件
	files, _, err = c.ListWithPagination(t.Context(), 3, 3)
	if err != nil {
		t.Fatalf("ListWithPagination page 2: %v", err)
	}
	if len(files) != 3 {
		t.Fatalf("want 3 files on second page, got %d", len(files))
	}

	// limit=5，offset=0 -> 返回 5 个文件
	files, _, err = c.ListWithPagination(t.Context(), 0, 5)
	if err != nil {
		t.Fatalf("ListWithPagination limit=5: %v", err)
	}
	if len(files) != 5 {
		t.Fatalf("want 5 files, got %d", len(files))
	}
}

// TestClient_ListWithPagination_NoLimit 测试不分页的情况。
func TestClient_ListWithPagination_NoLimit(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)

	for i := range 4 {
		name := fmt.Sprintf("n%d.txt", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}

	c := NewFileClient(ts.URL)

	// limit=0 表示不限制
	files, total, err := c.ListWithPagination(t.Context(), 0, 0)
	if err != nil {
		t.Fatalf("ListWithPagination: %v", err)
	}
	if len(files) != 4 {
		t.Fatalf("want 4 files, got %d", len(files))
	}
	if total != 4 {
		t.Fatalf("want total=4, got %d", total)
	}
}

// TestClient_ShouldAutoChunk 测试 ShouldAutoChunk 的判断逻辑。
func TestClient_ShouldAutoChunk(t *testing.T) {
	t.Parallel()

	// 小文件 -> false
	if ShouldAutoChunk(1024) {
		t.Fatal("ShouldAutoChunk(1024) should be false")
	}

	// 刚好等于阈值 -> false
	if ShouldAutoChunk(size.AutoChunkThreshold) {
		t.Fatal("ShouldAutoChunk(AutoChunkThreshold) should be false")
	}

	// 超过阈值 -> true
	if !ShouldAutoChunk(size.AutoChunkThreshold + 1) {
		t.Fatal("ShouldAutoChunk(AutoChunkThreshold+1) should be true")
	}

	// 大文件 -> true
	if !ShouldAutoChunk(size.AutoChunkThreshold * 2) {
		t.Fatal("ShouldAutoChunk(AutoChunkThreshold*2) should be true")
	}
}

// TestFileClient_NewFileClient_EmptyURL 验证空 URL 时创建客户端 panic。
func TestFileClient_NewFileClient_EmptyURL(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic for empty serverURL")
		}
	}()
	NewFileClient("")
}

func TestWithInsecureTLS(t *testing.T) {
	t.Parallel()
	c := NewFileClient("https://127.0.0.1:18083", WithInsecureTLS())
	if c.httpClient == nil {
		t.Fatal("httpClient should not be nil")
	}
	transport, ok := c.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatal("expected *http.Transport")
	}
	if transport.TLSClientConfig == nil {
		t.Fatal("expected TLSClientConfig to be set")
	}
	if !transport.TLSClientConfig.InsecureSkipVerify {
		t.Error("expected InsecureSkipVerify to be true")
	}
	// 验证 timeout 被保留
	if c.httpClient.Timeout != 300*time.Second {
		t.Errorf("expected timeout 300s, got %v", c.httpClient.Timeout)
	}
}

func TestWithInsecureTLS_PreservesCustomTimeout(t *testing.T) {
	t.Parallel()
	c := NewFileClient("https://127.0.0.1:18083",
		WithTimeout(10*time.Second),
		WithInsecureTLS(),
	)
	if c.httpClient.Timeout != 10*time.Second {
		t.Errorf("expected timeout 10s, got %v", c.httpClient.Timeout)
	}
	transport, ok := c.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatal("expected *http.Transport")
	}
	if !transport.TLSClientConfig.InsecureSkipVerify {
		t.Error("expected InsecureSkipVerify to be true")
	}
}

// TestFileClient_Download_ToSpecifiedPath 验证指定输出路径的下载功能。
func TestFileClient_Download_ToSpecifiedPath(t *testing.T) {
	t.Parallel()
	ts, _ := newMockServer(t)

	// 先上传一个文件
	src := filepath.Join(t.TempDir(), "b.txt")
	if err := os.WriteFile(src, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	c := NewFileClient(ts.URL)
	if _, err := c.Upload(t.Context(), src, "b.txt"); err != nil {
		t.Fatalf("upload failed: %v", err)
	}
	// 使用 TempDir 中的路径作为 outputPath，避免写入 CWD
	tmpDir := t.TempDir()
	outputPath := filepath.Join(tmpDir, "b.txt")
	if err := c.Download(t.Context(), "b.txt", outputPath); err != nil {
		t.Fatalf("download failed: %v", err)
	}
	if _, err := os.Stat(outputPath); err != nil {
		t.Fatalf("downloaded file not found: %v", err)
	}
	data, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read downloaded file failed: %v", err)
	}
	if string(data) != "hello" {
		t.Fatalf("content mismatch: got %q, want %q", string(data), "hello")
	}
}

// TestFileClient_Download_EmptyOutputPath 验证空 outputPath 默认使用 filename 作为下载路径。
//
// **不并行**：本用例切换进程级 CWD（`t.Chdir`）——在 `t.Parallel()` 下那是数据竞争
// （其它并行用例的相对路径会跟着漂移）。此前用 `os.Chdir` + Cleanup，编译器与门禁都发现不了，
// 换成 `t.Chdir` 后 testing 直接拒绝并行（正是我们要的信号）。
func TestFileClient_Download_EmptyOutputPath(t *testing.T) {
	ts, _ := newMockServer(t)

	// 先上传一个文件
	src := filepath.Join(t.TempDir(), "empty_output_test.txt")
	if err := os.WriteFile(src, []byte("empty output test"), 0644); err != nil {
		t.Fatal(err)
	}
	c := NewFileClient(ts.URL)
	if _, err := c.Upload(t.Context(), src, "empty_output_test.txt"); err != nil {
		t.Fatalf("upload failed: %v", err)
	}

	// 切换到临时目录，避免下载到 CWD（t.Chdir 自动恢复且禁止并行）。
	tmpDir := t.TempDir()
	t.Chdir(tmpDir)

	// 传入空 outputPath，应使用 filename 作为路径
	if err := c.Download(t.Context(), "empty_output_test.txt", ""); err != nil {
		t.Fatalf("download with empty outputPath failed: %v", err)
	}
	expectedPath := filepath.Join(tmpDir, "empty_output_test.txt")
	if _, err := os.Stat(expectedPath); err != nil {
		t.Fatalf("downloaded file not found at default path: %v", err)
	}
	data, err := os.ReadFile(expectedPath)
	if err != nil {
		t.Fatalf("read downloaded file failed: %v", err)
	}
	if string(data) != "empty output test" {
		t.Fatalf("content mismatch: got %q, want %q", string(data), "empty output test")
	}
}

// TestFileClient_Search_ServerError 验证服务端返回非 200 时的错误处理。
func TestFileClient_Search_ServerError(t *testing.T) {
	t.Parallel()
	// 使用自定义 mux，不注册 search 默认 handler，避免重复注册 panic
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/files/search", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if _, err := c.Search(t.Context(), "test"); err == nil {
		t.Fatal("expected error for server error")
	}
}

// TestFileClient_List_ServerError 验证 List 服务端返回非 200 时的错误处理。
func TestFileClient_List_ServerError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/files", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if _, err := c.List(t.Context()); err == nil {
		t.Fatal("expected error for server error")
	}
}

// TestFileClient_BatchDelete_ServerError 验证 BatchDelete 服务端非 200 时的错误处理。
func TestFileClient_BatchDelete_ServerError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/batch/delete", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if _, err := c.BatchDelete(t.Context(), []BatchDeleteFile{
		{Filename: "a.txt", Checksum: "abc"},
	}); err == nil {
		t.Fatal("expected error for server error")
	}
}

// TestFileClient_BatchRename_ServerError 验证 BatchRename 服务端非 200 时的错误处理。
func TestFileClient_BatchRename_ServerError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/batch/rename", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if _, err := c.BatchRename(t.Context(), []BatchRenameOp{
		{From: "a.txt", To: "b.txt", Checksum: "abc"},
	}); err == nil {
		t.Fatal("expected error for server error")
	}
}

// TestFileClient_Rename_ServerError 验证 Rename 服务端非 200 时的错误处理。
func TestFileClient_Rename_ServerError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /rename", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if err := c.Rename(t.Context(), "a.txt", "b.txt", "abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890"); err == nil {
		t.Fatal("expected error for server error")
	}
}

// TestFileClient_Rename_EmptyFrom 验证 Rename 空 from 时的校验。
func TestFileClient_Rename_EmptyFrom(t *testing.T) {
	t.Parallel()
	c := NewFileClient("http://127.0.0.1:9999")
	if err := c.Rename(t.Context(), "", "b.txt", "abc"); err == nil {
		t.Fatal("expected error for empty from")
	}
}

// TestFileClient_Rename_EmptyTo 验证 Rename 空 to 时的校验。
func TestFileClient_Rename_EmptyTo(t *testing.T) {
	t.Parallel()
	c := NewFileClient("http://127.0.0.1:9999")
	if err := c.Rename(t.Context(), "a.txt", "", "abc"); err == nil {
		t.Fatal("expected error for empty to")
	}
}

// TestFileClient_Rename_EmptyChecksum 验证 Rename 空 checksum 时的校验。
func TestFileClient_Rename_EmptyChecksum(t *testing.T) {
	t.Parallel()
	c := NewFileClient("http://127.0.0.1:9999")
	if err := c.Rename(t.Context(), "a.txt", "b.txt", ""); err == nil {
		t.Fatal("expected error for empty checksum")
	}
}

// TestFileClient_ListWithPagination_ServerError 验证 ListWithPagination 服务端非 200。
func TestFileClient_ListWithPagination_ServerError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/files", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if _, _, err := c.ListWithPagination(t.Context(), 0, 10); err == nil {
		t.Fatal("expected error for server error")
	}
}

// TestCalculateChecksum_NonExistentFile 验证不存在的文件返回错误。
func TestCalculateChecksum_NonExistentFile(t *testing.T) {
	t.Parallel()
	if _, err := calculateChecksum("/nonexistent/path/file.txt"); err == nil {
		t.Fatal("expected error for non-existent file")
	}
}

// TestFileClient_Stat_EmptyFilename 验证 Stat 空 filename 时的校验。
func TestFileClient_Stat_EmptyFilename(t *testing.T) {
	t.Parallel()
	c := NewFileClient("http://127.0.0.1:9999")
	if _, err := c.Stat(t.Context(), ""); err == nil {
		t.Fatal("expected error for empty filename")
	}
}

// TestFileClient_Stat_ServerError 验证 Stat 服务端非 200 时的错误处理。
func TestFileClient_Stat_ServerError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("HEAD /api/files/stat", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if _, err := c.Stat(t.Context(), "test.txt"); err == nil {
		t.Fatal("expected error for server error")
	}
}

// TestFileClient_Download_ServerError 验证 Download 服务端非 200 时的错误处理。
func TestFileClient_Download_ServerError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /download", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if err := c.Download(t.Context(), "test.txt", "out.txt"); err == nil {
		t.Fatal("expected error for server error")
	}
}

// TestFileClient_Download_FallbackToProxy 验证直连失败（连接断开）时经回退代理下载成功，
// 以及直连成功时不会触发代理。
func TestFileClient_Download_FallbackToProxy(t *testing.T) {
	t.Parallel()
	var proxyHits atomic.Int64
	// 代理 server：返回 200 与文件内容（同时记录收到请求次数）。
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		sum := sha256.Sum256([]byte("proxied-content"))
		w.Header().Set("X-File-Checksum", hex.EncodeToString(sum[:]))
		_, _ = w.Write([]byte("proxied-content"))
	}))
	t.Cleanup(proxySrv.Close)

	// 直连 server：handler 主动断开连接，使 hc.Do 返回网络类错误。
	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, _, _ := hj.Hijack()
		_ = conn.Close()
	}))
	t.Cleanup(directSrv.Close)

	// 场景 1：直连失败 → 经代理成功下载。
	out := filepath.Join(t.TempDir(), "got.txt")
	c := NewFileClient(directSrv.URL, WithDownloadProxy(proxySrv.URL))
	if err := c.Download(t.Context(), "b.txt", out); err != nil {
		t.Fatalf("Download via proxy: %v", err)
	}
	got, _ := os.ReadFile(out)
	if string(got) != "proxied-content" {
		t.Fatalf("content = %q, want proxied-content", got)
	}
	if proxyHits.Load() == 0 {
		t.Fatal("直连失败时代理应收到请求")
	}

	// 场景 2：直连成功的主机 → 不回退（代理不应新增请求）。
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte("direct-ok"))
		w.Header().Set("X-File-Checksum", hex.EncodeToString(sum[:]))
		_, _ = w.Write([]byte("direct-ok"))
	}))
	t.Cleanup(okSrv.Close)
	before := proxyHits.Load()
	out2 := filepath.Join(t.TempDir(), "ok.txt")
	c2 := NewFileClient(okSrv.URL, WithDownloadProxy(proxySrv.URL))
	if err := c2.Download(t.Context(), "a.txt", out2); err != nil {
		t.Fatalf("direct Download: %v", err)
	}
	got2, _ := os.ReadFile(out2)
	if string(got2) != "direct-ok" {
		t.Fatalf("content = %q, want direct-ok", got2)
	}
	if after := proxyHits.Load(); after != before {
		t.Fatalf("直连成功后不应触发代理：hits %d → %d", before, after)
	}
}

// TestFileClient_Delete_LocalPathChecksumError 验证删除时本地文件不可读时的错误。
func TestFileClient_Delete_LocalPathChecksumError(t *testing.T) {
	t.Parallel()
	ts, dir := newMockServer(t)
	if err := os.WriteFile(filepath.Join(dir, "test.txt"), []byte("test"), 0644); err != nil {
		t.Fatal(err)
	}

	c := NewFileClient(ts.URL)
	err := c.Delete(t.Context(), "test.txt", "/nonexistent/path/local.txt")
	if err == nil {
		t.Fatal("expected error for missing local file")
	}
}

// TestFileClient_Delete_ServerError 验证 Delete 服务端非 200 时的错误处理。
func TestFileClient_Delete_ServerError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("HEAD /api/files/stat", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Header().Set("X-File-Checksum", "abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890")
	})
	mux.HandleFunc("POST /delete", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if err := c.Delete(t.Context(), "test.txt", ""); err == nil {
		t.Fatal("expected error for server error")
	}
}

// TestFileClient_Delete_StatFailure 验证 Delete 时 Stat 失败的情况。
func TestFileClient_Delete_StatFailure(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("HEAD /api/files/stat", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL) // 不注册 Head API，Stat 会失败
	if err := c.Delete(t.Context(), "test.txt", ""); err == nil {
		t.Fatal("expected error for stat failure")
	}
}

// TestClientListVersions_ServerError 验证版本 API 服务端非 200 时的错误处理。
func TestClientListVersions_ServerError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/versions", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if _, err := c.ListVersions(t.Context(), "test.txt"); err == nil {
		t.Fatal("expected error for server error")
	}
}

// TestClientRestoreVersion_ServerError 验证版本恢复 API 服务端非 200 时的错误处理。
func TestClientRestoreVersion_ServerError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/versions/restore", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if err := c.RestoreVersion(t.Context(), "test.txt", 1); err == nil {
		t.Fatal("expected error for server error")
	}
}

// TestClientDeleteVersion_ServerError 验证版本删除 API 服务端非 200 时的错误处理。
func TestClientDeleteVersion_ServerError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /api/versions", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if err := c.DeleteVersion(t.Context(), "test.txt", 1); err == nil {
		t.Fatal("expected error for server error")
	}
}

// TestClientListVersions_RequestError 验证版本 API 请求层面的错误路径。
func TestClientListVersions_RequestError(t *testing.T) {
	t.Parallel()
	c := NewFileClient("http://127.0.0.1:1") // 预期连接被拒
	if _, err := c.ListVersions(t.Context(), "test.txt"); err == nil {
		t.Fatal("expected error for connection refused")
	}
}

// TestClientRestoreVersion_SuccessFalse 验证 RestoreVersion 返回 success=false。
func TestClientRestoreVersion_SuccessFalse(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/versions/restore", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":false,"message":"version not found"}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if err := c.RestoreVersion(t.Context(), "test.txt", 999); err == nil {
		t.Fatal("expected error for success=false response")
	}
}

// TestClientDeleteVersion_SuccessFalse 验证 DeleteVersion 返回 success=false。
func TestClientDeleteVersion_SuccessFalse(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /api/versions", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":false,"message":"version not found"}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if err := c.DeleteVersion(t.Context(), "test.txt", 999); err == nil {
		t.Fatal("expected error for success=false response")
	}
}

// TestClientBatchRename_MissingChecksum 验证 BatchRename 缺失 checksum 时服务端返回错误。
func TestClientBatchRename_MissingChecksum(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/batch/rename", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Operations []struct {
				From     string `json:"from"`
				To       string `json:"to"`
				Checksum string `json:"checksum"`
			} `json:"operations"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, `{"results":[]}`, http.StatusBadRequest)
			return
		}
		// 检查是否有操作的 checksum 为空
		for _, op := range req.Operations {
			if op.Checksum == "" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"results":[{"filename":"a.txt","success":false,"message":"missing checksum"}]}`))
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"results":[{"filename":"a.txt","success":true,"message":"renamed"}]}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	results, err := c.BatchRename(t.Context(), []BatchRenameOp{
		{From: "a.txt", To: "b.txt"},
	})
	if err != nil {
		t.Fatalf("BatchRename: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("want 1 result, got %d", len(results))
	}
	if results[0].Success {
		t.Fatal("expected failure for missing checksum")
	}
}

// TestFileClient_Upload_BusinessError 验证 Upload 业务层面的错误。
func TestFileClient_Upload_BusinessError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /upload", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":false,"message":"storage full"}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	srcDir := t.TempDir()
	src := filepath.Join(srcDir, "a.txt")
	if err := os.WriteFile(src, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}

	c := NewFileClient(ts.URL)
	res, err := c.Upload(t.Context(), src, "remote.txt")
	if err == nil {
		t.Fatal("expected error for business failure")
	}
	if res != nil && res.Success {
		t.Fatal("expected success=false in response")
	}
}

// TestFileClient_Upload_ProgressCallback 验证 Upload 带进度回调用不 panic。
func TestFileClient_Upload_ProgressCallback(t *testing.T) {
	t.Parallel()
	ts, _ := newMockServer(t)

	srcDir := t.TempDir()
	src := filepath.Join(srcDir, "a.txt")
	if err := os.WriteFile(src, []byte("test progress data"), 0644); err != nil {
		t.Fatal(err)
	}

	var called bool
	c := NewFileClient(ts.URL, WithProgress(func(_ string, _, _ int64) {
		called = true
	}))
	if _, err := c.Upload(t.Context(), src, "remote.txt"); err != nil {
		t.Fatalf("Upload failed: %v", err)
	}
	if !called {
		t.Error("progress callback was not called during upload")
	}
}

// TestLoadConfig_NotExistWithCreateError 验证配置文件不存在且创建失败的情况。
func TestLoadConfig_NotExistWithCreateError(t *testing.T) {
	t.Parallel()
	// 父目录不存在时，LoadConfig 应返回默认配置，不创建文件
	readOnlyDir := t.TempDir()
	nonexistentPath := filepath.Join(readOnlyDir, "subdir", "sclient.yaml")
	cfg, err := LoadConfig(nonexistentPath)
	if err != nil {
		t.Fatalf("LoadConfig on nonexistent path should not error, got: %v", err)
	}
	if cfg.ServerURL != "https://127.0.0.1:18083" {
		t.Errorf("expected default ServerURL, got %q", cfg.ServerURL)
	}
	// 文件不应被创建
	if _, err := os.Stat(nonexistentPath); !os.IsNotExist(err) {
		t.Errorf("expected config file to not be created at %s", nonexistentPath)
	}
}

// TestClientListVersions_UnmarshalError 验证版本列表解析失败。
func TestClientListVersions_UnmarshalError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/versions", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`invalid json`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	c := NewFileClient(ts.URL)
	if _, err := c.ListVersions(t.Context(), "test.txt"); err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

// TestClientBatchDelete_NilFiles 验证 BatchDelete 传入 nil 时的错误处理。
func TestClientBatchDelete_NilFiles(t *testing.T) {
	t.Parallel()
	// 测试空列表不 panic
	c := NewFileClient("http://127.0.0.1:1")
	if _, err := c.BatchDelete(t.Context(), nil); err == nil {
		t.Fatal("expected error for nil files")
	}
	// 验证空列表也返回错误
	if _, err := c.BatchDelete(t.Context(), []BatchDeleteFile{}); err == nil {
		t.Fatal("expected error for empty files list")
	}
}

// TestLoadFromProvider_IgnoresLegacyTunnelKey 验证 LoadFromProvider 忽略已废除的 tunnel_key。
func TestLoadFromProvider_IgnoresLegacyTunnelKey(t *testing.T) {
	t.Parallel()
	p := mapProvider{m: map[string]any{
		"server_url": "http://test:8080",
		"tunnel_key": strings.Repeat("a", 64), // 废字段，应被忽略
		"timeout":    60,
		"chunk_size": 4194304,
	}}

	cfg, err := LoadFromProvider(p)
	if err != nil {
		t.Fatalf("LoadFromProvider failed: %v", err)
	}
	if cfg.ServerURL != "http://test:8080" {
		t.Errorf("expected ServerURL preserved, got %q", cfg.ServerURL)
	}
	if cfg.Timeout != 60 {
		t.Errorf("expected Timeout=60, got %d", cfg.Timeout)
	}
}

// TestLoadFromProvider_UnmarshalError 验证 LoadFromProvider 在不可反序列化配置时返回错误。
func TestLoadFromProvider_UnmarshalError(t *testing.T) {
	t.Parallel()
	// timeout 字段 int 类型，使用字符串触发 json 解析类型不匹配
	p := mapProvider{m: map[string]any{"timeout": "not-a-number"}}
	_, err := LoadFromProvider(p)
	if err == nil {
		t.Fatal("expected error for invalid timeout type")
	}
}

// pipeTestTransportName 返回 TestGetTunnelMux 注册的 xfer 传输层名字。
//
// 名字必须带测试身份（t.Name()）：xfer.TransportRegistry 是**进程级全局**注册表，
// 同名注册会覆盖先注册者（plugin.Registry 语义），并行用例必须各用各的键，否则会拨号到
// 别的测试注册的服务端（实测表现为 pin 校验失败）。
func pipeTestTransportName(t *testing.T) string {
	t.Helper()
	return "pipe-test-" + t.Name()
}

// registerPipeTestTransport 注册 TestGetTunnelMux 用的测试传输层，并只在自己的 cleanup 里
// 移除**自己注册的那个键**（每个测试各删各的，互不波及）。
//
// 为什么不用 xfer.TransportRegistry.Clear()：该注册表是**进程级全局**的，Clear 会把与它
// 并发运行的其它测试注册的传输层一并删掉（identity_options_test.go 的 pipepin-* 用例）；
// 对方随后的 xfer.Get 得到 nil ⇒ getTunnelMux 直接返回「xfer 传输层 ... 未注册」而不 Dial。
// CI 实证 run 34949138918（SonarQube job）：同名断言「握手失败重试应重新建立 mux（Dial=2）,
// 实际 1」。回归用例见 TestFileClient_XferTunnel_RetrySurvivesPeerTestCleanup。
func registerPipeTestTransport(t *testing.T) string {
	t.Helper()
	name := pipeTestTransportName(t)
	xfer.Register(&xfer.Transport{
		Name: name,
		Dial: func(_ context.Context, _ string) (xfer.Conn, error) {
			a, b := xfertest.Pipe()
			// 丢弃 b 端（作为 server 端，由 mux 的 listener 侧使用）。
			// 注意：当前测试只验证 getTunnelMux 创建和缓存，不发送数据，所以丢弃 b 端不影响。
			// 如果将来要扩展为发送请求的测试，需要在独立 goroutine 中运行 b 端作为 server。
			_ = b
			return a, nil
		},
	})
	t.Cleanup(func() { xfer.TransportRegistry.Delete(name) })
	return name
}

// TestGetTunnelMux 测试 getTunnelMux 方法的两种场景：
// 1. 首次创建 tunnel mux（无已有连接）
// 2. 复用已创建的 tunnel mux（已有存活连接）
func TestGetTunnelMux(t *testing.T) {
	t.Parallel()

	// 注册一个基于 xfertest.Pipe 的测试传输层（cleanup 只移除本测试自己的键）
	name := registerPipeTestTransport(t)

	t.Run("create_new", func(t *testing.T) {
		assertTunnelMuxCreated(t, name)
	})

	t.Run("reuse_existing", func(t *testing.T) {
		assertTunnelMuxReused(t, name)
	})
}

// newTestTunnelClient 构造带指定 xfer 传输层的测试客户端，并注册清理关闭缓存 mux。
func newTestTunnelClient(t *testing.T, name string) *FileClient {
	t.Helper()
	c := NewFileClient("http://127.0.0.1:18083",
		WithXfer(name, "http://127.0.0.1:18083", ""),
	)
	t.Cleanup(func() { closeTunnelMux(c) })
	return c
}

// closeTunnelMux 关闭 FileClient 缓存的 tunnel mux（并发安全）。
func closeTunnelMux(c *FileClient) {
	c.tunnelMuxMu.Lock()
	if c.tunnelMux != nil {
		c.tunnelMux.Close()
	}
	c.tunnelMuxMu.Unlock()
}

// assertTunnelCached 断言 tunnelMux 已缓存到 FileClient。
func assertTunnelCached(t *testing.T, c *FileClient) {
	t.Helper()
	c.tunnelMuxMu.Lock()
	defer c.tunnelMuxMu.Unlock()
	if c.tunnelMux == nil {
		t.Fatal("expected tunnelMux to be cached")
	}
}

// assertTunnelMuxCreated 验证首次 getTunnelMux 创建并缓存 mux。
func assertTunnelMuxCreated(t *testing.T, name string) {
	t.Helper()
	c := newTestTunnelClient(t, name)
	tun, err := c.getTunnelMux(t.Context())
	if err != nil {
		t.Fatalf("getTunnelMux: %v", err)
	}
	if tun == nil {
		t.Fatal("expected non-nil tunnel")
	}
	assertTunnelCached(t, c)
}

// assertTunnelMuxReused 验证第二次 getTunnelMux 复用已缓存 mux。
func assertTunnelMuxReused(t *testing.T, name string) {
	t.Helper()
	c := newTestTunnelClient(t, name)

	// 第一次调用创建
	tun1, err := c.getTunnelMux(t.Context())
	if err != nil {
		t.Fatalf("first getTunnelMux: %v", err)
	}
	if tun1 == nil {
		t.Fatal("expected non-nil tunnel from first call")
	}

	// 第二次调用应复用
	tun2, err := c.getTunnelMux(t.Context())
	if err != nil {
		t.Fatalf("second getTunnelMux: %v", err)
	}
	if tun2 == nil {
		t.Fatal("expected non-nil tunnel from second call")
	}
	// 验证底层 mux 被缓存（getTunnelMux 每次创建新 *Tunnel 包装，但共享同一 mux）
	assertTunnelCached(t, c)
}

// generateTestCert 使用标准库生成临时自签证书，用于 mTLS 测试。
func generateTestCert(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	dir := t.TempDir()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成 ECDSA 密钥失败: %v", err)
	}

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now().Add(-1 * time.Hour),
		NotAfter:              time.Now().Add(1 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}

	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("创建证书失败: %v", err)
	}

	certFile = filepath.Join(dir, "test.crt")
	keyFile = filepath.Join(dir, "test.key")

	if wErr := os.WriteFile(certFile, certPEM(certDER), 0644); wErr != nil {
		t.Fatalf("写入证书文件失败: %v", wErr)
	}

	privBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("编码私钥失败: %v", err)
	}
	if err := os.WriteFile(keyFile, keyPEM(privBytes), 0600); err != nil {
		t.Fatalf("写入私钥文件失败: %v", err)
	}
	return certFile, keyFile
}

// certPEM 将 DER 编码的证书包装为 PEM 格式。
func certPEM(der []byte) []byte {
	var buf bytes.Buffer
	pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	return buf.Bytes()
}

// keyPEM 将 DER 编码的私钥包装为 PEM 格式。
func keyPEM(der []byte) []byte {
	var buf bytes.Buffer
	pem.Encode(&buf, &pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	return buf.Bytes()
}

// TestWithClientCert_FileNotExist 验证证书文件不存在时 WithClientCert(strict=true) panic。
func TestWithClientCert_FileNotExist(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certFile := filepath.Join(dir, "nonexistent.pem")
	keyFile := filepath.Join(dir, "nonexistent-key.pem")

	defer func() {
		if recover() == nil {
			t.Fatal("expected panic when cert file does not exist with WithClientCert(strict=true)")
		}
	}()
	NewFileClient("https://127.0.0.1:18083", WithClientCert(certFile, keyFile, true))
}

// TestWithClientCert_FileNotExist_Warn 验证证书文件不存在时 WithClientCert(strict=false) 静默降级。
func TestWithClientCert_FileNotExist_Warn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certFile := filepath.Join(dir, "nonexistent.pem")
	keyFile := filepath.Join(dir, "nonexistent-key.pem")

	c := NewFileClient("https://127.0.0.1:18083", WithClientCert(certFile, keyFile, false))
	if c == nil {
		t.Fatal("expected non-nil client")
		return
	}
	// 验证加载失败时 Transport 保持「默认 TLS 配置未被显式定制」（隔离副本上
	// TLSClientConfig 仍为 nil，未注入任何证书/Insecure 配置）。
	tr, ok := c.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatal("expected *http.Transport")
	}
	if tr.TLSClientConfig != nil {
		t.Fatal("expected TLSClientConfig to remain nil (default) when cert loading fails")
	}
}

// TestWithClientCert_Exists 验证有效的证书文件能正确加载到 TLSClientConfig。
func TestWithClientCert_Exists(t *testing.T) {
	t.Parallel()
	certFile, keyFile := generateTestCert(t)

	c := NewFileClient("https://127.0.0.1:18083", WithClientCert(certFile, keyFile, true))
	if c == nil {
		t.Fatal("expected non-nil client")
		return
	}

	transport, ok := c.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatal("expected *http.Transport")
	}
	if transport.TLSClientConfig == nil {
		t.Fatal("expected TLSClientConfig to be set")
	}
	if len(transport.TLSClientConfig.Certificates) != 1 {
		t.Fatalf("expected 1 certificate, got %d", len(transport.TLSClientConfig.Certificates))
	}
	if transport.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Errorf("expected MinVersion TLS 1.2, got %d", transport.TLSClientConfig.MinVersion)
	}
	// 验证 InsecureSkipVerify 默认为 false
	if transport.TLSClientConfig.InsecureSkipVerify {
		t.Error("expected InsecureSkipVerify to be false")
	}
	// 验证 timeout 被保留
	if c.httpClient.Timeout != 300*time.Second {
		t.Errorf("expected timeout 300s, got %v", c.httpClient.Timeout)
	}
}

// TestWithClientCert_PreservesInsecureTLS 验证 WithInsecureTLS + WithClientCert 顺序不丢失 InsecureSkipVerify。
func TestWithClientCert_PreservesInsecureTLS(t *testing.T) {
	t.Parallel()
	certFile, keyFile := generateTestCert(t)

	// 先 WithInsecureTLS 再 WithClientCert
	c := NewFileClient("https://127.0.0.1:18083",
		WithInsecureTLS(),
		WithClientCert(certFile, keyFile, true),
	)

	transport, ok := c.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatal("expected *http.Transport")
	}
	if transport.TLSClientConfig == nil {
		t.Fatal("expected TLSClientConfig to be set")
	}
	if !transport.TLSClientConfig.InsecureSkipVerify {
		t.Error("expected InsecureSkipVerify to be preserved as true")
	}
	if len(transport.TLSClientConfig.Certificates) != 1 {
		t.Fatalf("expected 1 certificate, got %d", len(transport.TLSClientConfig.Certificates))
	}
}

// TestWithClientCert_ReverseOrder 验证 WithClientCert + WithInsecureTLS 顺序后 InsecureSkipVerify 为 true。
func TestWithClientCert_ReverseOrder(t *testing.T) {
	t.Parallel()
	certFile, keyFile := generateTestCert(t)

	// 先 WithClientCert 再 WithInsecureTLS
	c := NewFileClient("https://127.0.0.1:18083",
		WithClientCert(certFile, keyFile, true),
		WithInsecureTLS(),
	)

	transport, ok := c.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatal("expected *http.Transport")
	}
	if transport.TLSClientConfig == nil {
		t.Fatal("expected TLSClientConfig to be set")
	}
	if !transport.TLSClientConfig.InsecureSkipVerify {
		t.Error("expected InsecureSkipVerify to be true")
	}
	// 验证反向顺序时证书仍然保留（WithInsecureTLS 使用 Clone() 保留已有配置）
	if len(transport.TLSClientConfig.Certificates) != 1 {
		t.Errorf("expected 1 certificate preserved after WithInsecureTLS, got %d", len(transport.TLSClientConfig.Certificates))
	}
}

// TestRelayTLSConfig_InheritsRootCAs 验证 relayTLSConfig 继承 Transport 的
// RootCAs / InsecureSkipVerify / Certificates（I34），私有 CA 场景中继拨号可用。
func TestRelayTLSConfig_InheritsRootCAs(t *testing.T) {
	t.Parallel()
	certFile, keyFile := generateTestCert(t)

	c := NewFileClient("https://hub.example.com:18083", WithClientCert(certFile, keyFile, true))
	tr, ok := c.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatal("expected *http.Transport")
	}
	// 手动注入私有 CA 信任根与自签容忍，模拟私有 CA 部署
	certPEMBytes, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(certPEMBytes)
	if block == nil {
		t.Fatal("failed to decode cert PEM")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	tr.TLSClientConfig.RootCAs = pool
	tr.TLSClientConfig.InsecureSkipVerify = true

	cfg := c.relayTLSConfig()
	if cfg.RootCAs == nil {
		t.Fatal("expected RootCAs to be inherited from Transport")
	}
	if !cfg.InsecureSkipVerify {
		t.Error("expected InsecureSkipVerify to be inherited")
	}
	if len(cfg.Certificates) != 1 {
		t.Errorf("expected 1 client certificate, got %d", len(cfg.Certificates))
	}
	if cfg.ServerName != "hub.example.com" {
		t.Errorf("expected ServerName hub.example.com, got %q", cfg.ServerName)
	}
}

// TestRelayTLSConfig_NoRootCAs 验证未配置 RootCAs 时保持 nil（走系统根，行为不变）。
func TestRelayTLSConfig_NoRootCAs(t *testing.T) {
	t.Parallel()
	c := NewFileClient("https://hub.example.com")
	cfg := c.relayTLSConfig()
	if cfg.RootCAs != nil {
		t.Errorf("expected nil RootCAs by default, got %v", cfg.RootCAs)
	}
	if cfg.ServerName != "hub.example.com" {
		t.Errorf("expected ServerName hub.example.com, got %q", cfg.ServerName)
	}
}

func TestDoRequest_InjectTraceparent(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	received := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Get("Traceparent")
		w.Write([]byte("ok"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := NewFileClient(srv.URL)
	c.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	resp, err := c.doRequest(context.Background(), "GET", "/echo", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	tp := <-received
	traceID, spanID, ok := telemetry.ParseTraceparent(tp)
	if !ok || len(traceID) != 32 || len(spanID) != 16 {
		t.Fatalf("Traceparent = %q, invalid", tp)
	}
}

func TestWithTracer_CustomTracer(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	var injected []string
	mock := &mockTracer{injectFn: func(ctx context.Context, c telemetry.Carrier) { injected = append(injected, c.Get("traceparent")) }}
	c := NewFileClient("http://127.0.0.1:1", WithTracer(mock))
	_ = c
	if len(injected) != 0 {
		t.Fatalf("should not inject before request")
	}
}

// mockTracer 用于验证 WithTracer Option 的组织与注入时机。
type mockTracer struct {
	startFn  func(context.Context, string) (context.Context, func())
	injectFn func(context.Context, telemetry.Carrier)
}

func (m *mockTracer) StartSpan(ctx context.Context, name string) (context.Context, func()) {
	if m.startFn != nil {
		return m.startFn(ctx, name)
	}
	return ctx, func() {}
}

func (m *mockTracer) Inject(ctx context.Context, c telemetry.Carrier) {
	if m.injectFn != nil {
		m.injectFn(ctx, c)
	}
}

// TestNotFoundError_IsErrNotFound 钉住「目标不存在」的错误链（不是文案）。
//
// 背景（2026-12-03）：`Delete` 的 stat 404 分支曾直接 `fmt.Errorf("文件不存在: …")`，**丢掉错误链**
// ⇒ 上层只能 `strings.Contains(err.Error(), "文件不存在")` 判断删除幂等。现在改为
// `*NotFoundError`（Unwrap → ErrNotFound），判定回到 `errors.Is`。
func TestNotFoundError_IsErrNotFound(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Stat 恒 404 ⇒ Delete 走「文件不存在」分支。
		http.NotFound(w, r)
	}))
	defer srv.Close()

	err := NewFileClient(srv.URL).Delete(context.Background(), "gone.txt", "")
	if err == nil {
		t.Fatal("删除不存在的文件应返回错误")
	}
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("错误链必须含 ErrNotFound（否则上层只能按文案判定）：%v", err)
	}
	if !strings.Contains(err.Error(), "文件不存在") {
		t.Fatalf("用户文案应保留「文件不存在」，got %v", err)
	}
}
