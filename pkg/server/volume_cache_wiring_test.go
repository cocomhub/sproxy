// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volume_cache_wiring_test.go 钉住「远程卷本地缓存卷」的装配接线（任务 12a）：
//
//   - 配置卷声明 extra.cache 且池已就绪 ⇒ 整卷数据面链内含 *cache.CachedFS；
//   - 私密卷（非直链 / secretdata）默认不缓存，persist_private 才允许；
//   - 未开启缓存 / 本地卷 / 未知卷 ⇒ 返回原始 FS（零回归）；
//   - 池的 Config.Volumes 与卷声明一致，启动重建能把盘上条目归属回声明卷；
//   - 运行期用户卷经 store 按名索引解析 extra.cache（恢复路径）；
//   - 未配置 cache_pools ⇒ install 为空操作（不触碰进程级装饰器）。

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/filelock"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

const cacheWiringTestPool = "pool1"

// cacheWiringExtra 构造卷的 extra.cache 段（enabled + 池引用 + 可选 persist_private）。
func cacheWiringExtra(persistPrivate bool) map[string]any {
	cacheExtra := map[string]any{
		"enabled": true,
		"pool":    cacheWiringTestPool,
	}
	if persistPrivate {
		cacheExtra["persist_private"] = true
	}
	return map[string]any{"cache": cacheExtra}
}

// newCacheWiringFixture 构造「默认本地卷 + 可选外部卷 + 一个缓存池」的最小装配。
func newCacheWiringFixture(t *testing.T, mutate func(*Config)) *cacheWiring {
	t.Helper()
	root := t.TempDir()
	cfg := Default()
	cfg.StorageRoot = root
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: root}}
	cfg.CachePools = []config.CachePoolConfig{{
		Name: cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{
			Path:     t.TempDir(),
			MaxBytes: 1 << 20,
		}},
	}}
	if mutate != nil {
		mutate(cfg)
	}
	w, err := buildCachePools(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("buildCachePools: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

// TestWiring_BackendNotEnabledStaysRaw 未声明 extra.cache / enabled=false / 本地卷 / 未知卷
// 一律返回原始 FS（缓存零回归）。
func TestWiring_BackendNotEnabledStaysRaw(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes,
			VolumeConfig{Name: "nocache", Type: "webdav"},
			VolumeConfig{Name: "disabled", Type: "webdav", Extra: map[string]any{
				"cache": map[string]any{"enabled": false, "pool": cacheWiringTestPool},
			}},
		)
	})
	raw := &extFS{files: map[string]string{}}
	for _, name := range []string{"nocache", "disabled", "main", "unknown-volume"} {
		if got := w.decorate(name, raw); got != raw {
			t.Errorf("卷 %q 不应被缓存装饰（got %T）", name, got)
		}
	}
}

// TestWiring_PrivateVolumeNotCached 私密卷（非直链 / secretdata）默认不缓存，
// persist_private=true 才允许。
func TestWiring_PrivateVolumeNotCached(t *testing.T) {
	t.Parallel()
	raw := &extFS{files: map[string]string{}}
	// (a) 非直链外部卷（volumePrivate=true）+ enabled=true 但未 persist ⇒ raw。
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes, VolumeConfig{
			Name: "private", Type: "webdav", Extra: cacheWiringExtra(false),
		})
	})
	if got := w.decorate("private", raw); got != raw {
		t.Errorf("私密卷默认不应缓存（got %T）", got)
	}
	// (b) secretdata 恒私密（即使未配 persist）⇒ raw。
	wSecret := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes, VolumeConfig{
			Name: "secret", Type: volume.TypeSecretdata, Extra: cacheWiringExtra(false),
		})
	})
	if got := wSecret.decorate("secret", raw); got != raw {
		t.Errorf("secretdata 卷默认不应缓存（got %T）", got)
	}
	// (c) persist_private=true ⇒ 私密卷允许落缓存（此时应装饰为 CachedFS）。
	wPersist := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes, VolumeConfig{
			Name: "private", Type: "webdav", Extra: cacheWiringExtra(true),
		})
	})
	if _, ok := wPersist.decorate("private", raw).(*cache.CachedFS); !ok {
		t.Error("persist_private=true 时私密卷应被缓存装饰")
	}
}

