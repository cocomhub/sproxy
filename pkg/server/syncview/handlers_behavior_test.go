// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncview

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
)

// newConflictIndex 构造真实冲突索引（临时目录）。
func newConflictIndex(t *testing.T) *syncmgr.ConflictIndex {
	t.Helper()
	idx, err := syncmgr.NewConflictIndex(t.TempDir())
	if err != nil {
		t.Fatalf("NewConflictIndex: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	return idx
}

// req 构造带 actor 的请求。
func req(method, target string, actor string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	return r.WithContext(authn.WithActor(r.Context(), actor))
}

// TestService_NilSafe_AllHandlers 锁定 nil Service 的 9 个 handler 全部回 400「未配置」，
// 不 panic、不 500（判据 16）。
func TestService_NilSafe_AllHandlers(t *testing.T) {
	t.Parallel()
	var nils *Service
	fns := []http.HandlerFunc{
		nils.HandleCreateTask, nils.HandleListTasks, nils.HandleGetTask,
		nils.HandleCancelTask, nils.HandleRetryTask, nils.HandleDeleteTask,
		nils.HandleListConflicts, nils.HandleGetConflict, nils.HandleResolveConflict,
	}
	for _, fn := range fns {
		rec := httptest.NewRecorder()
		fn(rec, req(http.MethodGet, "/api/sync/tasks", "alice"))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("nil Service handler=%d want 400（body=%s）", rec.Code, rec.Body.String())
		}
	}
}

// TestZeroService_IsUnconfigured 锁定零值 Service 与 nil 同语义（未配置 ⇒ 400）。
func TestZeroService_IsUnconfigured(t *testing.T) {
	t.Parallel()
	z := &Service{}
	rec := httptest.NewRecorder()
	z.HandleListTasks(rec, req(http.MethodGet, "/api/sync/tasks", "alice"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("零值 Service=%d want 400", rec.Code)
	}
}

// TestHandleListConflicts_EmptyIsArray 锁定空集合契约：`conflicts` 必须是 `[]` 而非 `null`。
func TestHandleListConflicts_EmptyIsArray(t *testing.T) {
	t.Parallel()
	idx := newConflictIndex(t)
	s := &Service{}
	s.SetDeps(nil, idx, nil, nil, nil, nil, nil, nil)

	rec := httptest.NewRecorder()
	s.HandleListConflicts(rec, req(http.MethodGet, "/api/sync/conflicts", "alice"))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200（body=%s）", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"conflicts":null`) {
		t.Fatalf("空集合必须是 []，得到 %s", rec.Body.String())
	}
}

// TestHandleGetConflict_NotFound 锁定未命中 ⇒ 404（不 500）。
func TestHandleGetConflict_NotFound(t *testing.T) {
	t.Parallel()
	idx := newConflictIndex(t)
	s := &Service{}
	s.SetDeps(nil, idx, nil, nil, nil, nil, nil, nil)

	r := req(http.MethodGet, "/api/sync/conflicts/nope", "alice")
	r.SetPathValue("id", "nope")
	rec := httptest.NewRecorder()
	s.HandleGetConflict(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code=%d want 404（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleResolveConflict_UnknownConflictIs404 锁定未知冲突 id ⇒ 404（存在性判定先于参数校验）。
func TestHandleResolveConflict_UnknownConflictIs404(t *testing.T) {
	t.Parallel()
	idx := newConflictIndex(t)
	s := &Service{}
	s.SetDeps(nil, idx, nil, nil, nil, nil, nil, nil)

	r := httptest.NewRequest(http.MethodPost, "/api/sync/conflicts/x/resolve",
		strings.NewReader(`{"choice":"neither"}`))
	r = r.WithContext(authn.WithActor(r.Context(), "alice"))
	r.SetPathValue("id", "x")
	rec := httptest.NewRecorder()
	s.HandleResolveConflict(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code=%d want 404（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestWriteConflictFile_WritesUnderUserRoot 锁定冲突文件写到租户 user 根下。
func TestWriteConflictFile_WritesUnderUserRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })

	s := &Service{}
	s.SetDeps(nil, nil,
		func(owner string) *storage.Tenant { return nil },
		func(owner string) (string, string, bool) { return dir, dir, true },
		nil,
		func(context.Context, string, *storage.Root, string) error { return nil },
		nil,
		func(context.Context, Record) {})
	if err := s.WriteConflictFile("dir/conflict.txt", []byte("merged")); err != nil {
		t.Fatalf("WriteConflictFile: %v", err)
	}
	got, rerr := os.ReadFile(filepath.Join(dir, "dir", "conflict.txt"))
	if rerr != nil {
		t.Fatalf("读回: %v", rerr)
	}
	if string(got) != "merged" {
		t.Fatalf("内容=%q", got)
	}
}

// TestWriteConflictFile_RejectsTraversal 锁定路径穿越被拒（不进文件系统）。
func TestWriteConflictFile_RejectsTraversal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := &Service{}
	s.SetDeps(nil, nil, nil,
		func(owner string) (string, string, bool) { return dir, dir, true },
		nil,
		func(context.Context, string, *storage.Root, string) error { return nil },
		nil,
		func(context.Context, Record) {})
	if err := s.WriteConflictFile("../escape.txt", []byte("x")); err == nil {
		t.Fatal("路径穿越必须被拒绝")
	}
}

// TestWriteConflictFile_NoTenantErrors 锁定租户不可用 ⇒ 报错（不静默丢弃）。
func TestWriteConflictFile_NoTenantErrors(t *testing.T) {
	t.Parallel()
	s := &Service{}
	s.SetDeps(nil, nil, nil,
		func(owner string) (string, string, bool) { return "", "", false },
		nil, nil, nil, nil)
	if err := s.WriteConflictFile("a.txt", []byte("x")); err == nil {
		t.Fatal("租户不可用必须报错")
	}
}

// TestRelinkConflictMeta_NilSafe 锁定 nil 依赖时不 panic（判据 16）。
func TestRelinkConflictMeta_NilSafe(t *testing.T) {
	t.Parallel()
	s := &Service{}
	s.SetDeps(nil, nil, nil, nil, nil, nil, nil, nil)
	s.RelinkConflictMeta("alice", "user/a.txt") // 不 panic 即通过

	var nils *Service
	nils.RelinkConflictMeta("alice", "user/a.txt")
}

// TestService_SetDepsTakesEffect 行为面验证注入生效（不只是字段被赋值）。
func TestService_SetDepsTakesEffect_Behavior(t *testing.T) {
	t.Parallel()
	var got Record
	s := &Service{}
	s.SetDeps(nil, nil, nil, nil, nil, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		func(_ context.Context, evt Record) { got = evt })
	s.audit(context.Background(), Record{Action: "probe"})
	if got.Action != "probe" {
		t.Fatal("SetDeps 注入的审计接收器未生效")
	}
}
