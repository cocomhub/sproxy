// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

// stream_atomic_test.go 锁定「单流下载必须原子提交」（2026-12-03，与分块下载同口径）。
//
// 缺陷：`writeBodyToOutput` 用 `os.Create(outputPath)`（O_TRUNC）直接写最终路径：
//   - 覆盖下载（目标已存在）时**先毁掉旧文件**；
//   - 中途断流/失败 ⇒ 旧文件没了、新文件不完整，且**半成品躺在最终路径上**；
//   - 与分块下载（`.part` + rename）语义不一致 ⇒ 行为随文件大小漂移。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestSingleStreamDownload_OverwriteFailureKeepsOldFile 覆盖下载失败时旧文件必须完好。
func TestSingleStreamDownload_OverwriteFailureKeepsOldFile(t *testing.T) {
	t.Parallel()
	old := []byte("OLD-CONTENT-MUST-SURVIVE")
	newBody := testContent(512 << 10) // 512 KiB
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files/stat":
			w.Header().Set("X-File-Size", itoa(len(newBody)))
			w.Header().Set("X-File-MTime", "0")
			w.WriteHeader(http.StatusOK)
		case "/download":
			// 声明全量长度，但只写一半就断开（模拟断网）
			w.Header().Set("Content-Length", itoa(len(newBody)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(newBody[:len(newBody)/2])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			// 主动断开：返回（handler 结束会关闭连接）⇒ 客户端读到短体
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(hs.Close)

	out := filepath.Join(t.TempDir(), "x.bin")
	if err := os.WriteFile(out, old, 0o644); err != nil {
		t.Fatal(err)
	}
	c := NewFileClient(hs.URL)
	c.logger = testLogger()
	if err := c.Download(context.Background(), "x.bin", out); err == nil {
		t.Fatal("短体下载必须报错")
	}
	got, rerr := os.ReadFile(out)
	if rerr != nil {
		t.Fatalf("旧文件必须仍可读：%v", rerr)
	}
	if string(got) != string(old) {
		t.Fatalf("覆盖下载失败后**旧文件必须完好**（实际 %d 字节，含新内容=%v）", len(got),
			len(got) != len(old))
	}
	// 半成品不得冒充成品：要么不存在，要么明确是 .part
	if _, serr := os.Stat(out + downloadPartialSuffix); serr == nil {
		// .part 存在是可接受的（明确半成品）
		return
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

var _ = io.Discard
