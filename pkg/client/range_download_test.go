// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestDownloadRange_QueryAndBytes 锁定区间下载的请求参数与字节数：
// 必须带 filename/offset/length（及 volume），且返回长度不符时报短读错误（不得静默截断）。
func TestDownloadRange_QueryAndBytes(t *testing.T) {
	t.Parallel()
	const payload = "0123456789abcdef"
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		if r.URL.Path != "/download/chunk" {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(payload[4:12]))
	}))
	defer srv.Close()

	svc := NewFileClient(srv.URL, WithSendNoAuth(true), WithVolume("vol-a"))
	var out bytes.Buffer
	if err := svc.DownloadRange(context.Background(), "dir/x.bin", 4, 8, &out); err != nil {
		t.Fatalf("DownloadRange: %v", err)
	}
	if out.String() != payload[4:12] {
		t.Fatalf("bytes = %q", out.String())
	}
	for _, want := range []string{"filename=dir%2Fx.bin", "offset=4", "length=8", "volume=vol-a"} {
		if !strings.Contains(gotQuery, want) {
			t.Fatalf("query %q 缺少 %q", gotQuery, want)
		}
	}
}

// TestDownloadRange_ShortReadAndHTTPError 锁定失败语义：短读/非 200 都必须报错。
func TestDownloadRange_ShortReadAndHTTPError(t *testing.T) {
	t.Parallel()
	short := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("abc"))
	}))
	defer short.Close()
	if err := NewFileClient(short.URL, WithSendNoAuth(true)).DownloadRange(context.Background(), "x", 0, 8, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "短读") {
		t.Fatalf("短读应报错, got %v", err)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "missing blob", http.StatusInternalServerError)
	}))
	defer bad.Close()
	if err := NewFileClient(bad.URL, WithSendNoAuth(true)).DownloadRange(context.Background(), "x", 0, 8, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "missing blob") {
		t.Fatalf("HTTP 500 应带响应体报错, got %v", err)
	}
}

// TestDownloadRange_InvalidArgs 锁定本地参数校验（负区间/空文件名/空 writer）。
func TestDownloadRange_InvalidArgs(t *testing.T) {
	t.Parallel()
	svc := NewFileClient("http://127.0.0.1:1", WithSendNoAuth(true))
	var buf bytes.Buffer
	if err := svc.DownloadRange(context.Background(), "", 0, 1, &buf); err == nil {
		t.Fatal("空 filename 应报错")
	}
	if err := svc.DownloadRange(context.Background(), "x", -1, 1, &buf); err == nil {
		t.Fatal("负 offset 应报错")
	}
	if err := svc.DownloadRange(context.Background(), "x", 0, 0, &buf); err == nil {
		t.Fatal("非正 length 应报错")
	}
	if err := svc.DownloadRange(context.Background(), "x", 0, 1, nil); err == nil {
		t.Fatal("nil writer 应报错")
	}
}
