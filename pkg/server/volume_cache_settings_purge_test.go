// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volume_cache_settings_purge_test.go 钉住 `extra.cache.purge_on_disable` 的接线：
//
//   - 基线声明 purge_on_disable=true 且 **本次 PUT 显式关闭** ⇒ 清 clean/unverified，
//     **保留 awaiting_upload**（唯一本地副本不可丢）；
//   - 未声明 ⇒ 关闭不删任何条目；
//   - 启动绑定（applyRuntimeFor）绝不触发清理（否则每次重启都会清空缓存）；
//   - 清理失败不使 PUT 失败，审计标注 `purge=error:<类别>`；
//   - 审计摘要带 `purge=` 片段。

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// purgeExtra 构造卷 extra.cache（可选 purge_on_disable）。
func purgeExtra(purge bool) map[string]any {
	ce := map[string]any{"enabled": true, "pool": cacheWiringTestPool}
	if purge {
		ce["purge_on_disable"] = true
	}
	return map[string]any{"cache": ce}
}

// newPurgeFixture 构造带真实池 + ext 卷装饰器的最小装配。
func newPurgeFixture(t *testing.T, purge bool) (*cacheWiring, *cache.CachedFS) {
	t.Helper()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes, VolumeConfig{
			Name: "ext", Type: "webdav", DirectLink: true, Extra: purgeExtra(purge),
		})
	})
	decorated := w.decorate("ext", &extFS{files: map[string]string{}})
	cfs, ok := decorated.(*cache.CachedFS)
	if !ok {
		t.Fatalf("ext 应被缓存装饰，got %T", decorated)
	}
	return w, cfs
}

// seedCacheEntry 在池中落一条指定状态的完整条目（真实写盘 + 状态库记录）。
func seedCacheEntry(t *testing.T, pool *cache.Pool, volume, path string, state cache.State) cache.EntryRef {
	t.Helper()
	ref := cache.EntryRef{Owner: "alice", Volume: volume, Path: path}
	data := []byte("payload-" + path)
	handle, err := pool.BeginWrite(ref, int64(len(data)))
	if err != nil {
		t.Fatalf("BeginWrite(%s): %v", path, err)
	}
	if _, werr := handle.Write(data); werr != nil {
		t.Fatalf("Write(%s): %v", path, werr)
	}
	if cerr := handle.Commit(int64(len(data)), state); cerr != nil {
		t.Fatalf("Commit(%s, %s): %v", path, state, cerr)
	}
	if _, ok := pool.Entry(ref); !ok {
		t.Fatalf("前置：条目 %s 应已登记", path)
	}
	return ref
}

// captureAudit 把 h.auditLogger 换成缓冲区 logger（RecordAudit 每次读该字段）。
func captureAudit(t *testing.T, h *Handlers) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	h.auditLogger = slog.New(slog.NewJSONHandler(buf, nil))
	return buf
}