// TestWiring_UserVolumeGetsCachedFS 运行期用户卷经 store 的按名索引解析 extra.cache。
func TestWiring_UserVolumeGetsCachedFS(t *testing.T) {
	t.Parallel()
	store := NewUserVolumeStore(t.TempDir())
	// persist_private=true：用户卷不持久化 DirectLink ⇒ 恒按私密处理。
	if err := store.Create("alice", UserVolume{
		Name: "uv1", Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	w := newCacheWiringFixture(t, nil)
	w.bindUserVolumeStore(store)
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.decorate("uv1", raw).(*cache.CachedFS); !ok {
		t.Fatal("用户卷（persist_private=true）应被缓存装饰")
	}
	// 未声明 persist_private 的用户卷（私密默认）⇒ raw。
	if err := store.Create("alice", UserVolume{
		Name: "uv2", Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(false),
	}); err != nil {
		t.Fatalf("Create uv2: %v", err)
	}
	raw2 := &extFS{files: map[string]string{}}
	if got := w.decorate("uv2", raw2); got != raw2 {
		t.Errorf("未 persist_private 的用户卷不应缓存（got %T）", got)
	}
}

// TestWiring_PoolVolumesDeclared 池的 Config.Volumes = 引用该池的卷名；启动重建按声明
// 把盘上物理文件归属回该卷（volList 与重建结果双证）。
func TestWiring_PoolVolumesDeclared(t *testing.T) {
	t.Parallel()
	cacheRoot := t.TempDir()
	// 预置一条盘上物理文件：重建应把它登记为 unverified（归属依据 = 声明卷集合）。
	filePath := filepath.Join(cacheRoot, "alice", "user", "a.bin")
	if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filePath, []byte("cached"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes,
			VolumeConfig{Name: "ext", Type: "webdav", Extra: cacheWiringExtra(false)},
			VolumeConfig{Name: "other", Type: "webdav"},
		)
		cfg.CachePools[0].Storages[0].Path = cacheRoot
	})
	if got := w.volList[cacheWiringTestPool]; !reflect.DeepEqual(got, []string{"ext"}) {
		t.Fatalf("池声明卷列表 = %v, want [ext]", got)
	}
	pool := w.pool(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	entry, ok := pool.Lookup(cache.EntryRef{
		Owner: "alice", Volume: "ext", Path: "alice/user/a.bin",
	})
	if !ok || entry.State != cache.StateUnverified {
		t.Fatalf("重建条目 = %+v ok=%v, want unverified（归属卷 ext）", entry, ok)
	}
}

// TestWiring_ConfigVolumeGetsCachedFS 配置卷经真实装配（assembleVolumes）获得 CachedFS：
// 装饰器安装在整卷唯一入口 `capacity.WrapStorageVolume` 内部，VolumeView 链可下探到它。
func TestWiring_ConfigVolumeGetsCachedFS(t *testing.T) {
	// sproxy:serial: 进程级 FS 装饰器（capacity.SetFSDecorator）是全局状态，
	// 本用例验证真实装配路径（assembleVolumes 内部应用装饰器），无法与其他用例并行。
	typ := fmt.Sprintf("cachewire-%d", time.Now().UnixNano())
	registry.RegisterBackend(typ, func(_ context.Context, _ volume.Volume) (registry.ExternalBackend, error) {
		return &extBackend{fs: &extFS{files: map[string]string{}}}, nil
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })

	root := t.TempDir()
	cfg := Default()
	cfg.StorageRoot = root
	cfg.Volumes = []VolumeConfig{
		{Name: "main", Root: root},
		{Name: "ext", Type: typ, DirectLink: true, Extra: cacheWiringExtra(false)},
	}
	cfg.CachePools = []config.CachePoolConfig{{
		Name: cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{
			Path:     t.TempDir(),
			MaxBytes: 1 << 20,
		}},
	}}
	w, err := buildCachePools(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("buildCachePools: %v", err)
	}
	t.Cleanup(func() {
		capacity.SetFSDecorator(nil)
		_ = w.Close()
	})
	w.install()
	vs, err := assembleVolumes(cfg, testLogger())
	if err != nil {
		t.Fatalf("assembleVolumes: %v", err)
	}
	t.Cleanup(func() { _ = vs.Close() })
	w.bindVolumeSet(vs)

	view, ok := vs.VolumeView("ext", registry.ViewUser)
	if !ok {
		t.Fatal("VolumeView(ext) 不可用")
	}
	fsys := view
	for {
		if _, ok := fsys.(*cache.CachedFS); ok {
			return
		}
		inner, ok := fsys.(interface{ Inner() syncpkg.FS })
		if !ok {
			break
		}
		next := inner.Inner()
		if next == nil || next == fsys {
			break
		}
		fsys = next
	}
	t.Fatalf("配置卷 ext 的 VolumeView 链内未找到 *cache.CachedFS（链尾 %T）", fsys)
}

