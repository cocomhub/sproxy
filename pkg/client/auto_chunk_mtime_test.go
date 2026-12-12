// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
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

	"github.com/cocomhub/sproxy/pkg/netutil"
)

// TestUpload_AutoChunkKeepsMTime 锁定「413 自动转分块」时 **mtime 透传**。
//
// 回归（2026-12-11）：`handleUploadError` 只透传 metaExtra，没有 mtime ⇒ E2EE 加密上传
// （源 mtime 由 `WithFileMTime` 显式给出）一旦超过 max_upload_bytes 自动转分块，
// 记录的就会退回临时密文文件的 mtime（#2267 的修复被这条路径绕过）。
func TestUpload_AutoChunkKeepsMTime(t *testing.T) {
	t.Parallel()
	const wantMTime = int64(1700000000123456789)
	var mu sync.Mutex
	var initBody []byte
	var chunked bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/upload":
			// 触发自动转分块。
			w.Header().Set(headerAutoChunk, "true")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		case "/upload/init":
			mu.Lock()
			chunked = true
			initBody, _ = io.ReadAll(r.Body)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true, "upload_id": "u1", "chunk_size": 1024,
			})
		default:
			// 分块上传的其它端点（chunk/complete）直接成功。
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "checksum": "abc"})
		}
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))

	local := filepath.Join(t.TempDir(), "a.bin")
	if err := os.WriteFile(local, make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = c.Upload(context.Background(), local, "a.bin", WithFileMTime(wantMTime))
	mu.Lock()
	defer mu.Unlock()
	if !chunked {
		t.Fatal("应触发自动转分块")
	}
	// 分块 init 的 mtime 走 **JSON body**（`file_mod_time`，UnixNano）。
	// 用字符串匹配避开 float64 精度丢失（1.7e18 > 2^53）。
	if !strings.Contains(string(initBody), fmt.Sprintf(`"file_mod_time":%d`, wantMTime)) {
		t.Fatalf("mtime 应透传源值：%s（期望 %d）", initBody, wantMTime)
	}
}
