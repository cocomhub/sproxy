// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// secret_cache_pool.go 是 secretdata 卷旧磁盘缓存配置（`span_cache_dir` / `span_cache_bytes`）
// 到**共享缓存池**的迁移映射 + 窗口缓存池选取（设计
// docs/designs/2026-11-27-remote-cache-volume.md §13 的 S4 迁移条目）。
//
// 背景：secretdata 曾有两套自有磁盘缓存（块密文跨度 `span_disk_cache.go` + 窗口落盘
// `stage_downloader.go` 的磁盘部分），2026-11-27 收敛到 `pkg/volume/cache` 的 Part 条目
// （自有磁盘实现已删除）。为保证**升级后旧配置仍被加速**（e2e 锁定），装配期把旧键翻译为：
//
//   - 一条**专用池** `legacy-<密文目标卷>`：单盘 = `span_cache_dir`，盘预算 =
//     `span_cache_bytes`（缺省 512MiB，与已删除实现的缺省值一致）；
//   - 给**密文目标卷**写 `extra.cache{enabled:true, pool:<池名>}`（缓存装饰器只作用于承载
//     真实字节的卷；wrapper 卷自身的 `extra.cache` 不生效，故不写在 wrapper 上）。
//
// 迁移边界：
//   - 仅在**内存配置**上翻译（与 `pkg/server/enclosure` 的 nested 翻译同口径）：不写回
//     持久化配置、不影响回显；重复调用幂等。
//   - 目标卷已显式声明 `extra.cache` ⇒ 新配置优先，旧键忽略并告警（不静默覆盖）。
//   - 整卷目标（`target: "<卷>"`）**不自动放行**（与 `pkg/server` 的密文放行裁决一致）：
//     旧键无法证明整卷密文专用，需要用户对目标卷显式 `extra.cache.persist_private`。
//   - 旧缓存目录**不自动删除/迁移**（旧格式 `blk-<sha256>` 与池条目身份不同）；池在启动
//     重建时只登记可解析条目，其余留给运维清空（目录本身可继续作为新池的盘）。

package main