// TestWiring_DiskBusyDisablesPool 非阻塞加锁命中 EWOULDBLOCK（他进程持有同一 cache 盘）：
// **禁用该池并继续启动**（不阻塞、不无锁共用），装配整体成功。
func TestWiring_DiskBusyDisablesPool(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := Default()
	cfg.StorageRoot = root
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: root}}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	w, err := buildCachePoolsWith(t.Context(), cfg, cfg.StorageRoot, testLogger(),
		func(*os.File) error { return filelock.ErrBusy })
	if err != nil {
		t.Fatalf("磁盘被占用时装配应继续（缓存可选），got error: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if w.pool(cacheWiringTestPool) != nil {
		t.Fatal("磁盘被其它进程占用时该池应被禁用")
	}
	// 禁用的池不得留下半开资源：worker 未启动、锁未持有。
	w.mu.Lock()
	workers, locks := len(w.workers), len(w.locks)
	w.mu.Unlock()
	if workers != 0 || locks != 0 {
		t.Fatalf("禁用池后不应残留 worker/lock：workers=%d locks=%d", workers, locks)
	}
}

// TestWiring_DeleteVolumeInvalidatesCache 卷删除（同名重建前）必须整卷失效缓存条目：
// 否则新卷会命中上一卷的内容（错误数据 + 隐私面）。
func TestWiring_DeleteVolumeInvalidatesCache(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, nil)
	pool := w.pool(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	ref := cache.EntryRef{Owner: "alice", Volume: "uv1", Path: "alice/user/a.bin"}
	handle, err := pool.BeginWrite(ref, 4)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, err := handle.Write([]byte("data")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := handle.Commit(4, cache.StateClean); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if _, ok := pool.Lookup(ref); !ok {
		t.Fatal("前置：条目应已落缓存")
	}
	w.invalidateVolume("uv1")
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("卷删除后旧条目仍可命中（同名重建会读到上一卷内容）")
	}
}

