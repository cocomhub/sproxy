// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// secret_cache_pool_test.go —— 旧 span_cache_dir/span_cache_bytes → 缓存池迁移映射的行为锁定
// （任务 16；设计 §13 S4「升级后旧配置仍被加速」）。

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/volume"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

// legacyTestConfig 构造「密文目标卷 + secretdata 卷（旧 span 键）」的最小配置。
func legacyTestConfig(t *testing.T, spanDir string) *config.Config {
	t.Helper()
	return &config.Config{
		StorageRoot: t.TempDir(),
		Volumes: []config.VolumeConfig{
			{Name: "main", Type: volume.TypeLocal, Root: t.TempDir()},
			{Name: "store", Type: "baidupcs", Extra: map[string]any{"binary_path": "/bin/fake"}},
			{Name: "sd", Type: volume.TypeSecretdata, Extra: map[string]any{
				"target":         "store/alice/user/docs",
				"secret_url":     "secrets://keys/k",
				"span_cache_dir": spanDir,
			}},
		},
	}
}

// TestMigrateLegacySpanCache_MapsToDedicatedPoolAndTarget 旧 span 键 ⇒ 专用池 + 目标卷
// extra.cache（升级后仍被加速的关键装配事实）。
func TestMigrateLegacySpanCache_MapsToDedicatedPoolAndTarget(t *testing.T) {
	t.Parallel()
	spanDir := t.TempDir()
	cfg := legacyTestConfig(t, spanDir)
	cfg.Volumes[2].Extra["span_cache_bytes"] = "256MiB"

	if !migrateLegacySpanCache(cfg, discardLogger()) {
		t.Fatal("应发生翻译")
	}
	pool, ok := cfg.CachePoolByName("legacy-store")
	if !ok {
		t.Fatalf("未创建派生池 legacy-store：%+v", cfg.CachePools)
	}
	if len(pool.Storages) != 1 || filepath.Clean(pool.Storages[0].Path) != filepath.Clean(spanDir) {
		t.Fatalf("派生池盘位不符：%+v", pool.Storages)
	}
	if got, want := int64(pool.Storages[0].MaxBytes), int64(256<<20); got != want {
		t.Fatalf("盘预算=%d want=%d", got, want)
	}
	ex, explicit, err := (config.VolumeConfig{Name: "store", Extra: cfg.Volumes[1].Extra}).CacheExtra()
	if err != nil || !explicit {
		t.Fatalf("目标卷应被写入 extra.cache（err=%v explicit=%v）", err, explicit)
	}
	if ex.Pool != "legacy-store" || !ex.Enabled {
		t.Fatalf("目标卷缓存声明不符：%+v", ex)
	}

	// 幂等：重复翻译不产生重复池/盘。
	before := len(cfg.CachePools)
	migrateLegacySpanCache(cfg, discardLogger())
	if len(cfg.CachePools) != before {
		t.Fatalf("重复翻译凭空增池：%d → %d", before, len(cfg.CachePools))
	}
	if again, _ := cfg.CachePoolByName("legacy-store"); len(again.Storages) != 1 {
		t.Fatalf("重复翻译后盘位数=%d want=1", len(again.Storages))
	}
}

// TestMigrateLegacySpanCache_WholeVolumeIsNotAutoEnabled 整卷密文目标不自动放行（安全默认）。
func TestMigrateLegacySpanCache_WholeVolumeIsNotAutoEnabled(t *testing.T) {
	t.Parallel()
	cfg := legacyTestConfig(t, t.TempDir())
	cfg.Volumes[2].Extra["target"] = "store"
	if migrateLegacySpanCache(cfg, discardLogger()) {
		t.Fatal("整卷目标不应自动开启缓存")
	}
	if len(cfg.CachePools) != 0 {
		t.Fatalf("不应创建派生池：%+v", cfg.CachePools)
	}
	if _, explicit, _ := (config.VolumeConfig{Name: "store", Extra: cfg.Volumes[1].Extra}).CacheExtra(); explicit {
		t.Fatal("整卷目标不应被写入 extra.cache")
	}
}

// TestMigrateLegacySpanCache_ExplicitCacheWins 目标卷已有显式 extra.cache ⇒ 旧键忽略。
func TestMigrateLegacySpanCache_ExplicitCacheWins(t *testing.T) {
	t.Parallel()
	cfg := legacyTestConfig(t, t.TempDir())
	cfg.Volumes[1].Extra["cache"] = map[string]any{"enabled": true, "pool": "mypool"}
	cfg.CachePools = []config.CachePoolConfig{{
		Name:     "mypool",
		Storages: []config.CacheStorageConfig{{Path: t.TempDir()}},
	}}
	if migrateLegacySpanCache(cfg, discardLogger()) {
		t.Fatal("显式缓存配置优先，不应翻译旧键")
	}
	if _, ok := cfg.CachePoolByName("legacy-store"); ok {
		t.Fatal("不应创建派生池")
	}
}

