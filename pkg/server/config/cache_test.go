// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache_test.go 覆盖远程卷本地缓存（cache_pools 静态段 + 卷级 extra.cache）的默认值、
// 校验与到 cache.Config / cache.PolicyConfig 的转换
// （设计 docs/designs/2026-11-27-remote-cache-volume.md §5）。
package config

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// cacheTestCfg 构造可校验基线：独立 storage_root（volumes 交给 Validate 合成单默认卷）。
func cacheTestCfg(t *testing.T) *Config {
	t.Helper()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = nil
	return cfg
}

// cacheTestPool 返回指向全新临时目录的合法单盘池（固定容量 1 GiB + 1 MiB 预留）。
func cacheTestPool(t *testing.T, name string) CachePoolConfig {
	t.Helper()
	return CachePoolConfig{
		Name:       name,
		Storages:   []CacheStorageConfig{{Path: t.TempDir(), MaxBytes: 1 << 30}},
		Watermark:  0.9,
		ReserveMin: 1 << 20,
	}
}

func TestCachePools_DefaultsAndValidation(t *testing.T) {
	t.Parallel()
	cfg := Default()
	if len(cfg.CachePools) != 0 {
		t.Fatal("no pools by default")
	}
	bad := Default()
	bad.CachePools = []CachePoolConfig{{Name: "p", Storages: []CacheStorageConfig{{Path: "relative"}}}}
	if err := bad.Validate(); err == nil {
		t.Fatal("relative path must be rejected")
	}
}

// TestCachePools_SetDefaults 钉住池级缺省值：watermark 0.9 / default_action cache /
// ttl_verify 24h；verify_budget 0 表示「按条目数自动」，不被归一改写成非零。
func TestCachePools_SetDefaults(t *testing.T) {
	t.Parallel()
	cfg := cacheTestCfg(t)
	p := cacheTestPool(t, "p1")
	p.Watermark = 0
	p.DefaultAction = ""
	p.TTLVerify = 0
	cfg.CachePools = []CachePoolConfig{p}
	cfg.SetDefaults()
	got := cfg.CachePools[0]
	if got.Watermark != 0.9 {
		t.Fatalf("watermark 缺省应为 0.9, got %v", got.Watermark)
	}
	if got.DefaultAction != "cache" {
		t.Fatalf("default_action 缺省应为 cache, got %q", got.DefaultAction)
	}
	if got.TTLVerify != 24*time.Hour {
		t.Fatalf("ttl_verify 缺省应为 24h, got %v", got.TTLVerify)
	}
	if got.VerifyBudget != 0 {
		t.Fatalf("verify_budget 缺省应保持 0（= 自动）, got %d", got.VerifyBudget)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("归一后的缺省池应通过 Validate: %v", err)
	}
}

