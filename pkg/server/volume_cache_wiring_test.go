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
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"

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
	// **测试夹具停掉后台淘汰 worker**（2026-12-01 flake 修复）。
	//
	// 为什么：`buildCachePools` 里的 `worker.Start(ctx)` 会**立即执行一轮淘汰**
	// （`loop` → `RunOnce`），而夹具的池容量只有 1 MiB、用例却提交 8 MiB 条目 ⇒
	// 取决于 goroutine 调度，那一轮淘汰可能抢在「用例已提交条目、还没读 API」之间把条目删掉：
	//
	//	--- FAIL: TestCacheFilesAPI_AggregatesSecretdataToOriginalFile
	//	    total = 2, want 3     （-count=30 复现 2 次；频率随负载）
	//
	// `Stop()` 会**等待在途那一轮结束**，且此时用例尚未提交任何条目 ⇒ 空跑一轮后彻底停止。
	// 需要验证淘汰行为的用例用 newCacheWiringFixtureEvict（保留 worker）。
	w.stopEvictWorkersForTest()
	t.Cleanup(func() { _ = w.Close() })
	return w
}

// stopEvictWorkersForTest 停止全部后台淘汰 worker（等待在途一轮结束）。
//
// 只供测试夹具使用：`w.Close()` 会 Stop，但用例在 **Close 之前**就要读 API，
// 所以必须显式提前停。
func (w *cacheWiring) stopEvictWorkersForTest() {
	w.mu.Lock()
	workers := append([]*cache.EvictWorker(nil), w.workers...)
	w.mu.Unlock()
	for _, wk := range workers {
		wk.Stop()
	}
}

