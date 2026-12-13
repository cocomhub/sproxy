// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uiprefs

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// TestUIPrefs_NormalizeDefaults 锁定归一化后的安全默认值。
//
// 判据：配置损坏/缺字段时必须回落到**安全默认**（软删 + 不跳过确认），
// 绝不能因为字段缺失就变成硬删或跳过确认。
func TestUIPrefs_NormalizeDefaults(t *testing.T) {
	t.Parallel()
	var zero UIPrefs
	got := zero.Normalize()
	if got.Delete.DefaultMode != UIDeleteModeSoft {
		t.Fatalf("零值默认模式 = %q, want %q", got.Delete.DefaultMode, UIDeleteModeSoft)
	}
	if got.Delete.SkipConfirm {
		t.Fatal("零值不得跳过确认（安全默认必须要求确认）")
	}
}

// TestUIPrefs_NormalizeKeepsExplicit 锁定显式值不被默认覆盖。
func TestUIPrefs_NormalizeKeepsExplicit(t *testing.T) {
	t.Parallel()
	skip := true
	p := UIPrefs{Delete: UIDeletePrefs{DefaultMode: UIDeleteModeHard, SkipConfirm: skip}}
	got := p.Normalize()
	if got.Delete.DefaultMode != UIDeleteModeHard {
		t.Fatalf("显式 hard 被改成 %q", got.Delete.DefaultMode)
	}
	if !got.Delete.SkipConfirm {
		t.Fatal("显式 skip_confirm=true 被改回 false")
	}
}

// TestService_NilSafe 锁定零值 Service 的 nil 安全（判据 16）。
func TestService_NilSafe(t *testing.T) {
	t.Parallel()
	var s *Service
	if !s.DeleteDefaultSoft("alice") {
		t.Fatal("nil Service 必须回落安全默认（软删）")
	}
	if got := s.requestOwner(nil); got != "" {
		t.Fatalf("nil Service requestOwner = %q, want 空", got)
	}
	if got := storage.NormalizeOwner("alice"); got != "alice" {
		t.Fatalf("nil Service normalizeOwner = %q, want 恒等", got)
	}
	s.recordAudit(context.Background(), Event{}) // 不得 panic
}

// --- 存储层：Load/Save 往返 + 安全默认 ---

// newStoreFixture 构造带真实租户根的 store（storage.OpenRoot ⇒ 与生产同源）。
func newStoreFixture(t *testing.T, owner string) (*uiPrefsStore, *storage.Tenant) {
	t.Helper()
	// 用 t.TempDir（临时目录规范）：清理失败的唯一原因曾是对 root 漏关目录句柄，
	// 已由下方的 t.Cleanup(Close) 解决。
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("storage.OpenRoot: %v", err)
	}
	// os.Root 持目录句柄且无 finalizer ⇒ 必须显式关闭（R60；漏关会让 Windows
	// 上的目录清理失败，这正是本测试早先 cleanup 报错的根因）。
	t.Cleanup(func() { _ = root.Close() })
	tnt, err := storage.NewTenant(owner, root)
	if err != nil {
		t.Fatalf("storage.NewTenant: %v", err)
	}
	return &uiPrefsStore{tenantFor: func(string) *storage.Tenant { return tnt }}, tnt
}

