// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretsview

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// newRoot 打开真实本地 Root（R60：必须登记关闭）。
func newRoot(t *testing.T) (*storage.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, dir
}

// TestRootSecretsFS_RoundTrip 锁定 secrets 视图的读写删闭环（键 = 裸 secret 名）。
func TestRootSecretsFS_RoundTrip(t *testing.T) {
	t.Parallel()
	root, dir := newRoot(t)
	fs := NewRootSecretsFS(root, "meta/secrets", nil)
	ctx := context.Background()

	if err := fs.WriteFile(ctx, logicalKey{}, "token", strings.NewReader("s3cr3t"), 6, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// 落点必须是 `<root>/meta/secrets/token`（不经用户可见路径）。
	if _, err := os.Stat(dir + "/meta/secrets/token"); err != nil {
		t.Fatalf("落点不符: %v", err)
	}

	rc, err := fs.OpenRead(ctx, "token")
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "s3cr3t" {
		t.Fatalf("内容=%q", body)
	}

	e, err := fs.Stat(ctx, "token")
	if err != nil || e == nil || e.Size != 6 {
		t.Fatalf("Stat=%+v err=%v", e, err)
	}
	entries, err := fs.ListDir(ctx, "")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "token" {
		t.Fatalf("ListDir=%+v", entries)
	}
	if err := fs.Delete(ctx, "token"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// sync.FS 契约：不存在 ⇒ (nil, nil)（本实现显式如此，见 Stat 注释）。
	if e, err := fs.Stat(ctx, "token"); e != nil || err != nil {
		t.Fatalf("删除后 Stat 应 (nil,nil)，得到 %+v/%v", e, err)
	}
}

// TestRootSecretsFS_EmptyDirRelUsesRoot 锁定 dirRel 为空 ⇒ 键直接用卷根相对路径。
func TestRootSecretsFS_EmptyDirRelUsesRoot(t *testing.T) {
	t.Parallel()
	root, dir := newRoot(t)
	fs := NewRootSecretsFS(root, "", nil)
	if err := fs.WriteFile(context.Background(), logicalKey{}, "k.pem", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := os.Stat(dir + "/k.pem"); err != nil {
		t.Fatalf("空 dirRel 应落在卷根: %v", err)
	}
}

// TestRootSecretsFS_RejectsTraversal 锁定键空间净化（secret 名不得穿越目录）。
func TestRootSecretsFS_RejectsTraversal(t *testing.T) {
	t.Parallel()
	root, _ := newRoot(t)
	fs := NewRootSecretsFS(root, "meta/secrets", nil)
	ctx := context.Background()
	if err := fs.WriteFile(ctx, logicalKey{}, "../escape.pem", strings.NewReader("x"), 1, 0); err == nil {
		t.Fatal("路径穿越必须被拒绝")
	}
	if _, err := fs.OpenRead(ctx, "../../etc/passwd"); err == nil {
		t.Fatal("读穿越必须被拒绝")
	}
}

// TestService_NilSafe 锁定 nil Service 的直调入口不 panic（判据 16）。
func TestService_NilSafe_Behavior(t *testing.T) {
	t.Parallel()
	var nils *Service
	nils.SetTenantResolver(nil)
	nils.SetLogger(nil)
	nils.SetEventSink(nil)

	if nils.tenantFor("alice") != nil {
		t.Fatal("nil Service 的 tenantFor 应为 nil")
	}
	if nils.requestOwner(httptest.NewRequest("GET", "/", nil)) != "" {
		t.Fatal("nil Service 的 requestOwner 应为空串")
	}
	if nils.loggerOrDefault() == nil {
		t.Fatal("nil Service 应回默认 logger（不 panic）")
	}
	if _, err := nils.SecretsManagerFor("alice"); err == nil {
		t.Fatal("nil Service 的 SecretsManagerFor 必须报错")
	}

	// handler 面：nil ⇒ 503（不是 panic、不是 500）。
	for _, fn := range []http.HandlerFunc{nils.HandleCreateSecret, nils.HandleListSecrets, nils.HandleExportSecret, nils.HandleDeleteSecret} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/api/secrets", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil Service handler=%d want 503", rec.Code)
		}
	}
}

// TestSecretsManagerFromTenant_NilTenant 锁定 nil 租户 ⇒ 明确错误（不 panic）。
func TestSecretsManagerFromTenant_NilTenant_Behavior(t *testing.T) {
	t.Parallel()
	if _, err := secretsManagerFromTenant(nil, slog.Default()); err == nil {
		t.Fatal("nil 租户必须报错")
	}
}

// TestSecretsManagerFor_TenantUnavailable 锁定租户不可用 ⇒ 错误（handler 侧 503）。
func TestSecretsManagerFor_TenantUnavailable(t *testing.T) {
	t.Parallel()
	s := &Service{}
	s.SetTenantResolver(func(string) *storage.Tenant { return nil })
	if _, err := s.SecretsManagerFor("alice"); !errors.Is(err, ErrSecretsTenantUnavailable) {
		t.Fatalf("应 ErrSecretsTenantUnavailable，得到 %v", err)
	}
}