// TestWiring_UndeclaredOrUnresolvableStaysRaw 未声明 extra.cache / 本地卷 / 未知卷
// 一律返回原始 FS（缓存零回归，装饰器不挂）。
//
// 注：`extra.cache` 声明了 pool 的**公开**卷即使显式 `enabled: false` 也会得到装饰器
// （初始关闭、纯透传）——开关必须恒存在才能运行期热开启，见
// TestWiring_ExplicitDisabledDecoratorStaysPresent。
func TestWiring_UndeclaredOrUnresolvableStaysRaw(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes,
			VolumeConfig{Name: "nocache", Type: "webdav"},
			// 声明了 cache 但 pool 指向未声明的池 ⇒ 无法构造策略 ⇒ raw。
			VolumeConfig{Name: "dangling-pool", Type: "webdav", DirectLink: true, Extra: map[string]any{
				"cache": map[string]any{"enabled": true, "pool": "no-such-pool"},
			}},
		)
	})
	raw := &extFS{files: map[string]string{}}
	for _, name := range []string{"nocache", "dangling-pool", "main", "unknown-volume"} {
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
	if !privateCachedButDenied(t, w, "private", raw) {
		t.Error("私密卷应保留装饰器但策略默认 nocache（运行期密文前缀可放行）")
	}
	// (b) secretdata 恒私密（即使未配 persist）⇒ 策略 nocache（包装/解密视图自身不承载内容）。
	wSecret := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes, VolumeConfig{
			Name: "secret", Type: volume.TypeSecretdata, Extra: cacheWiringExtra(false),
		})
	})
	if got := wSecret.decorate("secret", raw); got != raw {
		t.Errorf("secretdata 卷自身（解密视图）不应被装饰（got %T）", got)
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
	store := uservolume.New(t.TempDir())
	// persist_private=true：用户卷不持久化 DirectLink ⇒ 恒按私密处理。
	if err := store.Create("alice", uservolume.Volume{
		Name: "uv1", Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(true),
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	w := newCacheWiringFixture(t, nil)
	w.BindUserVolumeStore(store)
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.decorate("uv1", raw).(*cache.CachedFS); !ok {
		t.Fatal("用户卷（persist_private=true）应被缓存装饰")
	}
	// 未声明 persist_private 的用户卷（私密默认）⇒ 装饰器保留、策略 nocache。
	//
	// 用**独立 wiring**：同一池已被 uv1 占用时，多卷止血守卫会让 uv2 返回 raw（见
	// TestWiring_SecondVolumeSamePoolSkipped），本用例只验证私密卷的装饰/策略语义。
	store2 := uservolume.New(t.TempDir())
	if err := store2.Create("alice", uservolume.Volume{
		Name: "uv2", Owner: "alice", Type: "webdav", Extra: cacheWiringExtra(false),
	}); err != nil {
		t.Fatalf("Create uv2: %v", err)
	}
	w2 := newCacheWiringFixture(t, nil)
	w2.BindUserVolumeStore(store2)
	raw2 := &extFS{files: map[string]string{}}
	if !privateCachedButDenied(t, w2, "uv2", raw2) {
		t.Error("未 persist_private 的用户卷应保留装饰器但策略 nocache")
	}
}

// TestWiring_PoolVolumesDeclared 池的 Config.Volumes = 引用该池的卷名；启动重建按声明
// 把盘上物理文件归属回该卷（volList 与重建结果双证）。
func TestWiring_PoolVolumesDeclared(t *testing.T) {
	t.Parallel()
	cacheRoot := t.TempDir()
	// 预置一条盘上物理文件（布局 v1：首段为卷名）：重建应把它登记为 unverified。
	filePath := filepath.Join(cacheRoot, "ext", "alice", "user", "a.bin")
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
	pool := w.PoolByName(cacheWiringTestPool)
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
	if w.PoolByName(cacheWiringTestPool) != nil {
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

// TestWiring_DeleteVolumeInvalidatesCache 卷删除（同名重建前）必须经**真实删除 handler**
// 整卷失效缓存条目，并清除卷事实与密文源登记：否则新卷会命中上一卷的内容（错误数据 + 隐私面）。
func TestWiring_DeleteVolumeInvalidatesCache(t *testing.T) {
	t.Parallel()
	registerUserVolTestBackend()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	store := uservolume.New(cfg.StorageRoot)
	h.SetUserVolumeStore(store)

	// 装配缓存池 + 装饰器（真实 wiring）。
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	w := newCacheWiringFixture(t, func(c *Config) { c.StorageRoot = cfg.StorageRoot })
	h.cacheWiring = w
	t.Cleanup(func() { _ = w.Close() })

	const volName = "uvdel"
	// 建卷（走真实 handler，使 store/Set/缓存事实齐全）。
	mux := userVolWrap(h, "alice")
	body := `{"name":"` + volName + `","type":"` + userVolumeTestType + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/user", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("建卷状态 = %d, body=%s", rec.Code, rec.Body.String())
	}
	// 前置：卷事实 & 密文源登记就位（noteVolume 生效）。
	if _, ok := w.volumeInfo(volName); !ok {
		t.Fatal("前置：建卷后应有卷事实")
	}
	w.markCipherSource(volName, volName, "alice/user") // 模拟密文源登记（wrapper=卷自身），断言删除时被清除

	// 写一条 clean 缓存条目。
	pool := w.PoolByName(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	ref := cache.EntryRef{Owner: "alice", Volume: volName, Path: "alice/user/a.bin"}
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

	// 真实删除链路。
	req = httptest.NewRequest(http.MethodDelete, "/api/volumes/user?name="+volName, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("删卷状态 = %d, body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := pool.Lookup(ref); ok {
		t.Fatal("删卷后旧条目仍可命中（同名重建会读到上一卷内容）")
	}
	if _, ok := w.volumeInfo(volName); ok {
		t.Error("删卷后卷事实应被清除（w.infos）")
	}
	if got := w.cipherPrefixes(volName); len(got) != 0 {
		t.Errorf("删卷后密文源前缀应被清除（w.cipherSources），got %v", got)
	}
}

// TestWiring_SecretdataTargetPrefixScoped 密文放行是**前缀级**且按前缀桶归属判定：
// owner 限定嵌套（`target: base/alice/user/docs`）⇒ 该子树内的真实容器路径（hash 目录 +
// blob）可缓存；base 其余 user 路径仍 nocache；整卷 target（`target: base`）才全卷允许。
func TestWiring_SecretdataTargetPrefixScoped(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes,
			// base 是非直链外部卷、开了 extra.cache 但**没有** persist_private。
			VolumeConfig{Name: "base", Type: "webdav", Extra: cacheWiringExtra(false)},
			VolumeConfig{Name: "whole", Type: "webdav", Extra: cacheWiringExtra(false)},
			VolumeConfig{Name: "sd", Type: volume.TypeSecretdata, Extra: map[string]any{
				"target": "base/alice/user/docs",
			}},
			VolumeConfig{Name: "sdw", Type: volume.TypeSecretdata, Extra: map[string]any{"target": "whole"}},
		)
	})
	defaultDecide := func(name string) *cache.Policy {
		t.Helper()
		policy, err := w.policyFor(cacheWiringTestPool, name, false, w.cipherPrefixesProvider(name))
		if err != nil {
			t.Fatalf("policyFor(%s): %v", name, err)
		}
		return policy
	}
	entry := cache.EntryContext{Private: true}
	// 真实容器形态：前缀下 hash 目录 + blob（无 <owner>/<bucket> 段）⇒ 允许。
	if d := defaultDecide("base").Decide("alice/user/docs/dirhash/blobhash", 10, entry); d.Action != cache.ActionCache {
		t.Errorf("owner 限定嵌套的容器内对象应允许缓存，got %v", d.Action)
	}
	// base 其余明文 user 路径 ⇒ 仍 nocache（不整卷放行）。
	if d := defaultDecide("base").Decide("alice/user/other/a.bin", 10, entry); d.Action != cache.ActionNoCache {
		t.Errorf("base 其余 user 路径不应缓存，got %v", d.Action)
	}
	// 前缀下 sidecar ⇒ 仍 nocache（内置排除按原始路径）。
	if d := defaultDecide("base").Decide("alice/user/docs/dirhash/blob.meta", 10, entry); d.Action != cache.ActionNoCache {
		t.Errorf("前缀下 sidecar 仍应 nocache，got %v", d.Action)
	}
	// 整卷 target **不自动放行**（封装足迹对整卷跳过形态校验）：user 与非 user 桶都 nocache。
	for _, rel := range []string{"alice/user/a.bin", "alice/meta/x"} {
		if d := defaultDecide("whole").Decide(rel, 10, entry); d.Action != cache.ActionNoCache {
			t.Errorf("整卷 target 不应自动放行 %q，got %v", rel, d.Action)
		}
	}
	if got := w.cipherPrefixes("whole"); len(got) != 0 {
		t.Errorf("整卷 target 不应登记密文前缀，got %v", got)
	}
	// decorative 侧：base 有密文前缀 ⇒ 装饰成功；sd 自身（解密视图）仍 raw。
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.decorate("base", raw).(*cache.CachedFS); !ok {
		t.Fatal("密文目标卷应在无 persist_private 时也允许缓存")
	}
	if got := w.decorate("sd", raw); got != raw {
		t.Errorf("secretdata 卷自身（解密视图）不应被缓存装饰（got %T）", got)
	}
	// 登记的是子路径前缀（不是整卷）。
	if got := w.cipherPrefixes("base"); len(got) != 1 || got[0] != "alice/user/docs" {
		t.Fatalf("cipherPrefixes(base) = %v, want [alice/user/docs]", got)
	}
}

// TestWiring_SecretURLCannotGrantCipherCache 非 secretdata 卷在 extra.secret_url 里写别人
// 的卷名**不能**产生密文放行（审查 Important-1）；secretdata 的 secret_url 永不登记为内容源。
func TestWiring_SecretURLCannotGrantCipherCache(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes,
			VolumeConfig{Name: "victim", Type: "webdav", Extra: cacheWiringExtra(false)},
			// 普通（非 secretdata）卷伪造 secret_url 指向 victim。
			VolumeConfig{Name: "evil", Type: "webdav", Extra: func() map[string]any {
				ex := cacheWiringExtra(false)
				ex["secret_url"] = "secrets://victim/x"
				return ex
			}()},
			// secretdata 卷的 secret_url 指向 victim：密钥材料，不是内容来源。
			VolumeConfig{Name: "sd", Type: volume.TypeSecretdata, Extra: map[string]any{
				"target": "local", "secret_url": "secrets://victim/x",
			}},
		)
	})
	if len(w.cipherPrefixes("victim")) != 0 {
		t.Fatalf("extra.secret_url 不得把任意卷标记为密文内容源：%v", w.cipherPrefixes("victim"))
	}
	raw := &extFS{files: map[string]string{}}
	if !privateCachedButDenied(t, w, "victim", raw) {
		t.Error("victim 应保留装饰器但策略 nocache（secret_url 不得产生密文放行）")
	}
}

