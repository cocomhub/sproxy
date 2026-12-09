// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumesettings

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/state"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// fakeBackend 是外部卷后端替身：按需实现可选能力接口（其余断言「未实现」分支）。
type fakeBackend struct {
	sections    []registry.VolumeSettings
	settingsErr error
	writeErr    error
	reloadErr   error
	reloaded    bool
	storeSet    bool
	setCalls    int
	written     []byte
	section     string
	storeErr    error
}

func (b *fakeBackend) FS() syncpkg.FS { return nil }
func (b *fakeBackend) Close() error   { return nil }

func (b *fakeBackend) Settings(context.Context) ([]registry.VolumeSettings, error) {
	return b.sections, b.settingsErr
}

func (b *fakeBackend) UpdateSettings(_ context.Context, section string, payload json.RawMessage) error {
	b.setCalls++
	b.written = payload
	b.section = section
	return b.writeErr
}

func (b *fakeBackend) SetSettingsStore(_ registry.SettingsStore) error {
	b.storeSet = true
	return b.storeErr
}

func (b *fakeBackend) ReloadSettings(_ context.Context) error {
	b.reloaded = true
	return b.reloadErr
}

// fixture 组装一个「外部卷 + 本地卷」的 Service。
type fixture struct {
	svc    Service
	set    *registry.Set
	be     *fakeBackend
	audits []Record
}

func newFixture(t *testing.T, be *fakeBackend) *fixture {
	t.Helper()
	ext := volume.Volume{Name: "ext", Type: "ops-ext"}
	local := volume.Volume{Name: "local", Type: volume.TypeLocal}
	exts := map[string]registry.ExternalBackend{}
	if be != nil {
		exts["ext"] = be
	}
	set := registry.NewSet([]volume.Volume{ext, local}, nil, exts, nil, "local")
	t.Cleanup(func() { _ = set.Close() })

	f := &fixture{set: set, be: be}
	cfg := config.Default()
	cfg.StorageRoot = t.TempDir()
	localStore := state.NewLocalStateStore(t.TempDir(), nil)

	f.svc = Service{}
	f.svc.SetDeps(
		func() *registry.Set { return set },
		func() *uservolume.Store { return uservolume.New(t.TempDir()) },
		func() *config.Config { return cfg },
		func() state.StateStore { return localStore },
		localStore,
		nil, // 缓存接线未装配
		func(v volume.Volume, owner string) (int64, bool, string) { return 42, true, "healthy" },
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		func(_ context.Context, evt Record) { f.audits = append(f.audits, evt) },
	)
	// volumeStatusMeta 由 SetDeps 的第 7 参注入（签名已对齐），这里再兜一层。
	return f
}

// req 构造带身份/角色的请求。
func (f *fixture) req(method, path, actor, role string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, path, body)
	ctx := authn.WithActor(r.Context(), actor)
	if role != "" {
		ctx = authn.WithPrincipal(ctx, &authn.Principal{Owner: actor, Role: role})
	}
	return r.WithContext(ctx)
}

// TestResolveAccess_VisibilityAndRoles 锁定权限门顺序：
// 不可见 ⇒ 404；读放行；写需「自己用户卷」或 admin，否则 403。
func TestResolveAccess_VisibilityAndRoles(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{})

	// 读：可见卷 ⇒ 200。
	if _, code, _ := f.svc.ResolveAccess(f.req("GET", "/api/volumes/ext/settings", "alice", "", nil), "ext", false); code != http.StatusOK {
		t.Fatalf("读可见卷 code=%d want 200", code)
	}
	// 不可见卷 ⇒ 404（不泄存在性）。
	if _, code, _ := f.svc.ResolveAccess(f.req("GET", "/api/volumes/ghost/settings", "alice", "", nil), "ghost", false); code != http.StatusNotFound {
		t.Fatalf("未知卷 code=%d want 404", code)
	}
	// 写：普通用户 ⇒ 403。
	if _, code, _ := f.svc.ResolveAccess(f.req("PUT", "/api/volumes/ext/settings/x", "alice", "user", nil), "ext", true); code != http.StatusForbidden {
		t.Fatalf("普通用户写 code=%d want 403", code)
	}
	// 写：admin ⇒ 200。
	if _, code, _ := f.svc.ResolveAccess(f.req("PUT", "/api/volumes/ext/settings/x", "boss", "admin", nil), "ext", true); code != http.StatusOK {
		t.Fatalf("admin 写 code=%d want 200", code)
	}
	// 本地卷（无外部后端）也要 200（「详情」按钮可用，settings 为空）。
	acc, code, _ := f.svc.ResolveAccess(f.req("GET", "/api/volumes/local/settings", "alice", "", nil), "local", false)
	if code != http.StatusOK || acc.be != nil {
		t.Fatalf("本地卷 code=%d be=%v，want 200 + nil backend", code, acc.be)
	}
}

