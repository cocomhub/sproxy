// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package versioning

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// fixture 组装 versioning.Service（只注入读面所需依赖）。
type fixture struct {
	svc     *Service
	root    *storage.Root
	tenant  *storage.Tenant
	withVer bool
}

func newFixture(t *testing.T, versioningEnabled bool) *fixture {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	tnt, terr := storage.NewTenant("alice", root)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}

	cfg := config.Default()
	cfg.StorageRoot = dir
	cfg.Versioning.Enabled = versioningEnabled

	fsvc, ferr := files.New(tenantResolverFn(func(owner string) (*storage.Tenant, bool) { return tnt, true }))
	if ferr != nil {
		t.Fatalf("files.New: %v", ferr)
	}

	s := &Service{}
	s.SetDeps(fsvc, func(string) *storage.Tenant { return tnt },
		nil, nil, nil, nil,
		func() *config.Config { return cfg },
		root,
		nil,
		func(context.Context, string, *storage.Root, string) error { return nil },
		nil, nil, nil, nil, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		func(context.Context, Record) {})
	return &fixture{svc: s, root: root, tenant: tnt, withVer: versioningEnabled}
}

// req 构造带 actor 的请求。
func req(target, actor string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	return r.WithContext(authn.WithActor(r.Context(), actor))
}

// TestHandleList_DisabledIsNotImplemented 锁定 versioning 未启用 ⇒ **501**（配置语义）。
func TestHandleList_DisabledIsNotImplemented(t *testing.T) {
	t.Parallel()
	f := newFixture(t, false)
	rec := httptest.NewRecorder()
	f.svc.HandleList(rec, req("/api/versions?filename=a.txt", "alice"))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("code=%d want 501（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleList_RequiresFilename 锁定缺 filename ⇒ 400。
func TestHandleList_RequiresFilename(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true)
	rec := httptest.NewRecorder()
	f.svc.HandleList(rec, req("/api/versions", "alice"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d want 400", rec.Code)
	}
}

// TestHandleList_RejectsInvalidFilename 锁定非法路径 ⇒ 400（路径穿越等在 ValidateFilePath 拦下）。
func TestHandleList_RejectsInvalidFilename(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true)
	rec := httptest.NewRecorder()
	f.svc.HandleList(rec, req("/api/versions?filename="+"/abs/etc/passwd", "alice"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d want 400（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleList_NoTenantIs404 锁定租户不可用 ⇒ 404（不 500）。
func TestHandleList_NoTenantIs404(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	fsvc, ferr := files.New(tenantResolverFn(func(owner string) (*storage.Tenant, bool) { return nil, false }))
	if ferr != nil {
		t.Fatalf("files.New: %v", ferr)
	}
	cfg := config.Default()
	cfg.StorageRoot = dir
	cfg.Versioning.Enabled = true

	s := &Service{}
	s.SetDeps(fsvc, func(string) *storage.Tenant { return nil },
		nil, nil, nil, nil, func() *config.Config { return cfg }, root,
		nil, nil, nil, nil, nil, nil, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)), nil)

	rec := httptest.NewRecorder()
	s.HandleList(rec, req("/api/versions?filename=a.txt", "alice"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code=%d want 404（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestGCOnce_DisabledByRetention 锁定保留期为 0 ⇒ 不扫描（零回归）。
func TestGCOnce_DisabledByRetention(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true) // Versioning.Enabled=true 但 Retention=0（默认）
	f.svc.GCOnce()           // 不应 panic / 不应访问 fileService
}

// TestGCOnce_DisabledByConfig 锁定 versioning 未启用 ⇒ 不扫描。
func TestGCOnce_DisabledByConfig(t *testing.T) {
	t.Parallel()
	f := newFixture(t, false)
	f.svc.GCOnce()
}

// TestFilesMetaWriteAfterRestore_NilSafe 锁定 nil 依赖时不 panic。
func TestFilesMetaWriteAfterRestore_NilSafe(t *testing.T) {
	t.Parallel()
	var nils *Service
	if err := nils.FilesMetaWriteAfterRestore(nil, "alice", "user/a.txt"); err != nil {
		t.Fatalf("nil Service 应返回 nil，得到 %v", err)
	}
}

// TestAcquireVersionFileLock_Conflict 锁定文件被占用 ⇒ 409（不误报成功）。
func TestAcquireVersionFileLock_Conflict(t *testing.T) {
	t.Parallel()
	s := &Service{}
	// 只注入「锁被占用」这一条依赖：其余保持 nil（方法只用到 lockFile + recordAudit + logger）。
	s.SetDeps(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		func(owner, rel string) (func(), bool) { return nil, false },
		nil, nil, nil, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		func(context.Context, Record) {})

	rec := httptest.NewRecorder()
	if _, ok := s.AcquireVersionFileLock(rec, req("/api/versions?filename=a.txt", "alice"), "alice", "user/a.txt", "a.txt", "version_delete"); ok {
		t.Fatal("锁被占用时必须返回 ok=false")
	}
	if rec.Code != http.StatusConflict {
		t.Fatalf("code=%d want 409（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestService_NilSafe_Handlers 锁定 nil Service 的 3 个 handler 全回 503。
func TestService_NilSafe_Handlers(t *testing.T) {
	t.Parallel()
	var nils *Service
	for _, fn := range []http.HandlerFunc{nils.HandleList, nils.HandleRestore, nils.HandleDelete} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/api/versions?filename=a.txt", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil Service handler=%d want 503", rec.Code)
		}
	}
}

// TestService_NilDepsNotPanic 锁定零值 Service 的访问器与 GC 不 panic（判据 39）。
func TestService_NilDepsNotPanic(t *testing.T) {
	t.Parallel()
	z := &Service{}
	if z.files() != nil {
		t.Fatal("零值 Service 的 files 应为 nil")
	}
	if z.log() == nil {
		t.Fatal("零值 Service 的 log 应回默认 logger")
	}
	if z.cfgOrDefault() == nil {
		t.Fatal("零值 Service 的 cfg 应回默认配置")
	}
	z.GCOnce() // 不 panic
}

var _ = os.Stat

// tenantResolverFn 适配 files.TenantResolver（测试用：按需返回固定租户）。
type tenantResolverFn func(owner string) (*storage.Tenant, bool)

func (f tenantResolverFn) TenantFor(owner string) *storage.Tenant {
	tnt, _ := f(owner)
	return tnt
}
