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
	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestCreatePoolRuntime_RegistersDeclaredAndDecoratesNewUserVolume 锁 P0：
// 运行期 UI 建池后，新建带 extra.cache.pool 的用户卷必须立刻被装饰（重启前也生效）。
func TestCreatePoolRuntime_RegistersDeclaredAndDecoratesNewUserVolume(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.CachePools = nil // 从零池起步（空配置部署）
	})
	poolDir := t.TempDir()
	w.cfg.CachePools = append(w.cfg.CachePools, config.CachePoolConfig{
		Name:     "fresh-pool",
		Storages: []config.CacheStorageConfig{{Path: poolDir, MaxBytes: 1 << 20}},
	})
	if err := w.CreatePoolRuntime(context.Background(), "fresh-pool"); err != nil {
		t.Fatalf("CreatePoolRuntime: %v", err)
	}
	store := uservolume.New(t.TempDir())
	extra := map[string]any{"cache": map[string]any{"enabled": true, "pool": "fresh-pool", "persist_private": true}}
	if err := store.Create("alice", uservolume.Volume{
		Name: "uv-new", Owner: "alice", Type: "webdav", Extra: extra,
	}); err != nil {
		t.Fatalf("Create user volume: %v", err)
	}
	w.BindUserVolumeStore(store)
	raw := &extFS{files: map[string]string{}}
	cfs, ok := w.Decorate("uv-new", raw).(*cache.CachedFS)
	if !ok {
		t.Fatal("运行期建池后新建用户卷应立刻被装饰（不能重启前恒 raw）")
	}
	if got := cfs.BindingPool(); got == nil || got != w.PoolByName("fresh-pool") {
		t.Fatalf("装饰器绑定池不符: %v", got)
	}
	if _, ok := w.CacheBaseline("uv-new"); !ok {
		t.Fatal("CacheBaseline 应识别该卷（cache 分区必须可见）")
	}
}

// TestCreatePoolRuntime_InstallsDecoratorFromZeroPools 锁空配置部署自举闭环：
// 启动时零缓存池 ⇒ Build 未安装进程级 FS 装饰器；运行期经 Web UI 建第一个池后必须补装，
// 否则随后新建的带缓存池用户卷在重启前完全不会被装饰（缓存配置无声不生效）。
func TestCreatePoolRuntime_InstallsDecoratorFromZeroPools(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *config.Config) {
		cfg.CachePools = nil
	})
	if w.installed {
		t.Fatal("启动零池时不应安装装饰器")
	}
	w.cfg.CachePools = append(w.cfg.CachePools, config.CachePoolConfig{
		Name:     "fresh-pool",
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	})
	if err := w.CreatePoolRuntime(context.Background(), "fresh-pool"); err != nil {
		t.Fatalf("CreatePoolRuntime: %v", err)
	}
	if !w.installed {
		t.Fatal("运行期创建首个缓存池后必须补装 FS 装饰器（否则新卷 extra.cache 不生效直到重启）")
	}
	// Install 必须幂等：再次建池/显式调用不得重复安装（防重复启动盘探测协程）。
	w.Install()
	if !w.installed {
		t.Fatal("Install 后 installed 应为 true")
	}
}