// TestCipherContainer 解析内容容器：target 嵌套/整卷、装配词汇 source（`卷:子路径` / `卷:`）、
// 本地/绝对路径不产生引用。
func TestCipherContainer(t *testing.T) {
	t.Parallel()
	cases := []struct {
		extra     map[string]any
		wantBase  string
		wantPre   string
		wantWhole bool
		wantOK    bool
	}{
		{map[string]any{"target": "base/alice/user/docs"}, "base", "alice/user/docs", false, true},
		{map[string]any{"target": "base"}, "base", "", true, true},
		{map[string]any{"source": "base:alice/user/docs"}, "base", "alice/user/docs", false, true},
		{map[string]any{"source": "base:"}, "base", "", true, true},
		{map[string]any{"target": "/mnt/local-root"}, "", "", false, false},
		{map[string]any{"target": "local"}, "", "", false, false},
		{map[string]any{"source": "base:../escape"}, "", "", false, false},
		{map[string]any{}, "", "", false, false},
	}
	for _, c := range cases {
		base, pre, whole, ok := SecretdataCipherTarget(volume.Volume{Type: volume.TypeSecretdata, Extra: c.extra})
		if base != c.wantBase || pre != c.wantPre || whole != c.wantWhole || ok != c.wantOK {
			t.Errorf("extra=%v → (%q,%q,%v,%v), want (%q,%q,%v,%v)",
				c.extra, base, pre, whole, ok, c.wantBase, c.wantPre, c.wantWhole, c.wantOK)
		}
	}
	// 非 secretdata 类型恒不产生引用。
	if _, _, _, ok := SecretdataCipherTarget(volume.Volume{Type: "webdav", Extra: map[string]any{"target": "base/enc"}}); ok {
		t.Error("非 secretdata 卷不应被解析为密文源")
	}
}

