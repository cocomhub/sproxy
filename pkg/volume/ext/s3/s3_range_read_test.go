// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// s3_range_read_test.go —— OpenRangeRead 的**契约级**测试（mock S3，不发真网）。
//
// 为什么必须逐条锁契约（pkg/sync/range.go）：跨层扫雷的历史教训是「三处实现三态分歧」——
// 越界有的报错有的静默截断、短读有的报错有的安静少给。缓存窗口读依赖「区间字节数精确」，
// 所以这里把每条约定都断言死。

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/sync"
)

// mockS3Object 是 mock 端点的固定对象内容。
const mockS3Object = "0123456789abcdefghij" // 20 字节

// newRangeTestFS 构造指向 mock S3 的 S3FS：支持 HEAD(StatObject) 与带 Range 的 GET。
//
// 返回 (fs, 计数器指针)，计数器用于断言「越界/空区间不发 GET」（避免无谓网络调用）。
func newRangeTestFS(t *testing.T) (*S3FS, *int) {
	t.Helper()
	gets := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// minio 探测 region：GET /<bucket>?location
		if r.URL.Query().Get("location") != "" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(xmlLocationUSEast1))
			return
		}
		obj := strings.TrimPrefix(r.URL.Path, "/test-bucket/")
		if obj != "obj.bin" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<?xml version="1.0"?><Error><Code>NoSuchKey</Code><Message>not found</Message></Error>`))
			return
		}
		w.Header().Set("ETag", `"d41d8cd98f00b204e9800998ecf8427e"`)
		w.Header().Set("Last-Modified", "Mon, 01 Dec 2026 00:00:00 GMT")
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", fmt.Sprint(len(mockS3Object)))
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			return
		}
		gets++
		body := mockS3Object
		if rg := r.Header.Get("Range"); rg != "" {
			// 形如 "bytes=5-9"
			var start, end int
			if _, err := fmt.Sscanf(rg, "bytes=%d-%d", &start, &end); err == nil {
				if start < 0 || end >= len(body) || start > end {
					w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
					return
				}
				body = body[start : end+1]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(mockS3Object)))
				w.WriteHeader(http.StatusPartialContent)
			}
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	fs, err := NewS3FS(ClientConfig{
		Endpoint:  srv.URL,
		AccessKey: "test-key",
		SecretKey: "test-secret",
		Bucket:    "test-bucket",
		Region:    "us-east-1", // 非空 ⇒ 跳过 getBucketLocation（否则探测请求与 mock 冲突）
		UseSSL:    false,
	})
	if err != nil {
		t.Fatalf("NewS3FS: %v", err)
	}
	return fs, &gets
}

// TestS3FS_OpenRangeRead_ExactBytes 锁定正常区间：返回**恰好** size 字节且内容正确。
func TestS3FS_OpenRangeRead_ExactBytes(t *testing.T) {
	t.Parallel()
	fs, gets := newRangeTestFS(t)
	rc, err := fs.OpenRangeRead(t.Context(), "obj.bin", 5, 5)
	if err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, rerr := io.ReadAll(rc)
	if rerr != nil {
		t.Fatalf("读区间: %v", rerr)
	}
	if string(got) != mockS3Object[5:10] {
		t.Fatalf("区间内容 = %q, want %q", got, mockS3Object[5:10])
	}
	if *gets != 1 {
		t.Fatalf("应恰好 1 次 GET，实际 %d", *gets)
	}
}

// TestS3FS_OpenRangeRead_EmptyRangeNoRequest 锁定 size==0：返回空流且**不发 GET**。
func TestS3FS_OpenRangeRead_EmptyRangeNoRequest(t *testing.T) {
	t.Parallel()
	fs, gets := newRangeTestFS(t)
	rc, err := fs.OpenRangeRead(t.Context(), "obj.bin", 7, 0)
	if err != nil {
		t.Fatalf("空区间应成功: %v", err)
	}
	defer func() { _ = rc.Close() }()
	if b, _ := io.ReadAll(rc); len(b) != 0 {
		t.Fatalf("空区间不应有字节: %q", b)
	}
	if *gets != 0 {
		t.Fatalf("空区间不得发出 GET，实际 %d", *gets)
	}
}

// TestS3FS_OpenRangeRead_RejectsIllegalAndOutOfRange 锁定参数与越界的 fail-closed。
func TestS3FS_OpenRangeRead_RejectsIllegalAndOutOfRange(t *testing.T) {
	t.Parallel()
	fs, gets := newRangeTestFS(t)
	if _, err := fs.OpenRangeRead(t.Context(), "obj.bin", -1, 4); err == nil {
		t.Fatal("负 offset 必须报错")
	}
	if _, err := fs.OpenRangeRead(t.Context(), "obj.bin", 0, -4); err == nil {
		t.Fatal("负 size 必须报错")
	}
	// 越界（offset+size > 对象大小）⇒ 错误（绝不静默截断）。
	if _, err := fs.OpenRangeRead(t.Context(), "obj.bin", 15, 10); err == nil {
		t.Fatal("越界区间必须报错")
	}
	if *gets != 0 {
		t.Fatalf("非法/越界请求不得发出 GET，实际 %d", *gets)
	}
}

// TestS3FS_OpenRangeRead_NotExistWrapped 锁定不存在：包装 os.ErrNotExist（账本据此区分）。
func TestS3FS_OpenRangeRead_NotExistWrapped(t *testing.T) {
	t.Parallel()
	fs, _ := newRangeTestFS(t)
	_, err := fs.OpenRangeRead(t.Context(), "missing.bin", 0, 4)
	if err == nil {
		t.Fatal("不存在对象必须报错")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("错误必须可判定为 NotExist（项目约定）：%v", err)
	}
}

// TestS3FS_OpenRangeRead_ImplementsCapability 锁定能力断言（缓存窗口读依赖它选快路径）。
func TestS3FS_OpenRangeRead_ImplementsCapability(t *testing.T) {
	t.Parallel()
	fs, _ := newRangeTestFS(t)
	if sync.AssertRangeReader(fs) == nil {
		t.Fatal("S3FS 必须实现 sync.RangeReader（否则缓存窗口读退化为整文件读）")
	}
}

// TestS3FS_OpenRangeRead_CapsWhenUpstreamIgnoresRange 锁定「上游忽略 Range 返回整对象」时
// **必须裁到恰好 size 字节**（真实世界：部分网关/CDN 不守 Range）。
//
// 这条用例是 ExactRangeReader 的**区分性**断言：去掉包装后 ReadAll 会拿到整对象 20 字节，
// 而不是请求的 5 字节。
func TestS3FS_OpenRangeRead_CapsWhenUpstreamIgnoresRange(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("location") != "" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(xmlLocationUSEast1))
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Last-Modified", "Mon, 01 Dec 2026 00:00:00 GMT")
			w.Header().Set("Content-Length", fmt.Sprint(len(mockS3Object)))
			w.WriteHeader(http.StatusOK)
			return
		}
		// 故意忽略 Range，按 200 返回**整个对象**。
		w.Header().Set("Last-Modified", "Mon, 01 Dec 2026 00:00:00 GMT")
		w.Header().Set("Content-Length", fmt.Sprint(len(mockS3Object)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(mockS3Object))
	}))
	t.Cleanup(srv.Close)
	fs, err := NewS3FS(ClientConfig{
		Endpoint: srv.URL, AccessKey: "k", SecretKey: "s", Bucket: "test-bucket",
		Region: "us-east-1", UseSSL: false,
	})
	if err != nil {
		t.Fatalf("NewS3FS: %v", err)
	}
	rc, err := fs.OpenRangeRead(t.Context(), "obj.bin", 5, 5)
	if err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, rerr := io.ReadAll(rc)
	if rerr != nil {
		t.Fatalf("读取: %v", rerr)
	}
	if len(got) != 5 {
		t.Fatalf("必须恰好 5 字节（上游给了整对象 %d 字节却未裁剪 ⇒ 区间语义破坏）", len(got))
	}
	if string(got) != mockS3Object[:5] {
		t.Fatalf("裁剪后内容 = %q（应取前 5 字节，因为上游忽略了 Range）", got)
	}
}