import (
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/units/sizex"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

const (
	// legacyCachePoolPrefix 是旧配置派生池的前缀（池名同时是状态库文件名 ⇒ 用合法段名）。
	legacyCachePoolPrefix = "legacy-"
	// legacySpanCacheDefaultBytes 是旧 `span_cache_bytes` 缺省预算（与已删除实现同值）。
	legacySpanCacheDefaultBytes = 512 << 20
	// defaultCachePoolName 是「未显式指定池时回落」的约定池名（设计「未配置则用默认池」）。
	defaultCachePoolName = "default"
)

// secretdataCachePoolResolver 是装配层注入的「按名取池」句柄（nil = 缓存未启用）。
//
// 为什么用持有者而不是直接传参：secretdata 后端由 `registry.NewBackend` 工厂构造，签名只
// 有 `(ctx, volume.Volume)`；池在 `RegisterRoutes` 内建好、卷补装发生在其后。与
// `secretDataSet` 同一先例（装配期注入、运行期只读；测试注册独立类型不受影响）。
var secretdataCachePoolResolver atomic.Pointer[func(string) *cache.Pool]

// setSecretdataCachePoolResolver 注入按名取池的解析器（装配层调用；nil 清除）。
func setSecretdataCachePoolResolver(fn func(string) *cache.Pool) {
	if fn == nil {
		secretdataCachePoolResolver.Store(nil)
		return
	}
	secretdataCachePoolResolver.Store(&fn)
}

// migrateLegacySpanCache 把配置里的 secretdata 旧磁盘缓存键翻译成缓存池 + 目标卷 extra.cache。
//
// 返回是否发生了翻译（供日志/测试断言）。纯内存翻译（幂等）。
func migrateLegacySpanCache(cfg *config.Config, log *slog.Logger) bool {
	if cfg == nil {
		return false
	}
	if log == nil {
		log = slog.Default()
	}
	translated := false
	for i := range cfg.Volumes {
		if migrateLegacyVolume(cfg, &cfg.Volumes[i], log) {
			translated = true
		}
	}
	return translated
}

// migrateLegacyVolume 翻译单个卷声明（非 secretdata/无旧键/不可映射 ⇒ false）。
func migrateLegacyVolume(cfg *config.Config, sd *config.VolumeConfig, log *slog.Logger) bool {
	if sd.Type != volume.TypeSecretdata {
		return false
	}
	dir, _ := sd.Extra["span_cache_dir"].(string)
	dir = strings.TrimSpace(dir)
	if dir == "" {
		if _, hasBytes := legacySpanCacheBytes(sd.Extra); hasBytes {
			log.Warn("secretdata 卷配置了 span_cache_bytes 但缺少 span_cache_dir（无法推断落点）："+
				"旧键已废除、本次忽略；请改用 cache_pools + 目标卷 extra.cache", "volume", sd.Name)
		}
		return false
	}
	base, prefix, whole, ok := server.SecretdataCipherTarget(volume.Volume{Name: sd.Name, Type: sd.Type, Extra: sd.Extra})
	if !ok {
		log.Warn("secretdata 卷的 span_cache_dir 无法映射：内容目标不是可识别的卷声明（local/空）。"+
			"旧键已废除，请改用 cache_pools + extra.cache", "volume", sd.Name)
		return false
	}
	if whole {
		log.Warn("secretdata 卷的旧 span_cache_dir 指向整卷密文目标，安全默认不自动开启缓存："+
			"如需缓存请对目标卷显式 extra.cache.persist_private: true", "volume", sd.Name, "target", base)
		return false
	}
	if !applyLegacyCacheExtra(cfg, base) {
		log.Warn("secretdata 卷的旧 span_cache_dir 已忽略：目标卷已有显式 extra.cache（新配置优先）",
			"volume", sd.Name, "target", base)
		return false
	}
	abs, aerr := filepath.Abs(dir)
	if aerr != nil {
		log.Warn("secretdata 旧缓存目录无法解析为绝对路径，本次不映射", "volume", sd.Name, "dir", dir, "error", aerr)
		return false
	}
	budget, okBytes := legacySpanCacheBytes(sd.Extra)
	if !okBytes {
		budget = legacySpanCacheDefaultBytes
	}
	poolName := legacyCachePoolPrefix + base
	addLegacyPoolStorage(cfg, poolName, abs, budget)
	log.Info("secretdata 旧磁盘缓存配置已映射到缓存池（span_cache_dir → cache_pools + 目标卷 extra.cache）",
		"volume", sd.Name, "target", base, "prefix", prefix, "pool", poolName, "dir", abs)
	return true
}

// legacySpanCacheBytes 解析旧 `span_cache_bytes`（"512MiB" 或纯数字字节）；无值/非法 ⇒ false。
func legacySpanCacheBytes(extra map[string]any) (int64, bool) {
	if extra == nil {
		return 0, false
	}
	raw, ok := extra["span_cache_bytes"]
	if !ok || raw == nil {
		return 0, false
	}
	switch n := raw.(type) {
	case string:
		var b sizex.ByteSize
		if err := b.UnmarshalText([]byte(n)); err == nil && b > 0 {
			return int64(b), true
		}
	case float64:
		if n > 0 {
			return int64(n), true
		}
	case int64:
		if n > 0 {
			return n, true
		}
	case int:
		if n > 0 {
			return int64(n), true
		}
	}
	return 0, false
}

// addLegacyPoolStorage 把旧缓存目录登记为派生池的一块盘（池不存在则创建；同目录去重）。
func addLegacyPoolStorage(cfg *config.Config, poolName, dir string, budget int64) {
	for i := range cfg.CachePools {
		p := &cfg.CachePools[i]
		if p.Name != poolName {
			continue
		}
		for _, st := range p.Storages {
			if filepath.Clean(st.Path) == dir {
				return
			}
		}
		p.Storages = append(p.Storages, config.CacheStorageConfig{Path: dir, MaxBytes: sizex.ByteSize(budget)})
		return
	}
	cfg.CachePools = append(cfg.CachePools, config.CachePoolConfig{
		Name:     poolName,
		Storages: []config.CacheStorageConfig{{Path: dir, MaxBytes: sizex.ByteSize(budget)}},
		// 单条目上限沿用旧行为（整块 ≤ 512MiB）：窗口条目实际远小于此，上限只作护栏。
		MaxEntryBytes: sizex.ByteSize(legacySpanCacheDefaultBytes),
	})
}

// applyLegacyCacheExtra 给密文目标卷写入 `extra.cache{enabled:true,pool:<派生池>}`；
// 目标卷已显式声明 extra.cache 时不动并返回 false（新配置优先）。
//
// 幂等例外：若既有 extra.cache 的池**正是本迁移派生的**（多个 secretdata 卷共用同一密文
// 目标卷时，先处理者已写入），视为本迁移自己的声明 ⇒ 返回 true（同池追加盘位）。
func applyLegacyCacheExtra(cfg *config.Config, target string) bool {
	want := legacyCachePoolPrefix + target
	for i := range cfg.Volumes {
		tv := &cfg.Volumes[i]
		if tv.Name != target {
			continue
		}
		if ex, explicit, _ := (config.VolumeConfig{Name: tv.Name, Extra: tv.Extra}).CacheExtra(); explicit {
			return ex.Pool == want
		}
		if tv.Extra == nil {
			tv.Extra = map[string]any{}
		}
		tv.Extra["cache"] = map[string]any{"enabled": true, "pool": want}
		return true
	}
	return false
}

// legacyWindowPoolName 返回某个 secretdata 卷应使用的窗口缓存池名（"" = 不单独缓存）。
//
// 判定（全部只看**声明事实**，不沿装饰链下探——避免 R22 门禁禁止的内部视图逃逸）：
//   - 卷不是 config 声明的 secretdata 卷 / 内容目标不可解析 / 整卷目标 ⇒ ""；
//   - 密文目标卷已显式声明 `extra.cache`（含本迁移写入的映射）⇒ ""：加速由目标卷的
//     CachedFS 承担（其 `OpenRangeRead` 自管对齐窗口），本层再缓存会按两套窗口粒度重复落盘；
//   - 配了旧 `span_cache_dir` ⇒ 迁移派生池 `legacy-<目标卷>`；
//   - 否则 ⇒ 约定池 `default`（存在才生效；设计「未配置则用默认池」）。
func legacyWindowPoolName(cfg *config.Config, sdName string) string {
	if cfg == nil {
		return ""
	}
	for i := range cfg.Volumes {
		v := &cfg.Volumes[i]
		if v.Name != sdName || v.Type != volume.TypeSecretdata {
			continue
		}
		base, _, whole, ok := server.SecretdataCipherTarget(volume.Volume{Name: v.Name, Type: v.Type, Extra: v.Extra})
		if !ok || whole {
			return ""
		}
		if tv, found := cfgVolumeByName(cfg, base); found {
			if _, explicit, _ := (config.VolumeConfig{Name: tv.Name, Extra: tv.Extra}).CacheExtra(); explicit {
				return ""
			}
		}
		if dir, _ := v.Extra["span_cache_dir"].(string); strings.TrimSpace(dir) != "" {
			return legacyCachePoolPrefix + base
		}
		return defaultCachePoolName
	}
	return ""
}

// cfgVolumeByName 按名查找配置声明卷。
func cfgVolumeByName(cfg *config.Config, name string) (*config.VolumeConfig, bool) {
	for i := range cfg.Volumes {
		if cfg.Volumes[i].Name == name {
			return &cfg.Volumes[i], true
		}
	}
	return nil, false
}

// secretdataWindowPool 按卷名取得装配层注入的窗口缓存池（nil = 不缓存/未装配）。
//
// 决策在装配层（`legacyWindowPoolName` + 池装配），本函数只做「按名取池」——工厂签名
// 只有 `(ctx, volume.Volume)`，池在 `RegisterRoutes` 内建好、卷补装发生在其后。
func secretdataWindowPool(v volume.Volume) *cache.Pool {
	holder := secretdataCachePoolResolver.Load()
	if holder == nil {
		return nil
	}
	return (*holder)(v.Name)
}

// secretdataPoolResolverFor 构造「secretdata 卷名 → 窗口缓存池」的解析器（装配层注入）。
//
// 池已由 `server.RegisterRoutes` 装配完毕（Open → Rebuild → 淘汰 worker）；后端工厂/封装
// wrapper 在其后的**卷补装**期按名取池。决策见 `legacyWindowPoolName`。
func secretdataPoolResolverFor(cfg *config.Config, h *server.Handlers) func(string) *cache.Pool {
	return func(sdName string) *cache.Pool {
		poolName := legacyWindowPoolName(cfg, sdName)
		if poolName == "" {
			return nil
		}
		return h.CachePool(poolName)
	}
}
