// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volume_cache_staging_test.go 钉住任务 15 的装配接线：本卷开启缓存 ⇒ 把该池的
// staging 提供者注入到**最内层实现**（经 `sync.Innermost` 下探），未开缓存 ⇒ 不注入。

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/volumecache"

	"github.com/cocomhub/sproxy/pkg/server/config"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// stagingSettableFS 是既实现 sync.FS 又实现 StagingProviderSettable 的测试后端
// （模拟 baidupcs 的 StorageFS 注入点）。
type stagingSettableFS struct {
	*extFS
	volume string
	sp     syncpkg.StagingProvider
}

func (f *stagingSettableFS) SetStagingProvider(volume string, sp syncpkg.StagingProvider) {
	f.volume = volume
	f.sp = sp
}

var _ syncpkg.StagingProviderSettable = (*stagingSettableFS)(nil)

// stagingSettableBackend 是以 stagingSettableFS 为数据面的外部后端替身。
type stagingSettableBackend struct{ fs syncpkg.FS }

func (b *stagingSettableBackend) FS() syncpkg.FS { return b.fs }
func (b *stagingSettableBackend) Close() error   { return nil }

// registerStagingSettableBackend 注册一个返回 stagingSettableFS 的外部卷类型，返回该 FS
// 句柄供断言（每次调用独立类型名，避免并发重复注册 panic）。
func registerStagingSettableBackend(t *testing.T, fs *stagingSettableFS) string {
	t.Helper()
	typ := fmt.Sprintf("cachestage-%d", time.Now().UnixNano())
	registry.RegisterBackend(typ, func(_ context.Context, _ volume.Volume) (registry.ExternalBackend, error) {
		return &stagingSettableBackend{fs: fs}, nil
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })
	return typ
}

// TestWiring_InjectsStagingProviderIntoInnermost 锁定：开缓存的卷把该池的 provider 注入
// 到最内层实现（含容量/可信/缓存装饰链之上仍能下探到它）。
func TestWiring_InjectsStagingProviderIntoInnermost(t *testing.T) {
	// sproxy:serial: 进程级 FS 装饰器（capacity.SetFSDecorator）是全局状态，本用例验证
	// 真实装配路径（assembleVolumes 内部应用装饰器），无法与其他用例并行。
	fs := &stagingSettableFS{extFS: &extFS{files: map[string]string{}}}
	typ := registerStagingSettableBackend(t, fs)

	root := t.TempDir()
	cfg := config.Default()
	cfg.StorageRoot = root
	cfg.Volumes = []config.VolumeConfig{
		{Name: "main", Root: root},
		{Name: "ext", Type: typ, DirectLink: true, Extra: cacheWiringExtra(false)},
	}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	w, err := volumecache.Build(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("volumecache.Build: %v", err)
	}
	t.Cleanup(func() {
		capacity.SetFSDecorator(nil)
		_ = w.Close()
	})
	w.Install()
	vs, err := assembleVolumes(cfg, testLogger())
	if err != nil {
		t.Fatalf("assembleVolumes: %v", err)
	}
	t.Cleanup(func() { _ = vs.Close() })
	w.BindVolumeSet(vs)

	if fs.sp == nil {
		t.Fatal("开缓存的卷必须被注入 staging 提供者（中间态收敛）")
	}
	if fs.volume != "ext" {
		t.Fatalf("注入的卷名 = %q，want ext", fs.volume)
	}
	// 注入的提供者确能分配路径（同一池实例；恒成功）。
	p, perr := fs.sp.StagingPath(t.Context(), syncpkg.StagingRef{Owner: "o", Volume: "ext", Path: "o/user/a"})
	if perr != nil {
		t.Fatalf("注入的 provider 必须可用: %v", perr)
	}
	if p == "" {
		t.Fatal("provider 必须返回非空路径")
	}
}

// TestWiring_StagingNotInjectedWithoutCache 锁定零退化：未声明 extra.cache 的卷不被注入
// （维持各自既有本地临时目录行为）。
func TestWiring_StagingNotInjectedWithoutCache(t *testing.T) {
	// sproxy:serial: 进程级 FS 装饰器是全局状态，走真实装配路径。
	fs := &stagingSettableFS{extFS: &extFS{files: map[string]string{}}}
	typ := registerStagingSettableBackend(t, fs)

	root := t.TempDir()
	cfg := config.Default()
	cfg.StorageRoot = root
	cfg.Volumes = []config.VolumeConfig{
		{Name: "main", Root: root},
		{Name: "ext", Type: typ, DirectLink: true}, // 无 extra.cache
	}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     cacheWiringTestPool,
		Storages: []config.CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 20}},
	}}
	w, err := volumecache.Build(t.Context(), cfg, cfg.StorageRoot, testLogger())
	if err != nil {
		t.Fatalf("volumecache.Build: %v", err)
	}
	t.Cleanup(func() {
		capacity.SetFSDecorator(nil)
		_ = w.Close()
	})
	w.Install()
	vs, err := assembleVolumes(cfg, testLogger())
	if err != nil {
		t.Fatalf("assembleVolumes: %v", err)
	}
	t.Cleanup(func() { _ = vs.Close() })
	w.BindVolumeSet(vs)

	if fs.sp != nil {
		t.Fatal("未开缓存的卷不得被注入 staging 提供者（零退化）")
	}
}