// TestWiring_WholeCipherTargetRequiresPersistPrivate 整卷 target 不自动放行：未 persist_private
// 时装配期 Warn 一次且不登记前缀；显式 persist_private 才放行（但仍受内置桶规则约束）。
func TestWiring_WholeCipherTargetRequiresPersistPrivate(t *testing.T) {
	t.Parallel()
	build := func(baseExtra map[string]any) (*cacheWiring, string) {
		t.Helper()
		var buf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
		root := t.TempDir()
		cfg := Default()
		cfg.StorageRoot = root
		cfg.Volumes = []VolumeConfig{
			{Name: "main", Root: root},
			{Name: "base", Type: "webdav", Extra: baseExtra},
			{Name: "sd", Type: volume.TypeSecretdata, Extra: map[string]any{"target": "base"}},
		}
		cfg.CachePools = []config.CachePoolConfig{{
			Name:     cacheWiringTestPool,
			Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
		}}
		w, err := buildCachePools(t.Context(), cfg, cfg.StorageRoot, log)
		if err != nil {
			t.Fatalf("buildCachePools: %v", err)
		}
		t.Cleanup(func() { _ = w.Close() })
		return w, buf.String()
	}
	// (a) 未 persist_private：Warn 一次、不登记前缀、不装饰。
	w, logs := build(cacheWiringExtra(false))
	if !strings.Contains(logs, "整卷密文目标不自动放行") {
		t.Fatalf("整卷 target 未 persist_private 应 Warn，log=%q", logs)
	}
	if got := w.cipherPrefixes("base"); len(got) != 0 {
		t.Fatalf("整卷 target 不应登记前缀，got %v", got)
	}
	raw := &extFS{files: map[string]string{}}
	if !privateCachedButDenied(t, w, "base", raw) {
		t.Error("整卷 target 未 persist_private 时应保留装饰器但策略 nocache")
	}
	// (b) 显式 persist_private：装饰成功、user 桶允许、非 user 桶仍 nocache。
	w2, _ := build(cacheWiringExtra(true))
	raw2 := &extFS{files: map[string]string{}}
	if _, ok := w2.decorate("base", raw2).(*cache.CachedFS); !ok {
		t.Fatal("persist_private 的整卷 target 应允许装饰")
	}
	policy, err := w2.policyFor(cacheWiringTestPool, "base", true, w2.cipherPrefixesProvider("base"))
	if err != nil {
		t.Fatalf("policyFor: %v", err)
	}
	entry := cache.EntryContext{Private: true}
	if d := policy.Decide("alice/user/a.bin", 10, entry); d.Action != cache.ActionCache {
		t.Errorf("persist_private 应允许 user 桶, got %v", d.Action)
	}
	for _, rel := range []string{"alice/meta/x", "alice/chunk/c"} {
		if d := policy.Decide(rel, 10, entry); d.Action != cache.ActionNoCache {
			t.Errorf("persist_private 不应放过非 user 桶 %q, got %v", rel, d.Action)
		}
	}
}