// TestMigrateLegacySpanCache_SharedTargetAppendsStorage 多个 secretdata 卷共用同一目标卷
// ⇒ 同一派生池追加盘位（不互相覆盖）。
func TestMigrateLegacySpanCache_SharedTargetAppendsStorage(t *testing.T) {
	t.Parallel()
	cfg := legacyTestConfig(t, t.TempDir())
	sd2 := config.VolumeConfig{Name: "sd2", Type: volume.TypeSecretdata, Extra: map[string]any{
		"target":         "store/alice/user/videos",
		"secret_url":     "secrets://keys/k2",
		"span_cache_dir": t.TempDir(),
	}}
	cfg.Volumes = append(cfg.Volumes, sd2)

	if !migrateLegacySpanCache(cfg, discardLogger()) {
		t.Fatal("应发生翻译")
	}
	pool, ok := cfg.CachePoolByName("legacy-store")
	if !ok {
		t.Fatal("缺少派生池")
	}
	if len(pool.Storages) != 2 {
		t.Fatalf("共用目标卷应合并为同一池两块盘，实际 %d", len(pool.Storages))
	}
}

// TestMigrateLegacySpanCache_BytesWithoutDirIsIgnored span_cache_bytes 孤立 ⇒ 不翻译、无池。
func TestMigrateLegacySpanCache_BytesWithoutDirIsIgnored(t *testing.T) {
	t.Parallel()
	cfg := legacyTestConfig(t, "")
	cfg.Volumes[2].Extra["span_cache_bytes"] = 1 << 30
	if migrateLegacySpanCache(cfg, discardLogger()) {
		t.Fatal("缺少目录时不应翻译")
	}
	if len(cfg.CachePools) != 0 {
		t.Fatalf("不应创建池：%+v", cfg.CachePools)
	}
}

// TestLegacyWindowPoolName_Resolution 窗口池决策：旧键 ⇒ 派生池；无键 ⇒ default；
// 密文目标卷已声明 extra.cache ⇒ ""（由目标卷缓存承担，避免双份落盘）；整卷/非 secretdata ⇒ ""。
func TestLegacyWindowPoolName_Resolution(t *testing.T) {
	t.Parallel()
	legacy := legacyTestConfig(t, "/tmp/span-legacy")
	if got := legacyWindowPoolName(legacy, "sd"); got != "legacy-store" {
		t.Fatalf("旧 span 键应解析到派生池，got %q", got)
	}

	plain := legacyTestConfig(t, "")
	if got := legacyWindowPoolName(plain, "sd"); got != "default" {
		t.Fatalf("未配置旧键应回落 default 池，got %q", got)
	}

	// 目标卷显式 extra.cache ⇒ 由目标卷缓存承担窗口加速。
	withTarget := legacyTestConfig(t, "/tmp/span-legacy")
	withTarget.Volumes[1].Extra["cache"] = map[string]any{"enabled": true, "pool": "p"}
	if got := legacyWindowPoolName(withTarget, "sd"); got != "" {
		t.Fatalf("目标卷已开缓存时不应再单独缓存，got %q", got)
	}

	// 整卷目标 ⇒ 不缓存。
	whole := legacyTestConfig(t, "/tmp/span-legacy")
	whole.Volumes[2].Extra["target"] = "store"
	if got := legacyWindowPoolName(whole, "sd"); got != "" {
		t.Fatalf("整卷目标不应单独缓存，got %q", got)
	}

	// 非 secretdata 卷 ⇒ 不缓存。
	if got := legacyWindowPoolName(legacy, "store"); got != "" {
		t.Fatalf("非 secretdata 卷不应解析窗口池，got %q", got)
	}
}

// TestSecretdataWindowPool_NilResolverIsZeroRegression 未装配解析器 ⇒ nil（零回归）。
func TestSecretdataWindowPool_NilResolverIsZeroRegression(t *testing.T) {
	t.Parallel()
	v := volume.Volume{Name: "sd", Type: volume.TypeSecretdata}
	if p := secretdataWindowPool(v); p != nil {
		t.Fatal("解析器未装时不应有池（全局为 nil 的默认状态）")
	}
}

// _ 编译期断言：测试用到 server 包的导出解析（保持 import 稳定）。
var _ = server.SecretdataCipherTarget