// TestCachePools_Rejects 覆盖池级全部拒绝分支（错误面经 Validate 的调用链给出）。
func TestCachePools_Rejects(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(t *testing.T, c *Config)
		want   string
	}{
		{"空池名", func(_ *testing.T, c *Config) { c.CachePools[0].Name = "" }, "name"},
		{"非法池名（含路径分隔符）", func(_ *testing.T, c *Config) { c.CachePools[0].Name = "a/b" }, "name"},
		{"重复池名", func(t *testing.T, c *Config) {
			t.Helper()
			c.CachePools = append(c.CachePools, cacheTestPool(t, "p1"))
		}, "重复"},
		{"未配置 storages", func(_ *testing.T, c *Config) { c.CachePools[0].Storages = nil }, "storages"},
		{"空 path", func(_ *testing.T, c *Config) { c.CachePools[0].Storages[0].Path = " " }, "path"},
		{"相对 path", func(_ *testing.T, c *Config) { c.CachePools[0].Storages[0].Path = "relative" }, "绝对路径"},
		{"path 是普通文件", func(t *testing.T, c *Config) {
			t.Helper()
			f := filepath.Join(t.TempDir(), "not-a-dir")
			if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
				t.Fatalf("写文件: %v", err)
			}
			c.CachePools[0].Storages[0].Path = f
		}, "不是目录"},
		{"path 与 storage_root 重叠", func(_ *testing.T, c *Config) {
			c.CachePools[0].Storages[0].Path = filepath.Join(c.StorageRoot, "cache")
		}, "重叠"},
		{"path 包含 storage_root", func(_ *testing.T, c *Config) {
			c.CachePools[0].Storages[0].Path = filepath.Dir(filepath.Clean(c.StorageRoot))
		}, "重叠"},
		{"path 与卷根重叠", func(t *testing.T, c *Config) {
			t.Helper()
			volRoot := t.TempDir()
			c.Volumes = []VolumeConfig{{Name: "v1", Root: volRoot}}
			c.CachePools[0].Storages[0].Path = filepath.Join(volRoot, "cache")
		}, "重叠"},
		{"同池重复盘路径", func(_ *testing.T, c *Config) {
			c.CachePools[0].Storages = append(c.CachePools[0].Storages, c.CachePools[0].Storages[0])
		}, "重复"},
		{"跨池重复盘路径", func(_ *testing.T, c *Config) {
			dup := cacheTestPool(t, "p2")
			dup.Storages[0].Path = c.CachePools[0].Storages[0].Path
			c.CachePools = append(c.CachePools, dup)
		}, "重复"},
		{"嵌套盘路径（一池盘在另一池盘之内）", func(_ *testing.T, c *Config) {
			outer := c.CachePools[0].Storages[0].Path
			p2 := cacheTestPool(t, "p2")
			p2.Storages[0].Path = filepath.Join(outer, "nested")
			c.CachePools = append(c.CachePools, p2)
		}, "重复"},
		{"watermark=0.0 之外的负值", func(_ *testing.T, c *Config) { c.CachePools[0].Watermark = -0.1 }, "watermark="},
		{"watermark=1.0", func(_ *testing.T, c *Config) { c.CachePools[0].Watermark = 1 }, "watermark="},
		{"watermark>1", func(_ *testing.T, c *Config) { c.CachePools[0].Watermark = 1.5 }, "watermark="},
		// NaN/Inf 用动态盘隔离（无固定盘 ⇒ 不进入 reserve 水位比较），确保拒绝只来自
		// watermark 自身的 NaN/Inf 判定，而不是浮点转 int64 的副作用。
		{"watermark=NaN", func(_ *testing.T, c *Config) {
			c.CachePools[0].Storages[0].MaxBytes = 0
			c.CachePools[0].Watermark = math.NaN()
		}, "watermark="},
		{"watermark=+Inf", func(_ *testing.T, c *Config) {
			c.CachePools[0].Storages[0].MaxBytes = 0
			c.CachePools[0].Watermark = math.Inf(1)
		}, "watermark="},
		{"default_action 非法", func(_ *testing.T, c *Config) { c.CachePools[0].DefaultAction = "bogus" }, "default_action"},
		{"reserve_min 超过水位容量", func(_ *testing.T, c *Config) { c.CachePools[0].ReserveMin = 1 << 30 }, "reserve_min"},
		{"reserve_min 恰等于 floor(max_bytes×watermark)（边界为 0 目标）", func(_ *testing.T, c *Config) {
			c.CachePools[0].Storages[0].MaxBytes = 2 << 30 // 2 GiB
			c.CachePools[0].Watermark = 0.5                // 水位容量恰为 1 GiB
			c.CachePools[0].ReserveMin = 1 << 30
		}, "reserve_min"},
		{"reserve_min 小于水位容量（合法边界）", func(_ *testing.T, c *Config) {
			c.CachePools[0].Storages[0].MaxBytes = 2 << 30
			c.CachePools[0].Watermark = 0.5
			c.CachePools[0].ReserveMin = (1 << 30) - 1
		}, ""},
		{"reserve_min 为负", func(_ *testing.T, c *Config) { c.CachePools[0].ReserveMin = -1 }, "reserve_min"},
		{"池 max_bytes 为负", func(_ *testing.T, c *Config) { c.CachePools[0].MaxBytes = -1 }, "max_bytes"},
		{"盘 max_bytes 为负", func(_ *testing.T, c *Config) { c.CachePools[0].Storages[0].MaxBytes = -1 }, "max_bytes"},
		{"max_entry_bytes 为负", func(_ *testing.T, c *Config) { c.CachePools[0].MaxEntryBytes = -1 }, "max_entry_bytes"},
		{"ttl_verify 为负", func(_ *testing.T, c *Config) { c.CachePools[0].TTLVerify = -time.Second }, "ttl_verify"},
		{"verify_budget 为负", func(_ *testing.T, c *Config) { c.CachePools[0].VerifyBudget = -1 }, "verify_budget"},
		{"规则正则不可编译", func(_ *testing.T, c *Config) {
			c.CachePools[0].Policy = []CachePolicyConfig{{Match: `(`, Action: "cache"}}
		}, "正则"},
		{"规则动作非法", func(_ *testing.T, c *Config) {
			c.CachePools[0].Policy = []CachePolicyConfig{{Match: `\.mp4$`, Action: "cach"}}
		}, "动作"},
		{"规则粒度非法", func(_ *testing.T, c *Config) {
			c.CachePools[0].Policy = []CachePolicyConfig{{Match: `\.mp4$`, Part: "chunk"}}
		}, "粒度"},
		{"规则 ttl 为负", func(_ *testing.T, c *Config) {
			c.CachePools[0].Policy = []CachePolicyConfig{{Match: `\.mp4$`, TTL: -time.Second}}
		}, "ttl"},
		{"规则体积区间倒置", func(_ *testing.T, c *Config) {
			c.CachePools[0].Policy = []CachePolicyConfig{{Match: `\.mp4$`, MinBytes: 2 << 20, MaxBytes: 1 << 20}}
		}, "体积区间"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := cacheTestCfg(t)
			cfg.CachePools = []CachePoolConfig{cacheTestPool(t, "p1")}
			tc.mutate(t, cfg)
			err := cfg.Validate()
			if tc.want == "" { // 对照：边界内的合法值必须通过
				if err != nil {
					t.Fatalf("应通过（合法边界）, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("应被拒绝，got nil（want 含 %q）", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误应含 %q, got %v", tc.want, err)
			}
		})
	}
}

