// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestPersistCacheUpdate_ConflictRollbackKeepsConcurrentBinding 两个并发 PUT settings/cache
// 基于同一旧版本规划 pool 切换（A=p2, B=p3）：A 先成功落盘并写绑定；B 随后 CAS 冲突失败，
// 回滚只能恢复「B 修改前的实际绑定」（p2），不得用 B 规划时捕获的过期 oldBinding("")
// 把 A 已成功的绑定清掉（否则 A 返回成功但池绑定丢失/重启后不一致）。
func TestPersistCacheUpdate_ConflictRollbackKeepsConcurrentBinding(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := config.Default()
	cfg.StorageRoot = root
	cfg.CachePools = []config.CachePoolConfig{
		{Name: "p1", Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}}},
		{Name: "p2", Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}}},
		{Name: "p3", Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}}},
	}
	cfg.Volumes = []config.VolumeConfig{
		{Name: "main", Root: root},
		{Name: "ext", Type: "webdav", Extra: map[string]any{"cache": map[string]any{
			"enabled": true, "pool": "p1", "persist_private": true,
		}}},
	}
	w, err := Build(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	w.stopEvictWorkersForTest()
	t.Cleanup(func() { _ = w.Close() })
	store := registry.NewStateSettingsStore(localStateStoreForTest(t))
	w.BindSettingsStore(store)
	if _, ok := w.Decorate("ext", &extFS{files: map[string]string{}}).(*cache.CachedFS); !ok {
		t.Fatal("ext 应被缓存装饰")
	}
	ex, ok := w.CacheBaseline("ext")
	if !ok {
		t.Fatal("ext 应有缓存基线")
	}
	ctx := context.Background()
	planA, aerr := w.planCacheUpdate(ctx, "ext", ex, store, []byte(`{"pool":"p2"}`))
	if aerr != nil {
		t.Fatalf("plan A: %v", aerr)
	}
	planB, berr := w.planCacheUpdate(ctx, "ext", ex, store, []byte(`{"pool":"p3"}`))
	if berr != nil {
		t.Fatalf("plan B: %v", berr)
	}
	if _, perr := w.persistCacheUpdate(ctx, "ext", store, planA); perr != nil {
		t.Fatalf("persist A: %v", perr)
	}
	if got := w.runtimeBinding("ext"); got != "p2" {
		t.Fatalf("A 成功后绑定应为 p2, got %q", got)
	}
	if _, perr := w.persistCacheUpdate(ctx, "ext", store, planB); perr == nil {
		t.Fatal("B 使用过期版本 CAS 应冲突失败")
	}
	if got := w.runtimeBinding("ext"); got != "p2" {
		t.Fatalf("B 冲突回滚不得覆盖 A 的成功绑定: got %q, want p2", got)
	}
	raw, rerr := os.ReadFile(filepath.Join(root, "meta", "cache-bindings.ui.yaml"))
	if rerr != nil {
		t.Fatalf("读取绑定文件: %v", rerr)
	}
	if !strings.Contains(string(raw), "pool: p2") {
		t.Fatalf("绑定文件应保留 A 的 p2, got:\n%s", raw)
	}
}
