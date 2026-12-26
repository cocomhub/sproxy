// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package webdavcore

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/sync"
)

func newLocalDAVHandler(t *testing.T) http.Handler {
	t.Helper()
	fs := sync.NewLocalFS(t.TempDir(), nil)
	h := NewHandler(fs)
	if h == nil {
		t.Fatal("NewHandler nil")
	}
	return h
}

func doDAV(h http.Handler, method, target string, headers map[string]string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestWebDAV_MkcolMissingParent409 RFC 4918：MKCOL 父集合不存在 ⇒ 409（不得递归创建父目录）。
func TestWebDAV_MkcolMissingParent409(t *testing.T) {
	t.Parallel()
	h := newLocalDAVHandler(t)
	rec := doDAV(h, "MKCOL", "/missing/child", nil, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("MKCOL 父不存在 = %d want 409 body=%q", rec.Code, rec.Body.String())
	}
	if got := doDAV(h, "PROPFIND", "/missing", map[string]string{"Depth": "0"}, ""); got.Code != http.StatusNotFound {
		t.Fatalf("父目录不应被隐式创建: %d", got.Code)
	}
}

// TestWebDAV_DeleteCollectionRecursive DELETE 集合按 Depth:infinity 递归删除（不再 405）。
func TestWebDAV_DeleteCollectionRecursive(t *testing.T) {
	t.Parallel()
	h := newLocalDAVHandler(t)
	if rec := doDAV(h, "MKCOL", "/d", nil, ""); rec.Code != http.StatusCreated {
		t.Fatalf("MKCOL = %d", rec.Code)
	}
	if rec := doDAV(h, "MKCOL", "/d/sub", nil, ""); rec.Code != http.StatusCreated {
		t.Fatalf("MKCOL sub = %d", rec.Code)
	}
	if rec := doDAV(h, "PUT", "/d/sub/a.txt", nil, "aaa"); rec.Code != http.StatusCreated {
		t.Fatalf("PUT = %d", rec.Code)
	}
	if rec := doDAV(h, "DELETE", "/d", nil, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE 非空目录 = %d want 204 body=%q", rec.Code, rec.Body.String())
	}
	if rec := doDAV(h, "PROPFIND", "/d", map[string]string{"Depth": "0"}, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("目录应已删除: %d", rec.Code)
	}
}

// TestWebDAV_MovePreconditionsAndDefaultOverwrite MOVE 缺失源 404 / 缺父 409 / 缺省 Overwrite=T 覆盖。
func TestWebDAV_MovePreconditionsAndDefaultOverwrite(t *testing.T) {
	t.Parallel()
	h := newLocalDAVHandler(t)
	for _, p := range []string{"/src.txt", "/dst.txt"} {
		if rec := doDAV(h, "PUT", p, nil, strings.TrimPrefix(p, "/")+"-body"); rec.Code != http.StatusCreated {
			t.Fatalf("PUT %s = %d", p, rec.Code)
		}
	}
	if rec := doDAV(h, "MOVE", "/missing.txt", map[string]string{"Destination": "/x.txt"}, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("MOVE 缺失源 = %d want 404", rec.Code)
	}
	if rec := doDAV(h, "MOVE", "/src.txt", map[string]string{"Destination": "/no-parent/x.txt"}, ""); rec.Code != http.StatusConflict {
		t.Fatalf("MOVE 缺父 = %d want 409", rec.Code)
	}
	// 缺省 Overwrite 应为 T：覆盖已存在目标并返回 204，源消失。
	rec := doDAV(h, "MOVE", "/src.txt", map[string]string{"Destination": "/dst.txt"}, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("MOVE 缺省覆盖 = %d want 204 body=%q", rec.Code, rec.Body.String())
	}
	if got := doDAV(h, "GET", "/dst.txt", nil, ""); got.Code != http.StatusOK || got.Body.String() != "src.txt-body" {
		t.Fatalf("目标内容应被覆盖: %d %q", got.Code, got.Body.String())
	}
	if got := doDAV(h, "GET", "/src.txt", nil, ""); got.Code != http.StatusNotFound {
		t.Fatalf("源应已移动: %d", got.Code)
	}
}