// TestSecretsManagerFor_RealTenant 锁定经真实租户构造 manager 可用（读写一个 secret 目录）。
func TestSecretsManagerFor_RealTenant(t *testing.T) {
	t.Parallel()
	root, _ := newRoot(t)
	tnt, terr := storage.NewTenant("alice", root)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}
	s := &Service{}
	s.SetTenantResolver(func(string) *storage.Tenant { return tnt })
	s.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

	mgr, err := s.SecretsManagerFor("alice")
	if err != nil {
		t.Fatalf("SecretsManagerFor: %v", err)
	}
	if mgr == nil {
		t.Fatal("manager 不应为 nil")
	}
}

// TestHandleListSecrets_NoTenant 锁定租户不可用 ⇒ 503（不 500）。
func TestHandleListSecrets_NoTenant(t *testing.T) {
	t.Parallel()
	s := &Service{}
	s.SetTenantResolver(func(string) *storage.Tenant { return nil })
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/secrets", nil)
	r = r.WithContext(authn.WithActor(r.Context(), "alice"))
	s.HandleListSecrets(rec, r)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d want 503（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleCreateSecret_RejectsEmptyName 锁定空名 ⇒ 400（不建 secret）。
func TestHandleCreateSecret_RejectsEmptyName(t *testing.T) {
	t.Parallel()
	root, _ := newRoot(t)
	tnt, terr := storage.NewTenant("alice", root)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}
	s := &Service{}
	s.SetTenantResolver(func(string) *storage.Tenant { return tnt })
	s.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/secrets", strings.NewReader(`{"name":""}`))
	r = r.WithContext(authn.WithActor(r.Context(), "alice"))
	s.HandleCreateSecret(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d want 400（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleDeleteSecret_NoTenant 锁定删除时租户不可用 ⇒ 503。
func TestHandleDeleteSecret_NoTenant(t *testing.T) {
	t.Parallel()
	s := &Service{}
	s.SetTenantResolver(func(string) *storage.Tenant { return nil })
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodDelete, "/api/secrets?name=x", nil)
	r = r.WithContext(authn.WithActor(r.Context(), "alice"))
	s.HandleDeleteSecret(rec, r)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d want 503（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestReadOwnerDefaultSecret_SetWithoutVolume 锁定 volume set 未装配 ⇒ 明确错误。
func TestReadOwnerDefaultSecret_SetWithoutVolume(t *testing.T) {
	t.Parallel()
	if _, err := ReadOwnerDefaultSecret(context.Background(), nil, "alice", "token", slog.Default()); err == nil {
		t.Fatal("nil volume set 必须报错（不静默空值）")
	}
}

// TestRecordAudit_NilSafe 锁定审计上报 nil 安全。
func TestRecordAudit_NilSafe(t *testing.T) {
	t.Parallel()
	var nils *Service
	nils.recordAudit(context.Background(), Event{Action: "x"})

	s := &Service{}
	s.SetEventSink(func(context.Context, Event) { t.Fatal("nil 接收者不应触发 sink") })
	nils.recordAudit(context.Background(), Event{Action: "x"})
}

// --- 测试替身 ---

// logicalKey 是 syncpkg.LogicalKey 的别名（secrets 键空间不使用逻辑键）。
type logicalKey = syncpkg.LogicalKey

// TestHandleDeleteSecret_ReferencedByVolumeRejected 锁定后端兜底：被卷引用的默认 secret
// 删除返回 409 且密钥仍在（防绕过前端直接 API/CLI 删除导致卷静默不可解锁）。
func TestHandleDeleteSecret_ReferencedByVolumeRejected(t *testing.T) {
	t.Parallel()
	root, _ := newRoot(t)
	tnt, terr := storage.NewTenant("alice", root)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}
	s := &Service{}
	s.SetTenantResolver(func(string) *storage.Tenant { return tnt })
	s.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	mgr, err := s.SecretsManagerFor("alice")
	if err != nil {
		t.Fatalf("SecretsManagerFor: %v", err)
	}
	if _, err := mgr.Create(context.Background(), "refkey"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	s.SetSecretReferenceChecker(func(owner, name string) []string {
		if owner == "alice" && name == "refkey" {
			return []string{"enc1"}
		}
		return nil
	})
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodDelete, "/api/secrets/refkey", nil)
	r.SetPathValue("name", "refkey")
	r = r.WithContext(authn.WithActor(r.Context(), "alice"))
	s.HandleDeleteSecret(rec, r)
	if rec.Code != http.StatusConflict {
		t.Fatalf("code=%d want 409（body=%s）", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "enc1") {
		t.Fatalf("409 body 应列出引用卷名: %s", rec.Body.String())
	}
	if exists, eerr := mgr.Exists(context.Background(), "refkey"); eerr != nil || !exists {
		t.Fatalf("被引用密钥不应被删除：exists=%v err=%v", exists, eerr)
	}
}
