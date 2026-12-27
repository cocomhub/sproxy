// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package webdavcore

// conditional_test.go 钉住 WebDAV 的**条件请求**（RFC 7232）与强 ETag：
//
// 上游 `golang.org/x/net/webdav` 的 PUT **不处理** `If-Match`/`If-None-Match`（源码 TODO）⇒
// 客户端用 PROPFIND 的 ETag 做乐观并发会**静默失效**（后写者覆盖前写者，双方都成功）。
// 本包在 handler 外包一层条件校验，并让 `getetag` 与条件请求**用同一个值**。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	filesync "github.com/cocomhub/sproxy/pkg/sync"
)

// etagFS 在 memFS 之上给条目补 checksum（模拟可信卷的强 ETag）。
type etagFS struct {
	*memFS
	sums map[string]string
}

func (e *etagFS) Stat(ctx context.Context, rel string) (*filesync.Entry, error) {
	ent, err := e.memFS.Stat(ctx, rel)
	if err != nil || ent == nil {
		return ent, err
	}
	if sum, ok := e.sums[rel]; ok {
		ent.Checksum = sum
	}
	return ent, nil
}

func newETagFS() *etagFS { return &etagFS{memFS: newMemFS(), sums: map[string]string{}} }

// putWith 发起带条件头的 PUT。
func putWith(h http.Handler, path, body string, header, value string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	if header != "" {
		req.Header.Set(header, value)
	}
	h.ServeHTTP(rec, req)
	return rec
}

// TestConditionalPut_IfNoneMatchStar 只在不存在时创建（并发写入的唯一原子保护）。
func TestConditionalPut_IfNoneMatchStar(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	h := NewHandler(fs)

	if rec := putWith(h, "/new.txt", "v1", "If-None-Match", "*"); rec.Code/100 != 2 {
		t.Fatalf("首次创建应 2xx, got %d: %s", rec.Code, rec.Body.String())
	}
	rec := putWith(h, "/new.txt", "v2-should-not-land", "If-None-Match", "*")
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("已存在时 If-None-Match:* 应 412, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := string(fs.files["new.txt"]); got != "v1" {
		t.Fatalf("412 不得覆盖内容, got %q", got)
	}
}

// TestConditionalPut_IfMatch 用 PROPFIND 的 getetag 做乐观并发（同一 ETag 源）。
func TestConditionalPut_IfMatch(t *testing.T) {
	t.Parallel()
	fs := newETagFS()
	fs.files["doc.txt"] = []byte("v1")
	fs.sums["doc.txt"] = "sha256-abc"
	h := NewHandler(fs)

	// ① PROPFIND 的 getetag 必须是强 ETag（来自 checksum）。
	rec := httptest.NewRecorder()
	propReq := httptest.NewRequest("PROPFIND", "/doc.txt", nil)
	propReq.Header.Set("Depth", "0")
	h.ServeHTTP(rec, propReq)
	if !strings.Contains(rec.Body.String(), `"sha256-abc"`) {
		t.Fatalf("PROPFIND getetag 应来自 checksum: %q", rec.Body.String())
	}

	// ② If-Match 用该 ETag ⇒ 成功；内容更新后 checksum 变化 ⇒ 旧 ETag 412。
	if got := putWith(h, "/doc.txt", "v2", "If-Match", `"sha256-abc"`); got.Code/100 != 2 {
		t.Fatalf("If-Match 匹配应 2xx, got %d: %s", got.Code, got.Body.String())
	}
	fs.sums["doc.txt"] = "sha256-def"
	stale := putWith(h, "/doc.txt", "v3-should-not-land", "If-Match", `"sha256-abc"`)
	if stale.Code != http.StatusPreconditionFailed {
		t.Fatalf("旧 ETag 应 412, got %d: %s", stale.Code, stale.Body.String())
	}
	if got := string(fs.files["doc.txt"]); got != "v2" {
		t.Fatalf("412 不得覆盖内容, got %q", got)
	}
}