// privateCachedButDenied 断言私密卷**保留了装饰器**（运行期密文前缀可生效），但私有上下文
// 的明文路径策略恒 nocache（Important-2：装饰不再依赖装饰时刻的密文前缀快照）。
func privateCachedButDenied(t *testing.T, w *cacheWiring, name string, raw syncpkg.FS) bool {
	t.Helper()
	if _, ok := w.decorate(name, raw).(*cache.CachedFS); !ok {
		return false
	}
	policy, err := w.policyFor(cacheWiringTestPool, name, false, w.cipherPrefixesProvider(name))
	if err != nil {
		t.Fatalf("policyFor(%s): %v", name, err)
	}
	return policy.Decide("alice/user/plain.bin", 10, cache.EntryContext{Private: true}).Action == cache.ActionNoCache
}

// TestWiring_SourceFormRegistersPrefix 装配词汇 `extra.source: "<卷>:<子路径>"` 与 target
// 同源登记；`"<卷>:"`（整卷）不登记（需 persist_private）。
func TestWiring_SourceFormRegistersPrefix(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes,
			VolumeConfig{Name: "base", Type: "webdav", Extra: cacheWiringExtra(false)},
			VolumeConfig{Name: "sd", Type: volume.TypeSecretdata, Extra: map[string]any{
				"source": "base:alice/user/docs",
			}},
			VolumeConfig{Name: "sdw", Type: volume.TypeSecretdata, Extra: map[string]any{
				"source": "base:",
			}},
		)
	})
	if got := w.cipherPrefixes("base"); len(got) != 1 || got[0] != "alice/user/docs" {
		t.Fatalf("cipherPrefixes(base) = %v, want [alice/user/docs]", got)
	}
	policy, err := w.policyFor(cacheWiringTestPool, "base", false, w.cipherPrefixesProvider("base"))
	if err != nil {
		t.Fatalf("policyFor: %v", err)
	}
	if d := policy.Decide("alice/user/docs/dirhash/blob", 10, cache.EntryContext{Private: true}); d.Action != cache.ActionCache {
		t.Errorf("source 形态登记的容器路径应允许缓存, got %v", d.Action)
	}
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.decorate("base", raw).(*cache.CachedFS); !ok {
		t.Fatal("source 形态目标卷应被缓存装饰")
	}
}