// TestPurgeOnDisable_CleansCleanAndUnverifiedKeepsAwaitingUpload 关闭时清 clean/unverified、
// 保留 awaiting_upload，且审计带 `purge=clean:<n>`。
func TestPurgeOnDisable_CleansCleanAndUnverifiedKeepsAwaitingUpload(t *testing.T) {
	t.Parallel()
	w, cfs := newPurgeFixture(t, true)
	h := newCacheOpsHandlers(t, w)
	w.bindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	buf := captureAudit(t, h)
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("池未打开")
	}
	clean := seedCacheEntry(t, pool, "ext", "alice/user/clean.bin", cache.StateClean)
	unverified := seedCacheEntry(t, pool, "ext", "alice/user/unv.bin", cache.StateUnverified)
	localOnly := seedCacheEntry(t, pool, "ext", "alice/user/pending.bin", cache.StateAwaitingUpload)
	if got := len(pool.Entries()); got != 3 {
		t.Fatalf("前置条目数 = %d, want 3", got)
	}

	rr := doSettingsReq(t, settingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodPut, "/api/volumes/ext/settings/cache", []byte(`{"enabled":false}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT 关闭 = %d body=%s", rr.Code, rr.Body.String())
	}
	if cfs.Enabled() {
		t.Fatal("关闭应立即作用到装饰器")
	}
	if _, ok := pool.Lookup(clean); ok {
		t.Error("clean 条目应在关闭时被清")
	}
	if _, ok := pool.Lookup(unverified); ok {
		t.Error("unverified 条目应与 clean 一起被清")
	}
	if _, ok := pool.Lookup(localOnly); !ok {
		t.Error("awaiting_upload 是唯一本地副本，关闭时不得清除")
	}
	if got := len(pool.Entries()); got != 1 {
		t.Fatalf("关闭后条目数 = %d, want 1（只剩 awaiting_upload）", got)
	}
	if audit := buf.String(); !strings.Contains(audit, `"detail":"enabled=false purge=clean:2"`) {
		t.Fatalf("审计应含清理摘要，got %s", audit)
	}
}

// TestPurgeOnDisable_NotConfiguredKeepsEntries 未声明 purge_on_disable ⇒ 关闭保留全部条目。
func TestPurgeOnDisable_NotConfiguredKeepsEntries(t *testing.T) {
	t.Parallel()
	w, _ := newPurgeFixture(t, false)
	h := newCacheOpsHandlers(t, w)
	w.bindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	buf := captureAudit(t, h)
	pool := w.PoolByName(cacheWiringTestPool)
	seedCacheEntry(t, pool, "ext", "alice/user/a.bin", cache.StateClean)

	rr := doSettingsReq(t, settingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodPut, "/api/volumes/ext/settings/cache", []byte(`{"enabled":false}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT 关闭 = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := len(pool.Entries()); got != 1 {
		t.Fatalf("未配置 purge_on_disable 时不得删条目，got %d", got)
	}
	if audit := buf.String(); strings.Contains(audit, "purge=") {
		t.Fatalf("未配置时审计不应出现 purge 片段，got %s", audit)
	}
}

// TestPurgeOnDisable_StartupBindingDoesNotPurge 启动绑定/运行期应用（applyRuntimeFor）
// 关闭开关时**不做**清理（否则每次重启都会把缓存清空）。
func TestPurgeOnDisable_StartupBindingDoesNotPurge(t *testing.T) {
	t.Parallel()
	w, cfs := newPurgeFixture(t, true)
	pool := w.PoolByName(cacheWiringTestPool)
	seedCacheEntry(t, pool, "ext", "alice/user/a.bin", cache.StateClean)

	// 持久化「已关闭」覆盖：绑定时 applyRuntimeSettings → applyRuntimeFor 会 SetEnabled(false)。
	store := registry.NewStateSettingsStore(localStateStoreForTest(t))
	ctx := context.Background()
	if _, err := store.Save(ctx, cacheSettingsStoreKey("ext"), []byte(`{"enabled":false}`), 0); err != nil {
		t.Fatalf("Save 覆盖: %v", err)
	}
	w.bindSettingsStore(store)
	if cfs.Enabled() {
		t.Fatal("绑定后应应用持久化的关闭覆盖")
	}
	if got := len(pool.Entries()); got != 1 {
		t.Fatalf("启动绑定不得触发清理，条目数 = %d, want 1", got)
	}
}

// TestPurgeOnDisable_FailureKeepsPutSuccessful 清理失败（池已关闭 ⇒ ErrPoolClosed）不使
// PUT 失败，审计标注固定类别。
func TestPurgeOnDisable_FailureKeepsPutSuccessful(t *testing.T) {
	t.Parallel()
	w, _ := newPurgeFixture(t, true)
	h := newCacheOpsHandlers(t, w)
	w.bindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	buf := captureAudit(t, h)
	pool := w.PoolByName(cacheWiringTestPool)
	seedCacheEntry(t, pool, "ext", "alice/user/a.bin", cache.StateClean)

	if err := pool.Close(); err != nil {
		t.Fatalf("Close pool: %v", err)
	}
	rr := doSettingsReq(t, settingsRoutes(h), settingsCtx("boss", string(accesskey.RoleAdmin)),
		http.MethodPut, "/api/volumes/ext/settings/cache", []byte(`{"enabled":false}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("清理失败不得使 PUT 失败，got %d body=%s", rr.Code, rr.Body.String())
	}
	if audit := buf.String(); !strings.Contains(audit, `purge=error:closed`) {
		t.Fatalf("审计应标注固定失败类别，got %s", audit)
	}
}

// TestCacheSettingsSummary_PurgeSuffix 锁定摘要格式（无 purge 时不追加片段）。
func TestCacheSettingsSummary_PurgeSuffix(t *testing.T) {
	t.Parallel()
	if got := cacheSettingsSummary([]byte(`{"enabled":true}`), ""); got != "enabled=true" {
		t.Fatalf("无清理摘要 = %q", got)
	}
	if got := cacheSettingsSummary([]byte(`{"enabled":false}`), "clean:3"); got != "enabled=false purge=clean:3" {
		t.Fatalf("清理摘要 = %q", got)
	}
	if got := cacheSettingsSummary([]byte(`{}`), "clean:1"); got != "载荷非法" {
		t.Fatalf("非法载荷摘要 = %q", got)
	}
}