// TestWiring_SecretdataTargetAutoCacheable secretdata 的内容目标卷（extra.target 指向）
// 自动视为「密文可缓存」：无需 persist_private 即装饰；非目标私密卷仍须 persist_private。
func TestWiring_SecretdataTargetAutoCacheable(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		// base 是非直链外部卷（volumePrivate=true）、开了 extra.cache 但**没有**
		// persist_private；它被 secretdata 的 target 引用 ⇒ 只存密文 ⇒ 自动允许缓存。
		cfg.Volumes = append(cfg.Volumes,
			VolumeConfig{Name: "base", Type: "webdav", Extra: cacheWiringExtra(false)},
			VolumeConfig{Name: "sd", Type: volume.TypeSecretdata, Extra: map[string]any{
				"target": "base/enc",
				// 包装层声明 extra.cache 不生效（数据面是解密视图）⇒ 必须仍返回 raw 并告警。
				"cache": map[string]any{"enabled": true, "persist_private": true, "pool": cacheWiringTestPool},
			}},
		)
	})
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.decorate("base", raw).(*cache.CachedFS); !ok {
		t.Fatal("secretdata 的内容目标卷应在无 persist_private 时也允许缓存（密文可缓存）")
	}
	if got := w.decorate("sd", raw); got != raw {
		t.Errorf("secretdata 卷自身（解密视图）不应被缓存装饰（got %T）", got)
	}
}

// TestCacheTargetsOf_SecretURLAndTargets 密文目标卷推导：secretdata 的 target/targets、
// secret_url 引用的具名 secrets 卷；本地 target 与 per-owner 默认桶不产生卷名引用。
func TestCacheTargetsOf_SecretURLAndTargets(t *testing.T) {
	t.Parallel()
	got := cipherTargetsOf(volume.Volume{
		Name: "sd", Type: volume.TypeSecretdata,
		Extra: map[string]any{
			"target":     "base/enc",
			"targets":    []any{"/mnt/replica1", "local"},
			"secret_url": "secrets://keys/default",
		},
	})
	want := map[string]bool{"base": true, "keys": true}
	if len(got) != len(want) {
		t.Fatalf("cipherTargetsOf = %v, want %v", got, want)
	}
	for _, name := range got {
		if !want[name] {
			t.Errorf("cipherTargetsOf 多出 %q（%v）", name, got)
		}
	}
	// local / 空 target / per-owner 默认桶 ⇒ 无引用。
	if refs := cipherTargetsOf(volume.Volume{
		Type: volume.TypeSecretdata,
		Extra: map[string]any{
			"target":     "local",
			"secret_url": "secrets://default-secrets/k",
		},
	}); len(refs) != 0 {
		t.Fatalf("本地 target/默认 secrets 桶不应产生卷名引用：%v", refs)
	}
}

// TestUserVolumeStore_IndexedVolumeKeepsExtraAndOwner 按名索引：加密配置下仍保留明文
// Extra（否则缓存装饰看不到 extra.cache）；跨 owner 同名 ⇒ 无法唯一归属（查不到）。
func TestUserVolumeStore_IndexedVolumeKeepsExtraAndOwner(t *testing.T) {
	t.Parallel()
	store := NewUserVolumeStore(t.TempDir(), bytes.Repeat([]byte{7}, 32))
	if err := store.Create("alice", UserVolume{
		Name: "uvx", Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	uv, ok := store.IndexedVolume("uvx")
	if !ok || uv == nil {
		t.Fatal("索引应命中新建卷")
	}
	if uv.Extra == nil {
		t.Fatal("加密落盘不应清空索引里的明文 Extra（缓存装饰按它解析 extra.cache）")
	}
	// 另一个 owner 删除同名卷不得摘掉 alice 的索引条目。
	store.forgetIndexedVolume("bob", "uvx")
	if _, ok := store.IndexedVolume("uvx"); !ok {
		t.Fatal("删除其它 owner 的同名卷不应移除本 owner 的索引条目")
	}
	// 跨 owner 同名 ⇒ nil 哨兵 ⇒ 查不到（无法唯一归属）。
	if err := store.Create("bob", UserVolume{
		Name: "uvx", Owner: "bob", Type: "webdav", Extra: cacheWiringExtra(true),
	}); err != nil {
		t.Fatalf("Create bob: %v", err)
	}
	if _, ok := store.IndexedVolume("uvx"); ok {
		t.Fatal("跨 owner 同名用户卷无法唯一归属，应查不到")
	}
}