// TestCachePools_ValidConfigurations 覆盖合法形态：缺省动作、可创建的多级路径、动态盘
// （max_bytes=0）不受 reserve/watermark 约束、合法的用户规则。
func TestCachePools_ValidConfigurations(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		build func(t *testing.T) []CachePoolConfig
	}{
		{"固定盘 + nocache 默认动作 + 合法规则", func(t *testing.T) []CachePoolConfig {
			t.Helper()
			p := cacheTestPool(t, "p1")
			p.DefaultAction = "nocache"
			p.Policy = []CachePolicyConfig{{
				Match: `^alice/user/media/`, MinBytes: 4 << 20, Action: "cache", Part: "whole", Priority: 10,
			}}
			return []CachePoolConfig{p}
		}},
		{"多盘含动态盘（动态盘不受水位硬约束）", func(t *testing.T) []CachePoolConfig {
			t.Helper()
			return []CachePoolConfig{{
				Name: "p1",
				Storages: []CacheStorageConfig{
					{Path: t.TempDir()}, // max_bytes=0 ⇒ 动态盘，以物理可用量为准
				},
				Watermark:  0.5,
				ReserveMin: 9 << 30, // 动态盘无水位容量，reserve_min 不构成淘汰目标为 0 的风险
			}}
		}},
		{"尚不存在但父目录存在的多级路径", func(t *testing.T) []CachePoolConfig {
			t.Helper()
			base := t.TempDir()
			return []CachePoolConfig{{
				Name:       "p1",
				Storages:   []CacheStorageConfig{{Path: filepath.Join(base, "a", "b"), MaxBytes: 8 << 30}},
				Watermark:  0.9,
				ReserveMin: 1 << 30,
			}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := cacheTestCfg(t)
			cfg.CachePools = tc.build(t)
			if err := cfg.Validate(); err != nil {
				t.Fatalf("合法池配置应通过, got %v", err)
			}
		})
	}
}