// TestStore_SaveLoadRoundTrip 锁定写入→读回的完整往返（含归一化）。
func TestStore_SaveLoadRoundTrip(t *testing.T) {
	t.Parallel()
	s, _ := newStoreFixture(t, "alice")
	if err := s.Save("alice", UIPrefs{Delete: UIDeletePrefs{
		DefaultMode: UIDeleteModeHard, SkipConfirm: true,
	}}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got := s.Load("alice")
	if got.Delete.DefaultMode != UIDeleteModeHard || !got.Delete.SkipConfirm {
		t.Fatalf("往返后 = %+v, want hard/true", got.Delete)
	}
}

// TestStore_LoadMissingUsesSafeDefault 锁定「文件不存在 ⇒ 安全默认（软删 + 需确认）」。
func TestStore_LoadMissingUsesSafeDefault(t *testing.T) {
	t.Parallel()
	s, _ := newStoreFixture(t, "bob")
	got := s.Load("bob")
	if got.Delete.DefaultMode != UIDeleteModeSoft || got.Delete.SkipConfirm {
		t.Fatalf("未配置时 = %+v, want soft/false", got.Delete)
	}
}

// TestStore_LoadCorruptUsesSafeDefault 锁定「文件损坏 ⇒ 安全默认」而非报错阻断删除。
func TestStore_LoadCorruptUsesSafeDefault(t *testing.T) {
	t.Parallel()
	s, tnt := newStoreFixture(t, "carol")
	abs, ok := tnt.Root().Abs(uiPrefsRel)
	if !ok {
		t.Fatal("Abs 解析失败")
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(abs, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	got := s.Load("carol")
	if got.Delete.DefaultMode != UIDeleteModeSoft {
		t.Fatalf("损坏配置时应回落软删, got %q", got.Delete.DefaultMode)
	}
}

// TestStore_UnavailableTenant 锁定租户不可用时的行为（Load 安全默认 / Save 报错）。
func TestStore_UnavailableTenant(t *testing.T) {
	t.Parallel()
	s := &uiPrefsStore{tenantFor: func(string) *storage.Tenant { return nil }}
	if got := s.Load("dave"); got.Delete.DefaultMode != UIDeleteModeSoft {
		t.Fatalf("租户不可用时 Load = %q, want soft", got.Delete.DefaultMode)
	}
	if err := s.Save("dave", UIPrefs{}); err == nil {
		t.Fatal("租户不可用时 Save 必须报错（不能假装写入成功）")
	}
	// 未注入 tenantFor 同样报错。
	empty := &uiPrefsStore{}
	if err := empty.Save("x", UIPrefs{}); err == nil {
		t.Fatal("未装配时 Save 必须报错")
	}
}

// --- HTTP 面：GET/PUT 契约 ---

// newServiceFixture 构造带租户解析与审计捕获的 Service。
func newServiceFixture(t *testing.T) (*Service, *bytes.Buffer) {
	t.Helper()
	store, tnt := newStoreFixture(t, "alice")
	buf := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(buf, nil))
	svc := &Service{
		tenantFor: func(string) *storage.Tenant { return tnt },
		emitEvent: func(_ context.Context, evt Event) { logger.Info(evt.Action, "detail", evt.Detail) },
	}
	_ = store
	return svc, buf
}

func doReq(t *testing.T, h http.HandlerFunc, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	// 归属改由 authn.ActorFrom(ctx) 解析（装配层不再注入 ownerOf）⇒ 夹具显式写入 actor
	// （与生产认证中间件同路径）。
	ctx := authn.WithActor(context.Background(), "alice")
	if body == "" {
		r = httptest.NewRequestWithContext(ctx, method, "/api/ui/prefs", nil)
	} else {
		r = httptest.NewRequestWithContext(ctx, method, "/api/ui/prefs", strings.NewReader(body))
	}
	rr := httptest.NewRecorder()
	h(rr, r)
	return rr
}

// TestHTTP_GetReturnsDefaults 锁定 GET 回包含 prefs 与 defaults 两个字段。
func TestHTTP_GetReturnsDefaults(t *testing.T) {
	t.Parallel()
	svc, _ := newServiceFixture(t)
	rr := doReq(t, svc.HandleUIPrefs, http.MethodGet, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("GET = %d body=%s", rr.Code, rr.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析: %v", err)
	}
	if _, ok := got["prefs"]; !ok {
		t.Fatal("缺少 prefs 字段")
	}
	if _, ok := got["defaults"]; !ok {
		t.Fatal("缺少 defaults 字段（前端据此标注「未设置」）")
	}
}

// TestHTTP_PutPartialUpdate 锁定部分更新：只改出现的字段，未出现字段保持原值。
func TestHTTP_PutPartialUpdate(t *testing.T) {
	t.Parallel()
	svc, _ := newServiceFixture(t)
	// 先设 hard + skip。
	if rr := doReq(t, svc.HandleUpdateUIPrefs, http.MethodPut, `{"delete":{"default_mode":"hard","skip_confirm":true}}`); rr.Code != http.StatusOK {
		t.Fatalf("首次 PUT = %d body=%s", rr.Code, rr.Body.String())
	}
	// 只改 default_mode ⇒ skip_confirm 必须保持 true。
	if rr := doReq(t, svc.HandleUpdateUIPrefs, http.MethodPut, `{"delete":{"default_mode":"soft"}}`); rr.Code != http.StatusOK {
		t.Fatalf("二次 PUT = %d body=%s", rr.Code, rr.Body.String())
	}
	got := svc.storeFor().Load("alice")
	if got.Delete.DefaultMode != UIDeleteModeSoft {
		t.Fatalf("default_mode = %q, want soft", got.Delete.DefaultMode)
	}
	if !got.Delete.SkipConfirm {
		t.Fatal("未出现的 skip_confirm 不得被重置（部分更新语义）")
	}
}

// TestHTTP_PutRejectsInvalid 锁定校验（fail-closed：破坏性配置不接受看不懂的值）。
func TestHTTP_PutRejectsInvalid(t *testing.T) {
	t.Parallel()
	svc, _ := newServiceFixture(t)
	cases := []struct {
		name, body string
	}{
		{"非法 mode", `{"delete":{"default_mode":"bogus"}}`},
		{"delete 缺失", `{}`},
		{"空 delete", `{"delete":{}}`},
		{"非法 JSON", `{`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rr := doReq(t, svc.HandleUpdateUIPrefs, http.MethodPut, c.body)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("%s: code = %d, want 400 (body=%s)", c.name, rr.Code, rr.Body.String())
			}
		})
	}
	// 全部被拒后配置必须仍是安全默认（不落盘）。
	if got := svc.storeFor().Load("alice"); got.Delete.DefaultMode != UIDeleteModeSoft {
		t.Fatalf("非法请求不得落盘, got %q", got.Delete.DefaultMode)
	}
}

// TestHTTP_PutWritesAudit 锁定更新动作留痕（R35-b）。
func TestHTTP_PutWritesAudit(t *testing.T) {
	t.Parallel()
	svc, buf := newServiceFixture(t)
	if rr := doReq(t, svc.HandleUpdateUIPrefs, http.MethodPut, `{"delete":{"default_mode":"hard"}}`); rr.Code != http.StatusOK {
		t.Fatalf("PUT = %d", rr.Code)
	}
	if !strings.Contains(buf.String(), "ui_prefs_update") {
		t.Fatalf("审计应含 ui_prefs_update, got %s", buf.String())
	}
	if !strings.Contains(buf.String(), "delete.default_mode=hard") {
		t.Fatalf("审计应含变更明细, got %s", buf.String())
	}
}

// TestHTTP_PutNormalizesModeCase 锁定大小写不敏感 + 归一为小写。
func TestHTTP_PutNormalizesModeCase(t *testing.T) {
	t.Parallel()
	svc, _ := newServiceFixture(t)
	if rr := doReq(t, svc.HandleUpdateUIPrefs, http.MethodPut, `{"delete":{"default_mode":"  HARD  "}}`); rr.Code != http.StatusOK {
		t.Fatalf("PUT = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := svc.storeFor().Load("alice"); got.Delete.DefaultMode != UIDeleteModeHard {
		t.Fatalf("归一后 = %q, want hard", got.Delete.DefaultMode)
	}
}

// TestDeleteDefaultSoft_ReadsConfig 锁定仓库消费者的默认行为来自配置。
func TestDeleteDefaultSoft_ReadsConfig(t *testing.T) {
	t.Parallel()
	svc, _ := newServiceFixture(t)
	if !svc.DeleteDefaultSoft("alice") {
		t.Fatal("未配置时应为软删（安全默认）")
	}
	if rr := doReq(t, svc.HandleUpdateUIPrefs, http.MethodPut, `{"delete":{"default_mode":"hard"}}`); rr.Code != http.StatusOK {
		t.Fatalf("PUT = %d", rr.Code)
	}
	if svc.DeleteDefaultSoft("alice") {
		t.Fatal("配置 hard 后应为非软删")
	}
}