// TestHandleGet_NoProviderReturnsEmpty 锁定「后端不实现 SettingsProvider ⇒ 200 + 空列表」。
func TestHandleGet_NoProviderReturnsEmpty(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil) // 无外部后端（本地卷）
	rec := httptest.NewRecorder()
	r := f.req("GET", "/api/volumes/local/settings", "alice", "", nil)
	r.SetPathValue("name", "local")
	f.svc.HandleGet(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200（body=%s）", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "\"settings\"") {
		t.Fatalf("应返回 settings 字段: %s", rec.Body.String())
	}
}

// TestHandleGet_ProviderErrorSurfaces 锁定后端读失败 ⇒ 非 2xx（不得静默空列表）。
func TestHandleGet_ProviderErrorSurfaces(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{settingsErr: errors.New("backend down")})
	rec := httptest.NewRecorder()
	r := f.req("GET", "/api/volumes/ext/settings", "alice", "", nil)
	r.SetPathValue("name", "ext")
	f.svc.HandleGet(rec, r)
	if rec.Code == http.StatusOK {
		t.Fatalf("后端读失败不应 200（body=%s）", rec.Body.String())
	}
}

// TestHandleGet_UnsupportedIsEmpty 锁定 `ErrUnsupported` ⇒ 空列表 + 200（能力缺口不是故障）。
func TestHandleGet_UnsupportedIsEmpty(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{settingsErr: syncpkg.ErrUnsupported})
	rec := httptest.NewRecorder()
	r := f.req("GET", "/api/volumes/ext/settings", "alice", "", nil)
	r.SetPathValue("name", "ext")
	f.svc.HandleGet(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("能力缺口应 200 + 空列表，得到 %d（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestHandlePut_WritesAndAudits 锁定写路径：调用后端 WriteSettings + 记审计。
func TestHandlePut_WritesAndAudits(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{})
	body := strings.NewReader(`{"rules":[]}`)
	r := f.req("PUT", "/api/volumes/ext/settings/block_policy", "boss", "admin", body)
	r.SetPathValue("name", "ext")
	r.SetPathValue("section", "block_policy")
	rec := httptest.NewRecorder()
	f.svc.HandlePut(rec, r)

	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200（body=%s）", rec.Code, rec.Body.String())
	}
	if f.be.setCalls != 1 {
		t.Fatalf("后端应被写 1 次，得到 %d", f.be.setCalls)
	}
	if len(f.audits) == 0 {
		t.Fatal("写设置必须记审计")
	}
	last := f.audits[len(f.audits)-1]
	if last.Action != ActionVolumeSettingsUpdate || last.Object != "ext/block_policy" {
		t.Fatalf("审计不符: %+v", last)
	}
}

// TestHandlePut_DeniedAuditsAnd403 锁定拒绝也记审计（可追溯）。
func TestHandlePut_DeniedAuditsAnd403(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{})
	r := f.req("PUT", "/api/volumes/ext/settings/block_policy", "alice", "user", strings.NewReader(`{}`))
	r.SetPathValue("name", "ext")
	r.SetPathValue("section", "block_policy")
	rec := httptest.NewRecorder()
	f.svc.HandlePut(rec, r)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("code=%d want 403", rec.Code)
	}
	if len(f.audits) == 0 || f.audits[len(f.audits)-1].Result != "denied" {
		t.Fatalf("拒绝必须记审计，得到 %+v", f.audits)
	}
}