// TestVolumeCacheExtra_Validation 覆盖卷级 extra.cache 校验：pool 引用必须存在、
// 已知键类型必须匹配、未知键按仓库既有 extra 风格忽略、本地卷不缓存（忽略不报错）。
func TestVolumeCacheExtra_Validation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		typ      string
		extra    map[string]any
		rawCache any // 非 nil 时直接作为 extra["cache"] 的值（覆盖 extra 里的 cache 键）
		wantOK   bool
		want     string
	}{
		{"合法引用", "webdav", map[string]any{"enabled": true, "pool": "p1"}, nil, true, ""},
		{"关闭但引用存在的池", "webdav", map[string]any{"enabled": false, "pool": "p1"}, nil, true, ""},
		{"未声明 cache 段", "webdav", nil, nil, true, ""},
		{"未知键忽略", "webdav", map[string]any{"enabled": true, "pool": "p1", "unknown": 1}, nil, true, ""},
		{"enabled 未配 pool", "webdav", map[string]any{"enabled": true}, nil, false, "pool"},
		{"pool 不存在", "webdav", map[string]any{"enabled": true, "pool": "missing"}, nil, false, "不存在"},
		{"关闭但 pool 不存在", "webdav", map[string]any{"pool": "missing"}, nil, false, "不存在"},
		{"enabled 非布尔", "webdav", map[string]any{"enabled": "true", "pool": "p1"}, nil, false, "enabled"},
		{"persist_private 非布尔", "webdav", map[string]any{"pool": "p1", "persist_private": "yes"}, nil, false, "persist_private"},
		{"purge_on_disable 非布尔", "webdav", map[string]any{"pool": "p1", "purge_on_disable": 1}, nil, false, "purge_on_disable"},
		{"cache 非映射", "webdav", nil, "yes", false, "extra.cache"},
		{"本地卷忽略（不缓存本地卷）", "", map[string]any{"enabled": true, "pool": "missing"}, nil, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := cacheTestCfg(t)
			cfg.CachePools = []CachePoolConfig{cacheTestPool(t, "p1")}
			extra := map[string]any{"url": "https://example.com/dav", "username": "u", "password": "p"}
			if tc.extra != nil {
				extra["cache"] = tc.extra
			}
			if tc.rawCache != nil {
				extra["cache"] = tc.rawCache
			}
			vol := VolumeConfig{Name: "cloud", Type: tc.typ, Extra: extra}
			if tc.typ == "" {
				vol.Root = t.TempDir() // 本地卷必须显式挂载根
			}
			cfg.Volumes = []VolumeConfig{vol}
			err := cfg.Validate()
			if tc.wantOK {
				if err != nil {
					t.Fatalf("应通过, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("应拒绝且错误含 %q, got %v", tc.want, err)
			}
		})
	}
}

// TestVolumeConfig_CacheExtra 锁定 extra.cache 的解析入口（装配层消费面）。
func TestVolumeConfig_CacheExtra(t *testing.T) {
	t.Parallel()
	v := VolumeConfig{Name: "cloud", Type: "webdav", Extra: map[string]any{"cache": map[string]any{
		"enabled": true, "pool": "p1", "persist_private": true, "purge_on_disable": true,
	}}}
	ex, ok, err := v.CacheExtra()
	if err != nil || !ok {
		t.Fatalf("CacheExtra: ok=%v err=%v", ok, err)
	}
	if !ex.Enabled || ex.Pool != "p1" || !ex.PersistPrivate || !ex.PurgeOnDisable {
		t.Fatalf("解析结果不符: %+v", ex)
	}

	if _, ok, err := (VolumeConfig{Name: "plain"}).CacheExtra(); ok || err != nil {
		t.Fatalf("未配置 cache 应返回 (false, nil), got ok=%v err=%v", ok, err)
	}
	if _, _, err := (VolumeConfig{Name: "bad", Extra: map[string]any{"cache": "x"}}).CacheExtra(); err == nil {
		t.Fatal("cache 非映射应报错")
	}
}

