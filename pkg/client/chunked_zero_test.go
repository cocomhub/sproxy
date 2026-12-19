// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const testEmptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// TestChunkedUpload_ZeroByteFallsBackToPlain 锁定 0 字节文件在分块上传入口的常规语义：
// 没有可分块内容 ⇒ 走普通上传（不报「不支持 0 字节文件」），并保留 checksum/outcome。
func TestChunkedUpload_ZeroByteFallsBackToPlain(t *testing.T) {
	t.Parallel()
	var uploadHits, initHits atomic.Int32
	var gotLen int
	var gotChecksum string
	mux := http.NewServeMux()
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		uploadHits.Add(1)
		gotChecksum = r.Header.Get("X-File-Checksum")
		if err := r.ParseMultipartForm(1 << 20); err == nil {
			if f, _, ferr := r.FormFile("file"); ferr == nil {
				b, _ := io.ReadAll(f)
				gotLen = len(b)
				_ = f.Close()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"message":"ok","file_checksum":"` + testEmptySHA256 + `","outcome":"created"}`))
	})
	mux.HandleFunc("/upload/init", func(w http.ResponseWriter, r *http.Request) {
		initHits.Add(1)
		http.Error(w, "不应进入分块初始化", http.StatusInternalServerError)
	})
	hs := httptest.NewServer(mux)
	t.Cleanup(hs.Close)
	c := NewFileClient(hs.URL)

	local := filepath.Join(t.TempDir(), "empty.bin")
	if err := os.WriteFile(local, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := c.ChunkedUpload(context.Background(), local, "dir/empty.bin")
	if err != nil {
		t.Fatalf("0 字节分块上传应回落普通上传成功: %v", err)
	}
	if res == nil || !res.Success || !strings.EqualFold(res.FileChecksum, testEmptySHA256) || res.Outcome != UploadOutcomeCreated {
		t.Fatalf("回落结果不符: %+v", res)
	}
	if uploadHits.Load() != 1 || initHits.Load() != 0 {
		t.Fatalf("应只调用普通 /upload: upload=%d init=%d", uploadHits.Load(), initHits.Load())
	}
	if gotLen != 0 || !strings.EqualFold(gotChecksum, testEmptySHA256) {
		t.Fatalf("普通上传载荷不符: len=%d checksum=%s", gotLen, gotChecksum)
	}
}

// TestChunkedDownload_ZeroByte 锁定 0 字节文件的 HEAD/分块下载语义：
// X-File-Size=0 是合法大小（不得误报「无法获取文件信息」），直接产出空文件且不发分块请求。
func TestChunkedDownload_ZeroByte(t *testing.T) {
	t.Parallel()
	var chunkHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/files/stat", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("X-File-Size", "0")
		w.Header().Set("X-File-Checksum", testEmptySHA256)
		w.Header().Set("X-File-MTime", "0")
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/download/chunk", func(w http.ResponseWriter, r *http.Request) {
		chunkHits.Add(1)
		http.Error(w, "不应请求分块", http.StatusInternalServerError)
	})
	hs := httptest.NewServer(mux)
	t.Cleanup(hs.Close)
	c := NewFileClient(hs.URL)

	out := filepath.Join(t.TempDir(), "empty.bin")
	if err := c.ChunkedDownload(context.Background(), "dir/empty.bin", out, WithChunkedResume(true)); err != nil {
		t.Fatalf("0 字节分块下载应成功: %v", err)
	}
	fi, err := os.Stat(out)
	if err != nil || fi.IsDir() || fi.Size() != 0 {
		t.Fatalf("输出应为空文件: fi=%v err=%v", fi, err)
	}
	if chunkHits.Load() != 0 {
		t.Fatalf("0 字节不应发分块请求: hits=%d", chunkHits.Load())
	}
	if _, err := os.Stat(out + ".part"); !os.IsNotExist(err) {
		t.Fatalf("成功后不应残留 .part: %v", err)
	}
}

// TestGetFileStat_ZeroVsErrors 锁定 HEAD 元信息判定：200 + X-File-Size=0 合法；
// 非 200 或缺 size 头仍报错（不得把缺失/404 当 0 字节成功）。
func TestGetFileStat_ZeroVsErrors(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/files/stat", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("filename") == "missing.bin" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("filename") == "noheader.bin" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("X-File-Size", "0")
		sum := sha256.Sum256(nil)
		w.Header().Set("X-File-Checksum", hex.EncodeToString(sum[:]))
		w.WriteHeader(http.StatusOK)
	})
	hs := httptest.NewServer(mux)
	t.Cleanup(hs.Close)
	c := NewFileClient(hs.URL)
	ctx := context.Background()
	if size, sum, _, err := getFileStat(ctx, c, "empty.bin", ""); err != nil || size != 0 || sum != testEmptySHA256 {
		t.Fatalf("空文件 stat 应成功 size=0: size=%d sum=%s err=%v", size, sum, err)
	}
	if _, _, _, err := getFileStat(ctx, c, "missing.bin", ""); err == nil {
		t.Fatal("404 应报错")
	}
	if _, _, _, err := getFileStat(ctx, c, "noheader.bin", ""); err == nil {
		t.Fatal("缺 X-File-Size 应报错")
	}
}