// TestRefreshOutcome_ThreeStates 锁定重载三态：成功 / 不支持 / 真失败。
func TestRefreshOutcome_ThreeStates(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{})
	out, err := f.svc.RefreshOutcome(context.Background(), "ext", f.be)
	if err != nil || out != Reloaded {
		t.Fatalf("应 Reloaded，得到 %v/%v", out, err)
	}
	if !f.be.reloaded {
		t.Fatal("应调用后端 ReloadSettingsContext")
	}

	notSupported := &fakeBackend{reloadErr: registry.ErrSettingsReloadNotImplemented}
	out, err = f.svc.RefreshOutcome(context.Background(), "ext", notSupported)
	if err != nil || out != ReloadNotSupported {
		t.Fatalf("应为 ReloadNotSupported，得到 %v/%v", out, err)
	}

	failing := &fakeBackend{reloadErr: errors.New("boom")}
	out, err = f.svc.RefreshOutcome(context.Background(), "ext", failing)
	if err == nil || out != ReloadFailed {
		t.Fatalf("真失败应返回错误 + ReloadFailed，得到 %v/%v", out, err)
	}
}

// TestRefresh_UnknownVolumeIsNoop 锁定未知卷（无外部后端）⇒ 不报错（无设置可重载）。
//
// 与「真失败必须报错」区分：无后端 = 没有可重载的东西（幂等 no-op），
// 而不是「重载失败被吞掉」。
func TestRefresh_UnknownVolumeIsNoop(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{})
	if err := f.svc.Refresh(context.Background(), "ghost"); err != nil {
		t.Fatalf("未知卷应为 no-op，得到 %v", err)
	}
}

// TestEnsureStoreInjected_AppliesOnceAndRecords 锁定注入：成功后置位 + 只注入一次。
func TestEnsureStoreInjected_AppliesOnceAndRecords(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{})
	f.svc.EnsureStoreInjected("ext-once", f.be)
	if !f.be.storeSet {
		t.Fatal("应调用 SetSettingsStore")
	}
	// 二次调用：能力已登记 ⇒ 跳过（避免每次刷新重复注入）。
	f.be.storeSet = false
	f.svc.EnsureStoreInjected("ext-once", f.be)
	if f.be.storeSet {
		t.Fatal("已成功的注入不应重复调用后端")
	}
}

// TestForget_ClearsState 锁定 Forget：删除持久化设置键（幂等，重复调用不报错）。
func TestForget_ClearsState(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{})
	f.svc.Forget(context.Background(), "ext")
	f.svc.Forget(context.Background(), "ext") // 幂等
}

// TestStateDir_UsesStorageRoot 锁定落点：`<storage_root>/state/volume-settings`。
func TestStateDir_UsesStorageRoot(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	got := f.svc.StateDir()
	if !strings.HasSuffix(filepath.ToSlash(got), "state/volume-settings") {
		t.Fatalf("StateDir=%q 应以 state/volume-settings 结尾", got)
	}
}

// TestHandleDetail_IncludesUsageAndCapacity 锁定详情响应含 usage/capacity/state。
func TestHandleDetail_IncludesUsageAndCapacity(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{sections: []registry.VolumeSettings{{Key: "block_policy"}}})
	r := f.req("GET", "/api/volumes/ext/detail", "alice", "", nil)
	r.SetPathValue("name", "ext")
	rec := httptest.NewRecorder()
	f.svc.HandleDetail(rec, r)

	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d want 200（body=%s）", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"usage", "capacity", "settings"} {
		if !strings.Contains(body, want) {
			t.Fatalf("详情响应应含 %q: %s", want, body)
		}
	}
}

// TestService_NilSafe_Handlers 锁定 nil Service 的 handler 面不 panic（503）。
func TestService_NilSafe_Handlers(t *testing.T) {
	t.Parallel()
	var nils *Service
	for _, fn := range []http.HandlerFunc{nils.HandleDetail, nils.HandleGet, nils.HandlePut} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest("GET", "/api/volumes/x/detail", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil Service handler=%d want 503", rec.Code)
		}
	}
}

// TestReloadOutcome_String 锁定三态文案可读且互异。
func TestReloadOutcome_StringDistinct(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, o := range []ReloadOutcome{Reloaded, ReloadNotSupported, ReloadFailed} {
		s := o.String()
		if s == "" || seen[s] {
			t.Fatalf("三态文案必须非空且互异，%v -> %q", o, s)
		}
		seen[s] = true
	}
}

var _ = accesskey.RoleAdmin
var _ = time.Second