// TestConditionalPut_NoChecksumFallback 无 checksum ⇒ 回退 mtime+size 启发式（与上游一致）。
func TestConditionalPut_NoChecksumFallback(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	fs.files["plain.txt"] = []byte("abc")
	h := NewHandler(fs)

	want := legacyETag(0, 3) // memFS 的 MTime 恒 0
	if rec := putWith(h, "/plain.txt", "new", "If-Match", want); rec.Code/100 != 2 {
		t.Fatalf("回退 ETag 匹配应 2xx, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := putWith(h, "/plain.txt", "x", "If-Match", `"nope"`); rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("不匹配应 412, got %d", rec.Code)
	}
}

// TestConditionalDelete 条件删除：ETag 不匹配 ⇒ 412 且文件仍在。
func TestConditionalDelete(t *testing.T) {
	t.Parallel()
	fs := newETagFS()
	fs.files["gone.txt"] = []byte("x")
	fs.sums["gone.txt"] = "sum1"
	h := NewHandler(fs)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/gone.txt", nil)
	req.Header.Set("If-Match", `"other"`)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("If-Match 不匹配的 DELETE 应 412, got %d", rec.Code)
	}
	if _, ok := fs.files["gone.txt"]; !ok {
		t.Fatal("412 后文件必须仍在")
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/gone.txt", nil)
	req.Header.Set("If-Match", `"sum1"`)
	h.ServeHTTP(rec, req)
	if rec.Code/100 != 2 {
		t.Fatalf("If-Match 匹配应 2xx, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := fs.files["gone.txt"]; ok {
		t.Fatal("匹配后应删除")
	}
}

// TestConditionalPut_IfUnmodifiedSince 资源比给定时间新 ⇒ 412（RFC 7232）。
func TestConditionalPut_IfUnmodifiedSince(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	fs.files["t.txt"] = []byte("v1")
	h := NewHandler(fs)

	// memFS 的 MTime 恒 0（1970-01-01）；给一个更早的时间 ⇒ 应 412。
	early := time.Unix(0, 0).Add(-time.Hour).UTC().Format(http.TimeFormat)
	if rec := putWith(h, "/t.txt", "v2", "If-Unmodified-Since", early); rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("If-Unmodified-Since 过期应 412, got %d", rec.Code)
	}
	late := time.Now().UTC().Add(time.Hour).Format(http.TimeFormat)
	if rec := putWith(h, "/t.txt", "v2", "If-Unmodified-Since", late); rec.Code/100 != 2 {
		t.Fatalf("If-Unmodified-Since 未过期应 2xx, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestConditionalGET_HandledByServeContent GET 的条件请求由 `http.ServeContent` 负责（RFC 7232）：
// `If-Match` 不匹配 ⇒ **412**（与写方法同语义），匹配 ⇒ 200 正常下发。本包装不插手读方法。
func TestConditionalGET_HandledByServeContent(t *testing.T) {
	t.Parallel()
	fs := newETagFS()
	fs.files["g.txt"] = []byte("body")
	fs.sums["g.txt"] = "sum-get"
	h := NewHandler(fs)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/g.txt", nil)
	req.Header.Set("If-Match", `"nope"`)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("GET If-Match 不匹配应 412, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/g.txt", nil)
	req.Header.Set("If-Match", `"sum-get"`)
	h.ServeHTTP(rec, req)
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusOK || string(body) != "body" {
		t.Fatalf("GET If-Match 匹配应 200 + 全量, got %d %q", rec.Code, body)
	}
}

// TestConditionalPut_IfMatchIgnoresIfUnmodifiedSince 锁定 RFC 7232 优先级：
// 请求同时携带 If-Match 与 If-Unmodified-Since 时忽略时间条件（If-Match 优先），
// 匹配的 If-Match 不得因过期时间头被误拒 412；单独 IUS 仍须生效。
func TestConditionalPut_IfMatchIgnoresIfUnmodifiedSince(t *testing.T) {
	t.Parallel()
	fs := newETagFS()
	fs.files["prec.txt"] = []byte("v1")
	fs.sums["prec.txt"] = "sum-prec"
	h := NewHandler(fs)

	early := time.Unix(0, 0).Add(-time.Hour).UTC().Format(http.TimeFormat)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/prec.txt", strings.NewReader("v2"))
	req.Header.Set("If-Match", `"sum-prec"`)
	req.Header.Set("If-Unmodified-Since", early)
	h.ServeHTTP(rec, req)
	if rec.Code/100 != 2 {
		t.Fatalf("If-Match 匹配时应忽略 IUS 并成功, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := string(fs.files["prec.txt"]); got != "v2" {
		t.Fatalf("内容应更新为 v2, got %q", got)
	}
	if rec2 := putWith(h, "/prec.txt", "v3", "If-Unmodified-Since", early); rec2.Code != http.StatusPreconditionFailed {
		t.Fatalf("单独 IUS 过期仍应 412, got %d", rec2.Code)
	}
}