// TestCacheRuntimeBinding_SwitchPersistClear 锁运行期切换绑定：
//   - PUT pool 立即生效 + 写覆盖文件；
//   - 重启（重新 Build）仍生效（在 Decorate 前读取覆盖）；
//   - pool:"" 清除覆盖回到声明式基线。
func TestCacheRuntimeBinding_SwitchPersistClear(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	pool1Dir := t.TempDir()
	pool2Dir := t.TempDir()
	cfg := config.Default()
	cfg.StorageRoot = root
	cfg.CachePools = []config.CachePoolConfig{
		{Name: "p1", Storages: []config.CacheStorageConfig{{Path: pool1Dir, MaxBytes: 1 << 20}}},
		{Name: "p2", Storages: []config.CacheStorageConfig{{Path: pool2Dir, MaxBytes: 1 << 20}}},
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
	w.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	raw := &extFS{files: map[string]string{}}
	cfs, ok := w.Decorate("ext", raw).(*cache.CachedFS)
	if !ok {
		t.Fatal("ext 应被装饰")
	}
	if cfs.BindingPool() != w.PoolByName("p1") {
		t.Fatal("初始应绑定声明式基线 p1")
	}
	// 切换绑定（仅 pool 载荷，enabled 保留当前值）。
	if _, _, uerr := w.updateCacheSettings(context.Background(), "ext", []byte(`{"pool":"p2"}`)); uerr != nil {
		t.Fatalf("update pool p2: %v", uerr)
	}
	if cfs.BindingPool() != w.PoolByName("p2") {
		t.Fatal("切换后应立即绑定 p2（同一装饰器实例，不重建 FS 链）")
	}
	if _, sterr := os.Stat(filepath.Join(root, "meta", "cache-bindings.ui.yaml")); sterr != nil {
		t.Fatalf("运行期绑定覆盖文件未写入: %v", sterr)
	}
	if got := w.PoolUsers("p2"); len(got) == 0 {
		t.Fatal("PoolUsers 应包含运行期绑定到 p2 的卷")
	}
	if view, _, verr := w.CacheVolumeSettingsSection(context.Background(), "ext"); verr != nil {
		t.Fatalf("CacheVolumeSettingsSection: %v", verr)
	} else if view.ReadOnly {
		t.Fatal("已绑定 settings store，分区不应只读")
	}

	// 重启：先关闭旧实例（释放缓存盘跨进程锁，等价于真实重启），再重新 Build；
	// 覆盖文件须在 Decorate 前生效。
	if cerr := w.Close(); cerr != nil {
		t.Fatalf("关闭旧实例: %v", cerr)
	}
	w2, err := Build(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("restart Build: %v", err)
	}
	w2.stopEvictWorkersForTest()
	t.Cleanup(func() { _ = w2.Close() })
	raw2 := &extFS{files: map[string]string{}}
	cfs2, ok := w2.Decorate("ext", raw2).(*cache.CachedFS)
	if !ok {
		t.Fatal("重启后 ext 应被装饰（持久化绑定必须被读取）")
	}
	if cfs2.BindingPool() != w2.PoolByName("p2") {
		t.Fatal("重启后应保持运行期绑定 p2")
	}
	w2.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	// 清除覆盖（pool:""）→ 回到基线 p1。
	if _, _, uerr := w2.updateCacheSettings(context.Background(), "ext", []byte(`{"pool":""}`)); uerr != nil {
		t.Fatalf("clear binding: %v", uerr)
	}
	if cfs2.BindingPool() != w2.PoolByName("p1") {
		t.Fatal("清除运行期覆盖后应回到声明式基线 p1")
	}
	if w2.runtimeBinding("ext") != "" {
		t.Fatalf("清除后 runtimeBinding 应为空，got %q", w2.runtimeBinding("ext"))
	}
}

// TestUpdateCacheSettings_RejectsUnknownPool 目标池不存在 ⇒ 400 语义（ErrSettingsPayloadInvalid），
// 且不写覆盖文件、不改当前绑定。
func TestUpdateCacheSettings_RejectsUnknownPool(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := config.Default()
	cfg.StorageRoot = root
	cfg.CachePools = []config.CachePoolConfig{{
		Name: "p1", Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	cfg.Volumes = []config.VolumeConfig{
		{Name: "main", Root: root},
		{Name: "ext", Type: "webdav", Extra: map[string]any{"cache": map[string]any{"enabled": true, "pool": "p1", "persist_private": true}}},
	}
	w, err := Build(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	w.stopEvictWorkersForTest()
	t.Cleanup(func() { _ = w.Close() })
	w.BindSettingsStore(registry.NewStateSettingsStore(localStateStoreForTest(t)))
	raw := &extFS{files: map[string]string{}}
	cfs, ok := w.Decorate("ext", raw).(*cache.CachedFS)
	if !ok {
		t.Fatal("ext 应被装饰")
	}
	if _, _, uerr := w.updateCacheSettings(context.Background(), "ext", []byte(`{"pool":"no-such-pool"}`)); uerr == nil {
		t.Fatal("未知池应被拒绝")
	}
	if cfs.BindingPool() != w.PoolByName("p1") {
		t.Fatal("被拒后不应改变当前绑定")
	}
	if _, err := os.Stat(filepath.Join(root, "meta", "cache-bindings.ui.yaml")); !os.IsNotExist(err) {
		t.Fatalf("被拒后不应写覆盖文件: %v", err)
	}
}

// TestForgetVolume_ClearsRuntimeBinding 卷删除/回滚清除缓存事实时必须同步清运行期绑定：
// 否则已删用户卷仍以 boundVolumesForPool 占住缓存池（PoolUsers 阻塞删池），同名重建还会
// 继承旧池绑定（指向错误远端内容）。
func TestForgetVolume_ClearsRuntimeBinding(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := config.Default()
	cfg.StorageRoot = root
	cfg.CachePools = []config.CachePoolConfig{
		{Name: "p1", Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}}},
		{Name: "p2", Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}}},
	}
	cfg.Volumes = []config.VolumeConfig{
		{Name: "main", Root: root},
		{Name: "ext", Type: "webdav", Extra: map[string]any{"cache": map[string]any{"enabled": true, "pool": "p1"}}},
	}
	w, err := Build(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	w.stopEvictWorkersForTest()
	t.Cleanup(func() { _ = w.Close() })
	w.setRuntimeBinding("ext", "p2")
	if err := w.saveRuntimeBindings(); err != nil {
		t.Fatalf("saveRuntimeBindings: %v", err)
	}
	if got := w.runtimeBinding("ext"); got != "p2" {
		t.Fatalf("前置 runtimeBinding=%q want p2", got)
	}
	if users := w.PoolUsers("p2"); len(users) == 0 {
		t.Fatal("前置 PoolUsers(p2) 应包含 ext")
	}
	w.ForgetVolume("ext")
	if got := w.runtimeBinding("ext"); got != "" {
		t.Fatalf("ForgetVolume 后 runtimeBinding 应清空, got %q", got)
	}
	if users := w.PoolUsers("p2"); len(users) != 0 {
		t.Fatalf("ForgetVolume 后 PoolUsers(p2) 应不含已删卷: %v", users)
	}
	raw, rerr := os.ReadFile(filepath.Join(root, "meta", "cache-bindings.ui.yaml"))
	if rerr != nil {
		t.Fatalf("读取绑定文件: %v", rerr)
	}
	if strings.Contains(string(raw), "ext") {
		t.Fatalf("绑定覆盖文件不应残留已删卷: %s", raw)
	}
}
