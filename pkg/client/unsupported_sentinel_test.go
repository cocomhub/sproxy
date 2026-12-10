// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

// TestDoJSON_501MapsToErrUnsupported 锁定：HTTP 501 ⇒ `ErrUnsupported` 哨兵，
// 供调用方区分「后端不支持」（跳过）与「真失败」（报错）。
func TestDoJSON_501MapsToErrUnsupported(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = w.Write([]byte(`{"success":false,"message":"该卷不支持标签"}`))
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))
	err := c.SetTags(context.Background(), "a.txt", []string{"t"})
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("501 应映射 ErrUnsupported：%v", err)
	}
	// 对照：500 不得映射（真失败要能被区分）。
	srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv500.Close)
	c2 := NewFileClient(srv500.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))
	if err := c2.SetTags(context.Background(), "a.txt", []string{"t"}); errors.Is(err, ErrUnsupported) {
		t.Fatalf("500 不应映射 ErrUnsupported：%v", err)
	}
}