// TestUserVolumeStore_IndexedVolumeKeepsExtraAndOwner 按名索引：加密配置下仍保留明文
// Extra（否则缓存装饰看不到 extra.cache）；跨 owner 同名 ⇒ 无法唯一归属（查不到）。
func TestUserVolumeStore_IndexedVolumeKeepsExtraAndOwner(t *testing.T) {
	t.Parallel()
	store := uservolume.New(t.TempDir(), bytes.Repeat([]byte{7}, 32))
	if err := store.Create("alice", uservolume.Volume{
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
	store.ForgetIndexedVolume("bob", "uvx")
	if _, ok := store.IndexedVolume("uvx"); !ok {
		t.Fatal("删除其它 owner 的同名卷不应移除本 owner 的索引条目")
	}
	// 跨 owner 同名 ⇒ nil 哨兵 ⇒ 查不到（无法唯一归属）。
	if err := store.Create("bob", uservolume.Volume{
		Name: "uvx", Owner: "bob", Type: "webdav", Extra: cacheWiringExtra(true),
	}); err != nil {
		t.Fatalf("Create bob: %v", err)
	}
	if _, ok := store.IndexedVolume("uvx"); ok {
		t.Fatal("跨 owner 同名用户卷无法唯一归属，应查不到")
	}
}

// TestWiring_InvisibleCacheWarnNotForExplicitDisable 密文目标卷未启用 extra.cache 时告警，
// 但显式 `enabled: false` 是用户明确选择 ⇒ 不告警（避免噪声）。
func TestWiring_InvisibleCacheWarnNotForExplicitDisable(t *testing.T) {
	t.Parallel()
	build := func(baseExtra map[string]any) string {
		t.Helper()
		var buf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
		root := t.TempDir()
		cfg := Default()
		cfg.StorageRoot = root
		cfg.Volumes = []VolumeConfig{
			{Name: "main", Root: root},
			{Name: "base", Type: "webdav", Extra: baseExtra},
			{Name: "sd", Type: volume.TypeSecretdata, Extra: map[string]any{"target": "base/alice/user/docs"}},
		}
		cfg.CachePools = []config.CachePoolConfig{{
			Name:     cacheWiringTestPool,
			Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
		}}
		w, err := buildCachePools(t.Context(), cfg, cfg.StorageRoot, log)
		if err != nil {
			t.Fatalf("buildCachePools: %v", err)
		}
		t.Cleanup(func() { _ = w.Close() })
		raw := &extFS{files: map[string]string{}}
		_ = w.decorate("base", raw)
		return buf.String()
	}
	if out := build(nil); !strings.Contains(out, "未启用 extra.cache") {
		t.Fatalf("未配置 extra.cache 的密文目标卷应告警一次，log=%q", out)
	}
	explicitOff := map[string]any{"cache": map[string]any{"enabled": false, "pool": cacheWiringTestPool}}
	if out := build(explicitOff); strings.Contains(out, "未启用 extra.cache") {
		t.Fatalf("显式 enabled:false 不应告警，log=%q", out)
	}
}

// TestWiring_AllCacheDisksUnopenableStillServes 锁定 I1 的装配面：缓存盘根全部不可打开时
// `buildCachePools` **不得**返回错误（否则 routes.go 会 panic 拒绝启动）——缓存是加速层，
// 此时降级为「池存在但无可用盘」：卷装饰器照常挂载（写路径 fail-open 直连远端），服务可启动。
func TestWiring_AllCacheDisksUnopenableStillServes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := Default()
	cfg.StorageRoot = root
	cfg.Volumes = []VolumeConfig{
		{Name: "main", Root: root},
		{Name: "ext", Type: "webdav", Extra: cacheWiringExtra(true)},
	}
	blocked := filepath.Join(t.TempDir(), "blocked")
	blocked2 := filepath.Join(t.TempDir(), "blocked2")
	for _, b := range []string{blocked, blocked2} {
		if err := os.MkdirAll(filepath.Dir(b), 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(b, []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("WriteFile(%s): %v", b, err)
		}
	}
	cfg.CachePools = []config.CachePoolConfig{{
		Name: cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{
			{Path: blocked, MaxBytes: 1 << 20},
			{Path: blocked2, MaxBytes: 1 << 20},
		},
	}}

	w, err := buildCachePools(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("全盘不可打开不得使装配失败（否则启动 panic）: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if got := w.PoolByName(cacheWiringTestPool); got == nil {
		t.Fatal("降级池仍应登记（供装饰器/统计复用）")
	}
	// 装饰器照常挂载；写入路径由池内部 ErrNoStorage fail-open，不影响业务读写。
	raw := &extFS{files: map[string]string{}}
	if _, ok := w.decorate("ext", raw).(*cache.CachedFS); !ok {
		t.Errorf("降级后卷仍应得到 CachedFS 装饰（内部 fail-open）")
	}
}

// TestWiring_LegacySpanCacheMappedTargetIsDecorated 锁定「旧 span_cache_dir 迁移」的装配效果：
// 迁移只做两件事（写目标卷 extra.cache + 声明派生池）；本用例证明这两件事合起来确实让
// 密文目标卷被 CachedFS 装饰（升级后旧配置仍被加速），而未写 extra.cache 时不会。
func TestWiring_LegacySpanCacheMappedTargetIsDecorated(t *testing.T) {
	t.Parallel()
	legacyExtra := map[string]any{"cache": map[string]any{"enabled": true, "pool": cacheWiringTestPool}}
	raw := &extFS{files: map[string]string{}}
	w := newCacheWiringFixture(t, func(cfg *Config) {
		cfg.Volumes = append(cfg.Volumes,
			VolumeConfig{Name: "base", Type: "webdav", Extra: legacyExtra},
			VolumeConfig{Name: "sd", Type: volume.TypeSecretdata, Extra: map[string]any{
				"target": "base/alice/user/docs",
			}},
			VolumeConfig{Name: "plain", Type: "webdav"},
			VolumeConfig{Name: "sd2", Type: volume.TypeSecretdata, Extra: map[string]any{
				"target": "plain/alice/user/docs",
			}},
		)
	})
	if _, ok := w.decorate("base", raw).(*cache.CachedFS); !ok {
		t.Fatalf("旧 span 配置映射出的目标卷应被 CachedFS 装饰（got %T）", w.decorate("base", raw))
	}
	if got := w.decorate("plain", raw); got != raw {
		t.Fatalf("未写 extra.cache 的目标卷不应被装饰（got %T）", got)
	}
}

// TestWiring_CloseBoundedWhenRecoverStuck 锁定 P1-7：Close 不得被卡住的后台任务无限期拖住。
//
// 用一个永久阻塞的「按卷补传」占位 goroutine 模拟无法中断的远端 IO：Close 必须在
// fixture 的 closeWait 后的限定时间内返回（而不是等它退出），并继续完成池关闭。
//
// closeWait 是**实例字段**（本用例只改自己的 fixture）：不能改包级变量——并行用例的
// Close 共享它会造成数据竞争，并让它们的 Close 在 100ms 内提前超时。
func TestWiring_CloseBoundedWhenRecoverStuck(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, nil)
	w.closeWait = 100 * time.Millisecond

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	w.recoverWG.Go(func() {
		<-release // 永久阻塞（模拟不可中断的远端 IO）
	})

	start := time.Now()
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Close 必须在限定时间内返回（实际 %v）", elapsed)
	}
}

// TestWiring_ExplicitCipherPrefixes 锁定 `extra.cache.cipher_prefixes` 的装配期校验与接线：
//   - 落在 secretdata 封印子树内 ⇒ 登记（策略据此放行非 user 桶的密文路径）；
//   - 不在封印子树内 / 卷不是密文目标 ⇒ fail-closed 拒绝启动（否则会把明文落盘）。
func TestWiring_ExplicitCipherPrefixes(t *testing.T) {
	t.Parallel()
	newCfg := func(prefixes []any, target string, cacheExtraVol string) *Config {
		cfg := Default()
		cfg.StorageRoot = t.TempDir()
		cfg.Volumes = []VolumeConfig{
			{Name: "main", Root: cfg.StorageRoot},
			{Name: "mydisk", Type: "baidupcs", Extra: map[string]any{
				"cache": map[string]any{"pool": cacheWiringTestPool, "cipher_prefixes": prefixes},
			}},
			{Name: "baidu", Type: "secretdata", Extra: map[string]any{"target": target}},
		}
		cfg.CachePools = []config.CachePoolConfig{{
			Name:     cacheWiringTestPool,
			Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
		}}
		_ = cacheExtraVol
		return cfg
	}

	// 合法：前缀 = 封印子树
	cfg := newCfg([]any{"s"}, "mydisk/s", "mydisk")
	w, err := buildCachePoolsWith(t.Context(), cfg, cfg.StorageRoot, testLogger(), nil)
	if err != nil {
		t.Fatalf("合法配置应装配成功: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if got := w.explicitCipherPrefixesProvider("mydisk")(); len(got) != 1 || got[0] != "s" {
		t.Fatalf("显式前缀应被登记: %v", got)
	}

	// 非法：前缀不在封印子树内
	bad := newCfg([]any{"other"}, "mydisk/s", "mydisk")
	if _, berr := buildCachePoolsWith(t.Context(), bad, bad.StorageRoot, testLogger(), nil); berr == nil {
		t.Fatal("前缀不在封印子树内必须 fail-closed")
	}

	// 非法：卷不是任何 secretdata 的内容目标
	bad2 := newCfg([]any{"s"}, "mydisk/s", "mydisk")
	bad2.Volumes = bad2.Volumes[:2] // 去掉 wrapper ⇒ mydisk 不再是密文目标
	if _, berr := buildCachePoolsWith(t.Context(), bad2, bad2.StorageRoot, testLogger(), nil); berr == nil {
		t.Fatal("非密文目标卷声明 cipher_prefixes 必须 fail-closed")
	}
}

// TestBuildCachePools_ReportsOrphanStateBases 锁定「无主状态产物在启动时可见」。
//
// 生产实测（2026-12-04）：`<meta/cache>/legacy-mydisk.*`、`probe-cli.awaiting_upload.json`
// 长期静默存在。运维既不知道有残留，也不知道「用同名重建池会继承旧唯一副本清单」。
// 本用例只断言**告警文案与基名**（不删文件：删除权在重建或人工）。
func TestBuildCachePools_ReportsOrphanStateBases(t *testing.T) {
	t.Parallel()
	var buf strings.Builder
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	root := t.TempDir()
	cfg := Default()
	cfg.StorageRoot = root
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: root}}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	// 造两个「历史残留」：一个完整主清单、一个只剩侧文件。
	storeDir := filepath.Join(root, "meta", cacheStateDirName)
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	for _, name := range []string{"legacy.json", "legacy.awaiting_upload.json", "orphan.awaiting_upload.json"} {
		if err := os.WriteFile(filepath.Join(storeDir, name), []byte("{}"), 0o600); err != nil {
			t.Fatalf("WriteFile(%s): %v", name, err)
		}
	}
	w, err := buildCachePools(t.Context(), cfg, cfg.StorageRoot, logger)
	if err != nil {
		t.Fatalf("buildCachePools: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })

	got := buf.String()
	for _, want := range []string{"无主缓存状态产物", "legacy", "orphan"} {
		if !strings.Contains(got, want) {
			t.Fatalf("启动日志缺少 %q:\n%s", want, got)
		}
	}
	// 已知池不得被误报为残留。
	if strings.Contains(got, cacheWiringTestPool+"\"") && strings.Contains(got, "bases") {
		// bases 列表里出现已知池名即误报（池名通常也会出现在其它日志行，故只查 bases 段）。
		for line := range strings.SplitSeq(got, "\n") {
			if strings.Contains(line, "bases=") && strings.Contains(line, cacheWiringTestPool) {
				t.Fatalf("已知池被误报为残留：%s", line)
			}
		}
	}
	// 文件仍在（只报告不删）。
	if _, serr := os.Stat(filepath.Join(storeDir, "legacy.json")); serr != nil {
		t.Fatalf("残留文件不得被自动删除：%v", serr)
	}
}

// TestBuildCachePools_RecordsDisabledPoolReason 是**接线守卫**：`markPoolDisabled` 单测不够，
// 必须验证「盘锁拿不到」这条真实路径真的写入原因（否则 UI/CLI 拿到的永远是空列表）。
//
// 用 `buildCachePoolsWith` 的 locker 注入点（生产传 nil 走 flock），避免依赖跨平台文件锁。
func TestBuildCachePools_RecordsDisabledPoolReason(t *testing.T) {
	t.Parallel()
	var buf strings.Builder
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	root := t.TempDir()
	cfg := Default()
	cfg.StorageRoot = root
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: root}}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     "locked-pool",
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	// 注入「加锁总是失败」（模拟另一个 sproxy 进程占着同一缓存盘）。
	locker := func(*os.File) error { return filelock.ErrBusy }
	w, err := buildCachePoolsWith(t.Context(), cfg, cfg.StorageRoot, logger, locker)
	if err != nil {
		t.Fatalf("buildCachePoolsWith 不得因单池禁盘而失败：%v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	list := w.DisabledPoolList()
	if len(list) != 1 || list[0].Name != "locked-pool" {
		t.Fatalf("被禁用的池必须记录：%+v（日志：%s）", list, buf.String())
	}
	if !strings.Contains(list[0].Reason, "缓存盘加锁失败") {
		t.Fatalf("原因应说明加锁失败：%q", list[0].Reason)
	}
	// 成功装配的池不得出现在 disabled 里（避免误报）。
	if _, ok := w.pools["locked-pool"]; ok {
		t.Fatal("加锁失败的池不应有运行时实例")
	}
}