// TestCachePool_Conversion 覆盖到 cache.Config / cache.PolicyConfig 的转换：盘索引、
// 池级/盘级容量、水位、预留、单条目上限（0 ⇒ 池容量 1/4）、卷归属与规则映射。
func TestCachePool_Conversion(t *testing.T) {
	t.Parallel()
	fixed := t.TempDir()
	dynamic := t.TempDir()
	cfg := cacheTestCfg(t)
	cfg.CachePools = []CachePoolConfig{{
		Name: "p1",
		Storages: []CacheStorageConfig{
			{Path: fixed, MaxBytes: 1 << 30},
			{Path: dynamic},
		},
		MaxBytes:      2 << 30,
		Watermark:     0.8,
		ReserveMin:    4 << 20,
		TTLVerify:     time.Hour,
		VerifyBudget:  100,
		DefaultAction: "cache",
		Policy: []CachePolicyConfig{{
			Match: `\.mp4$`, MinBytes: 1 << 20, Action: "nocache", Part: "whole", Priority: 5, TTL: time.Minute,
		}},
	}}
	cfg.Volumes = []VolumeConfig{
		{Name: "cloud", Type: "webdav", Extra: map[string]any{
			"url": "https://example.com/dav", "username": "u", "password": "p",
			"cache": map[string]any{"enabled": true, "pool": "p1"},
		}},
		{Name: "other", Type: "webdav", Extra: map[string]any{
			"url": "https://example.com/dav", "username": "u", "password": "p",
		}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("合法配置应通过: %v", err)
	}

	if _, ok := cfg.CachePoolByName("p1"); !ok {
		t.Fatal("CachePoolByName 应找到 p1")
	}
	if _, ok := cfg.CachePoolByName("nope"); ok {
		t.Fatal("CachePoolByName 不应找到未声明的池")
	}
	vols := cfg.CachePoolVolumes("p1")
	if len(vols) != 1 || vols[0] != "cloud" {
		t.Fatalf("CachePoolVolumes 应为 [cloud], got %v", vols)
	}

	cc, err := cfg.CacheConfig("p1")
	if err != nil {
		t.Fatalf("CacheConfig: %v", err)
	}
	if len(cc.Storages) != 2 {
		t.Fatalf("应转换 2 块盘, got %d", len(cc.Storages))
	}
	if cc.Storages[0].Index != 0 || cc.Storages[1].Index != 1 {
		t.Fatalf("盘索引应按声明序 0/1, got %d/%d", cc.Storages[0].Index, cc.Storages[1].Index)
	}
	if cc.Storages[0].Root != filepath.Clean(fixed) || cc.Storages[1].Root != filepath.Clean(dynamic) {
		t.Fatalf("盘根目录转换不符: %q / %q", cc.Storages[0].Root, cc.Storages[1].Root)
	}
	if cc.Storages[0].MaxBytes != 1<<30 || cc.Storages[1].MaxBytes != 0 {
		t.Fatalf("盘容量转换不符: %d / %d", cc.Storages[0].MaxBytes, cc.Storages[1].MaxBytes)
	}
	if cc.Watermark != 0.8 || cc.ReserveMin != 4<<20 {
		t.Fatalf("水位/预留转换不符: %v / %d", cc.Watermark, cc.ReserveMin)
	}
	// max_entry_bytes 缺省 = 池容量 1/4；池容量取 max_bytes（2 GiB）⇒ 512 MiB。
	if cc.MaxEntryBytes != (2<<30)/4 {
		t.Fatalf("max_entry_bytes 缺省应为池容量 1/4, got %d", cc.MaxEntryBytes)
	}
	if len(cc.Volumes) != 1 || cc.Volumes[0] != "cloud" {
		t.Fatalf("卷归属转换不符: %v", cc.Volumes)
	}
	if cc.Store != nil || cc.Policy != nil {
		t.Fatal("Store/Policy 必须由装配层注入，转换函数不得填充")
	}

	pc, err := cfg.CachePools[0].ToPolicyConfig()
	if err != nil {
		t.Fatalf("ToPolicyConfig: %v", err)
	}
	if pc.DefaultAction != cache.ActionCache {
		t.Fatalf("默认动作映射不符: %v", pc.DefaultAction)
	}
	if len(pc.Rules) != 1 {
		t.Fatalf("应映射 1 条规则, got %d", len(pc.Rules))
	}
	r := pc.Rules[0]
	if r.Action != cache.ActionNoCache || r.Part != cache.PartWhole || r.Priority != 5 ||
		r.MinBytes != 1<<20 || r.TTL != time.Minute {
		t.Fatalf("规则映射不符: %+v", r)
	}

	if _, err := cfg.CacheConfig("nope"); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("未声明的池应报错, got %v", err)
	}
}

// TestCachePool_ConversionDefaults 覆盖池容量缺省口径与规则动作/粒度继承。
func TestCachePool_ConversionDefaults(t *testing.T) {
	t.Parallel()
	cfg := cacheTestCfg(t)
	cfg.CachePools = []CachePoolConfig{{
		Name: "p1",
		Storages: []CacheStorageConfig{
			{Path: t.TempDir(), MaxBytes: 3 << 30},
			{Path: t.TempDir(), MaxBytes: 1 << 30},
		},
		ReserveMin:    1 << 20,
		DefaultAction: "nocache",
		Policy:        []CachePolicyConfig{{Match: `\.jpg$`}},
	}}
	cfg.SetDefaults()
	cc, err := cfg.CacheConfig("p1")
	if err != nil {
		t.Fatalf("CacheConfig: %v", err)
	}
	// 池 max_bytes=0 ⇒ 各盘之和（4 GiB），max_entry_bytes 缺省 = 1 GiB。
	if cc.MaxEntryBytes != (4<<30)/4 {
		t.Fatalf("max_entry_bytes 缺省应为各盘之和 1/4, got %d", cc.MaxEntryBytes)
	}
	pc, err := cfg.CachePools[0].ToPolicyConfig()
	if err != nil {
		t.Fatalf("ToPolicyConfig: %v", err)
	}
	if pc.Rules[0].Action != cache.ActionNoCache {
		t.Fatalf("规则未写 action 应继承池默认动作 nocache, got %v", pc.Rules[0].Action)
	}
	if pc.Rules[0].Part != cache.PartWindow {
		t.Fatalf("规则未写 part 应缺省 window, got %v", pc.Rules[0].Part)
	}
}

// TestCachePools_LoadFromProvider 锁定解码链：cache_pools 的 yaml 键名、sizex.ByteSize 与
// duration 的文本解码、缺省归一与校验在真实加载入口（LoadFromProvider）下全部成立。
func TestCachePools_LoadFromProvider(t *testing.T) {
	t.Parallel()
	cacheDir := t.TempDir()
	cfg, err := LoadFromProvider(mapProvider{m: map[string]any{
		"storage_root": t.TempDir(),
		"cache_pools": []any{map[string]any{
			"name":            "p1",
			"storages":        []any{map[string]any{"path": cacheDir, "max_bytes": "1GiB"}},
			"watermark":       0.85,
			"reserve_min":     "16MiB",
			"max_entry_bytes": "64MiB",
			"ttl_verify":      "12h",
			"verify_budget":   50,
			"default_action":  "nocache",
			"policy": []any{map[string]any{
				"match": `\.mp4$`, "min_bytes": "4MiB", "action": "cache", "part": "whole",
				"priority": 3, "ttl": "30m",
			}},
		}},
	}})
	if err != nil {
		t.Fatalf("LoadFromProvider: %v", err)
	}
	if len(cfg.CachePools) != 1 {
		t.Fatalf("应解码 1 个池, got %d", len(cfg.CachePools))
	}
	p := cfg.CachePools[0]
	if p.Name != "p1" || p.Watermark != 0.85 || p.DefaultAction != "nocache" {
		t.Fatalf("池字段解码不符: %+v", p)
	}
	if int64(p.ReserveMin) != 16<<20 || int64(p.MaxEntryBytes) != 64<<20 {
		t.Fatalf("字节字段解码不符: reserve=%d entry=%d", int64(p.ReserveMin), int64(p.MaxEntryBytes))
	}
	if p.TTLVerify != 12*time.Hour || p.VerifyBudget != 50 {
		t.Fatalf("核对参数解码不符: ttl=%v budget=%d", p.TTLVerify, p.VerifyBudget)
	}
	if len(p.Storages) != 1 || int64(p.Storages[0].MaxBytes) != 1<<30 {
		t.Fatalf("盘解码不符: %+v", p.Storages)
	}
	if len(p.Policy) != 1 || p.Policy[0].Match != `\.mp4$` || int64(p.Policy[0].MinBytes) != 4<<20 ||
		p.Policy[0].Priority != 3 || p.Policy[0].TTL != 30*time.Minute {
		t.Fatalf("规则解码不符: %+v", p.Policy)
	}
	pc, err := p.ToPolicyConfig()
	if err != nil {
		t.Fatalf("ToPolicyConfig: %v", err)
	}
	if pc.DefaultAction != cache.ActionNoCache || len(pc.Rules) != 1 ||
		pc.Rules[0].Action != cache.ActionCache || pc.Rules[0].Part != cache.PartWhole {
		t.Fatalf("规则映射不符: %+v", pc)
	}
}

// TestCachePool_CacheConfigIgnoresLocalVolumes 锁定卷归属只登记远程卷：本地卷的
// extra.cache（被忽略）不得把本地卷名写进池的 Volumes。
func TestCachePool_CacheConfigIgnoresLocalVolumes(t *testing.T) {
	t.Parallel()
	cfg := cacheTestCfg(t)
	cfg.CachePools = []CachePoolConfig{cacheTestPool(t, "p1")}
	cfg.Volumes = []VolumeConfig{
		{Name: "local1", Root: t.TempDir(), Extra: map[string]any{
			"cache": map[string]any{"enabled": true, "pool": "p1"},
		}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("本地卷的 extra.cache 应被忽略（不报错）: %v", err)
	}
	if vols := cfg.CachePoolVolumes("p1"); len(vols) != 0 {
		t.Fatalf("本地卷不得登记为池的服务卷, got %v", vols)
	}
}

// TestCachePools_NoPoolsStillValidatesVolumeExtras 锁定「未配置任何缓存池」时的校验口径：
// 卷级 extra.cache 的引用校验照常执行（悬空引用仍 fail-closed），本地卷的缓存段仍被忽略。
//
// 该路径同时跳过了 cacheRootRefs 的文件系统探测（EvalSymlinks）——这是**结构性**保证
// （无池时没有任何缓存盘需要归一），不可由 Validate 的返回值观测：EvalSymlinks 的失败在
// comparableCachePath 里本就降级为绝对路径，只有 filepath.Abs 失败（工作目录不可用）才会
// 冒泡，那无法在并行用例里稳定构造，故此处不做假断言。
func TestCachePools_NoPoolsStillValidatesVolumeExtras(t *testing.T) {
	t.Parallel()
	base := func(t *testing.T, typ string, extra map[string]any) *Config {
		t.Helper()
		cfg := cacheTestCfg(t)
		vol := VolumeConfig{Name: "cloud", Type: typ, Extra: extra}
		if typ == volume.TypeLocal || typ == "" {
			vol.Root = t.TempDir()
		}
		cfg.Volumes = []VolumeConfig{vol}
		return cfg
	}
	remoteExtra := func(pool string) map[string]any {
		return map[string]any{"url": "https://example.com/dav", "username": "u", "password": "p",
			"cache": map[string]any{"enabled": true, "pool": pool}}
	}

	t.Run("无池且无缓存段", func(t *testing.T) {
		t.Parallel()
		extra := map[string]any{"url": "https://example.com/dav", "username": "u", "password": "p"}
		if err := base(t, "webdav", extra).Validate(); err != nil {
			t.Fatalf("无池时普通配置必须通过: %v", err)
		}
	})
	t.Run("无池时卷级引用仍校验", func(t *testing.T) {
		t.Parallel()
		err := base(t, "webdav", remoteExtra("missing")).Validate()
		if err == nil || !strings.Contains(err.Error(), "不存在") {
			t.Fatalf("无池时悬空池引用必须被拒绝, got %v", err)
		}
	})
	t.Run("无池时 enabled 缺 pool 仍校验", func(t *testing.T) {
		t.Parallel()
		extra := map[string]any{"url": "https://example.com/dav",
			"cache": map[string]any{"enabled": true}}
		err := base(t, "webdav", extra).Validate()
		if err == nil || !strings.Contains(err.Error(), "pool") {
			t.Fatalf("无池时 enabled 缺 pool 必须被拒绝, got %v", err)
		}
	})
	t.Run("本地卷忽略卷级缓存段", func(t *testing.T) {
		t.Parallel()
		if err := base(t, "", map[string]any{"cache": map[string]any{"enabled": true, "pool": "missing"}}).Validate(); err != nil {
			t.Fatalf("本地卷的 extra.cache 恒被忽略: %v", err)
		}
	})
}

// TestCaseInsensitiveFS 锁定大小写折叠的平台口径（纯函数，跨平台可验证）：Windows 与
// macOS（APFS/HFS+ 默认）按大小写不敏感处理，其它平台保持原样。
func TestCaseInsensitiveFS(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		goos string
		want bool
	}{
		{"windows", true},
		{"darwin", true},
		{"linux", false},
		{"freebsd", false},
		{"", false},
	} {
		if got := caseInsensitiveFS(tc.goos); got != tc.want {
			t.Fatalf("caseInsensitiveFS(%q) = %v，期望 %v", tc.goos, got, tc.want)
		}
	}
}

// TestCachePools_RejectsMultiVolumePool 锁定 Important-4 的启动 fail-closed：同一池被多个
// 远程内容卷引用时拒绝（缓存物理名不含卷名 ⇒ 多卷共池会让同相对路径共用同一份物理文件
// ⇒ 串卷读到错误内容）。包装/密钥卷（自身不承载可缓存内容）不计入。
func TestCachePools_RejectsMultiVolumePool(t *testing.T) {
	t.Parallel()
	remote := func(name string, extra map[string]any) VolumeConfig {
		return VolumeConfig{Name: name, Type: "webdav", Extra: extra}
	}
	cacheExtra := func(pool string) map[string]any {
		return map[string]any{"url": "https://example.com/dav", "username": "u", "password": "p",
			"cache": map[string]any{"enabled": true, "pool": pool}}
	}
	cases := []struct {
		name    string
		volumes []VolumeConfig
		wantErr string
	}{
		{
			name:    "同池两卷 ⇒ 拒绝",
			volumes: []VolumeConfig{remote("a", cacheExtra("p1")), remote("b", cacheExtra("p1"))},
			wantErr: "被多个远程卷引用",
		},
		{
			name:    "两卷分池 ⇒ 通过",
			volumes: []VolumeConfig{remote("a", cacheExtra("p1")), remote("b", cacheExtra("p2"))},
		},
		{
			name: "目标卷 + secretdata 包装卷共用同池 ⇒ 通过（包装卷不产生条目）",
			volumes: []VolumeConfig{
				remote("base", cacheExtra("p1")),
				{Name: "sd", Type: volume.TypeSecretdata, Extra: map[string]any{
					"target": "base",
					"cache":  map[string]any{"enabled": true, "pool": "p1"},
				}},
			},
		},
		{
			name: "第二卷显式 enabled:false 仍计入 ⇒ 拒绝",
			volumes: []VolumeConfig{
				remote("a", cacheExtra("p1")),
				remote("b", map[string]any{"url": "https://example.com/dav", "username": "u", "password": "p",
					"cache": map[string]any{"enabled": false, "pool": "p1"}}),
			},
			wantErr: "被多个远程卷引用",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := cacheTestCfg(t)
			cfg.CachePools = []CachePoolConfig{cacheTestPool(t, "p1"), cacheTestPool(t, "p2")}
			cfg.Volumes = tc.volumes
			err := cfg.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("应通过, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("应拒绝且错误含 %q, got %v", tc.wantErr, err)
			}
		})
	}
}
