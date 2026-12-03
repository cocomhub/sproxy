// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache.go 是**远程卷本地缓存**的配置面（设计 docs/designs/2026-11-27-remote-cache-volume.md §5）：
//
//   - `cache_pools`（静态段，改动需重启）：缓存池 = 一组本地存储目录 + 统一水位/淘汰/策略；
//     缺省无池 ⇒ 不启用缓存（零回归）。字节字段一律 `sizex.ByteSize`（硬规则 19）。
//   - 卷级 `extra.cache`：远程卷引用一个已声明的池并显式开启缓存；私密卷默认不缓存内容，
//     显式 `persist_private: true` 才允许落明文。
//
// 本文件同时承担**配置 → 领域配置**的转换（`cache.Config` / `cache.PolicyConfig`），
// 方向恒为 config → pkg/volume/cache（领域包不反向依赖服务端配置）。
//
// 校验全部 fail-closed（非法路径/水位/动作/池引用一律拒绝启动）：缓存层的错误配置若被静默
// 归一，最坏结果是缓存目录落到某个卷根或 storage_root 内、或淘汰目标退化为 0 而清空整盘。
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/units/sizex"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

const (
	// cacheActionNameCache / cacheActionNameNoCache 是缓存动作枚举（default_action 与
	// policy[].action 共用；与 cache.ActionCache/ActionNoCache 一一对应）。
	cacheActionNameCache   = "cache"
	cacheActionNameNoCache = "nocache"
	// cachePartNameWindow / cachePartNameWhole 是规则粒度枚举（对齐 cache.PartWindow/PartWhole）。
	cachePartNameWindow = "window"
	cachePartNameWhole  = "whole"
	// defaultCacheWatermark 是池水位缺省值（0/缺省 ⇒ 0.9；显式 0 无法与「未配置」区分，
	// 与仓库既有的 viper 零值歧义处理同口径）。
	defaultCacheWatermark = 0.9
	// defaultCacheTTLVerify 是后台抽样核对周期缺省值（24h）。
	defaultCacheTTLVerify = 24 * time.Hour
)

// CachePoolConfig 是一个缓存池（`cache_pools[]` 元素）：多块本地盘 + 统一水位/淘汰/策略。
//
// 池本身不承载用户文件；条目物理布局与远端路径 1:1（见 pkg/volume/cache）。
// 池是**静态配置**：增删改需重启进程（装配期构造 cache.Pool，运行期只读）。
type CachePoolConfig struct {
	// Name 是池唯一标识，同时是状态库文件名（`<storage_root>/meta/cache/<name>.json`），
	// 因此必须是合法路径段名（拒绝空/路径分隔符/Windows 保留名，见 Validate）。
	Name string `yaml:"name" mapstructure:"name"`
	// Storages 是池内的本地存储目录（至少一块）。
	Storages []CacheStorageConfig `yaml:"storages" mapstructure:"storages"`
	// MaxBytes 是**池级总量口径**（0 = 各固定盘之和）：**仅**用于缺省 `max_entry_bytes`
	// 推导（池容量 1/4）。选盘硬约束按**每盘** `storages[].max_bytes` 执行（cache.Pool 按盘
	// 记账，没有池级总量闸），`GET /api/cache/pools` 的 capacity 也按各盘累加 ⇒ 本字段
	// **不进选盘、不参与用量展示**；需要池总量硬约束时请把额度分摊到各盘 max_bytes。
	MaxBytes sizex.ByteSize `yaml:"max_bytes" mapstructure:"max_bytes"`
	// Watermark 是每块固定盘的水位比例（已用/上限），必须 ∈ (0,1)；0/缺省 = 0.9。
	// 动态盘（max_bytes<=0）以物理可用量为准，watermark 不适用。
	Watermark float64 `yaml:"watermark" mapstructure:"watermark"`
	// ReserveMin 是每次分配额外保留的字节数，必须非负；对每块**固定盘**还要求
	// `reserve_min < floor(max_bytes × watermark)`——否则淘汰目标退化为 0，会清空该盘。
	ReserveMin sizex.ByteSize `yaml:"reserve_min" mapstructure:"reserve_min"`
	// MaxEntryBytes 是单条目字节上限（0 = 池容量的 1/4；超限条目走 nocache 直传）。
	MaxEntryBytes sizex.ByteSize `yaml:"max_entry_bytes" mapstructure:"max_entry_bytes"`
	// TTLVerify 是后台抽样核对周期（0/缺省 = 24h）；负值非法。
	TTLVerify time.Duration `yaml:"ttl_verify" mapstructure:"ttl_verify"`
	// VerifyBudget 是每周期最多核对的条目数（0 = 按条目数自动）；负值非法。
	VerifyBudget int `yaml:"verify_budget" mapstructure:"verify_budget"`
	// DefaultAction 是未命中任何用户规则时的动作：cache（缺省）| nocache。
	DefaultAction string `yaml:"default_action" mapstructure:"default_action"`
	// Policy 是用户规则集（内置规则恒先生效、用户不可覆盖，见 cache.Policy）。
	Policy []CachePolicyConfig `yaml:"policy" mapstructure:"policy"`
}

// CacheStorageConfig 是池内一块本地存储目录（`cache_pools[].storages[]` 元素）。
type CacheStorageConfig struct {
	// Path 是本地目录绝对路径：不得与 storage_root 或任何卷根重叠（防缓存文件落进
	// 卷命名空间被当成用户内容）、不得是符号链接；不存在时要求上级目录可创建。
	Path string `yaml:"path" mapstructure:"path"`
	// MaxBytes 是该盘允许缓存占用的字节上限（0 = 动态盘：按物理可用空间，watermark 不适用）。
	MaxBytes sizex.ByteSize `yaml:"max_bytes" mapstructure:"max_bytes"`
}

// CachePolicyConfig 是一条用户缓存规则（`cache_pools[].policy[]` 元素）。
//
// 匹配语义完全委托 pkg/matchrule（RE2 子串匹配、体积闭区间、Priority 降序）；本结构只补
// 缓存领域字段（动作/粒度/TTL）。
type CachePolicyConfig struct {
	// Match 是 RE2 表达式（**子串匹配**，需要整串语义时自行写 `^...$`）。
	Match string `yaml:"match" mapstructure:"match"`
	// MinBytes / MaxBytes 是体积闭区间（0 = 该侧不限；负值非法）。
	MinBytes sizex.ByteSize `yaml:"min_bytes" mapstructure:"min_bytes"`
	MaxBytes sizex.ByteSize `yaml:"max_bytes" mapstructure:"max_bytes"`
	// Action 是命中后的动作：cache|nocache（空 = 继承池 default_action）。
	Action string `yaml:"action" mapstructure:"action"`
	// Part 是缓存粒度：window（缺省，4 MiB 对齐窗口）| whole（只缓存完整条目；Range 读不新建
	// 窗口条目、miss 直读区间；既有 Part 仍可命中）。
	Part string `yaml:"part" mapstructure:"part"`
	// Priority 是匹配排序键（大者先；同优先级按声明顺序）。
	Priority int `yaml:"priority" mapstructure:"priority"`
	// TTL 是条目级核对到期时间（0 = 不额外限制：每轮都是候选，节流由池 ttl_verify 承担；
	// 负值非法）。到期前跳过核对、到期后优先核对；**不是硬删除定时器**。
	TTL time.Duration `yaml:"ttl" mapstructure:"ttl"`
}

// VolumeCacheExtra 是卷 `extra.cache` 的解析结果（装配层据此决定是否缓存与用哪个池）。
type VolumeCacheExtra struct {
	// Enabled 是 `extra.cache.enabled` 的**显式值**（未写时为零值 false；未写 ≠ 关闭，
	// 见 EnabledSet 与 CacheExtra 的「声明即开启」语义）。
	Enabled bool
	// EnabledSet 标记 `enabled` 键是否**显式给出布尔值**（`enabled: null` 视为未写，
	// 与 YAML 空值的通用约定一致；见 CacheExtra）。
	//
	// 用途：区分「`enabled: false` 的明确关闭」与「只写了 pool/persist_private 的声明式
	// 基线」——后者按「声明即开启」解释（见 CacheExtra）。装配层据此决定装饰器的初始
	// 开关（显式关闭 ⇒ 纯透传；未写 ⇒ 开启）。
	EnabledSet bool
	// Pool 是引用的缓存池名（必须已由 cache_pools 声明）。
	Pool string
	// PersistPrivate 允许**私密卷**（加密/非直链外部卷）内容落本地明文缓存。缺省 false
	// 是安全默认（对齐 volume_state.persist_private）。
	PersistPrivate bool
	// PurgeOnDisable 表示运行期经 `PUT .../settings/cache` **显式 `enabled=false`**（不区分
	// 之前的开关状态，重复关闭同样触发）时清理该卷 `clean`/`unverified` 条目
	// （`awaiting_upload` 永远保留——它是尚未补传的唯一本地副本）。
	//
	// 启动绑定/重启收敛不触发（否则每次重启都会清空缓存）。清理失败不影响设置生效
	// （只告警 + 审计标注类别）；需要无条件整卷清除时用 `POST /api/cache/purge`
	// （force 才放弃 awaiting_upload）。
	PurgeOnDisable bool
	// CipherPrefixes 是操作者**显式声明**的「该卷上只有密文」的子树前缀
	// （`extra.cache.cipher_prefixes`，如 `["s"]`）。
	//
	// 用途：`secretdata` 的内容目标若不在 `<owner>/user/...` 之下（如既有布局
	// `target: <卷>/s`），自动推导的密文放行判据（要求 user 桶）恒不命中 ⇒ 该卷缓存
	// **永不生效**（2026-11-30 生产实测）。显式声明给这类既有布局一条**可证明安全**的出路：
	// 装配层校验每个前缀必须落在某个 secretdata wrapper 的**封印子树**内（只有 wrapper
	// 能写 ⇒ 内容只能是密文），校验失败即拒绝启动（fail-closed）。
	CipherPrefixes []string
}

// CacheExtra 解析卷的 `extra.cache`。第二个返回值表示该段是否已声明（未声明/为 null 时
// 返回 (zero, false, nil)）；键类型不符时返回错误（fail-closed：`enabled: "true"` 这类
// 字符串不会被静默当成 false）。未知键按仓库既有 extra 风格忽略（不报错）。
//
// `enabled: null` 视为**未写**（声明式基线 = 开启），与 YAML 空值语义一致；只有显式布尔
// `false` 才是关闭。
func (v VolumeConfig) CacheExtra() (VolumeCacheExtra, bool, error) {
	raw, ok := v.Extra["cache"]
	if !ok || raw == nil {
		return VolumeCacheExtra{}, false, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return VolumeCacheExtra{}, true, fmt.Errorf("卷 %q 的 extra.cache 必须是映射（对象），当前 %T", v.Name, raw)
	}
	var out VolumeCacheExtra
	var err error
	if out.Enabled, err = extraBoolField(m, "enabled"); err != nil {
		return VolumeCacheExtra{}, true, fmt.Errorf("卷 %q 的 %w", v.Name, err)
	}
	if raw, ok := m["enabled"]; ok && raw != nil {
		out.EnabledSet = true
	}
	if out.Pool, err = extraStringField(m, "pool"); err != nil {
		return VolumeCacheExtra{}, true, fmt.Errorf("卷 %q 的 %w", v.Name, err)
	}
	if out.PersistPrivate, err = extraBoolField(m, "persist_private"); err != nil {
		return VolumeCacheExtra{}, true, fmt.Errorf("卷 %q 的 %w", v.Name, err)
	}
	if out.PurgeOnDisable, err = extraBoolField(m, "purge_on_disable"); err != nil {
		return VolumeCacheExtra{}, true, fmt.Errorf("卷 %q 的 %w", v.Name, err)
	}
	if out.CipherPrefixes, err = extraStringListField(m, "cipher_prefixes"); err != nil {
		return VolumeCacheExtra{}, true, fmt.Errorf("卷 %q 的 %w", v.Name, err)
	}
	return out, true, nil
}

// extraStringListField 读取 extra 子映射里的字符串列表（缺失/nil ⇒ nil；类型不符 ⇒ 错误），
// 并做**结构校验**（非空、相对路径、无 `.`/`..` 段、无 `.sproxy-` 预留段、非 `.meta`）。
func extraStringListField(m map[string]any, key string) ([]string, error) {
	raw, ok := m[key]
	if !ok || raw == nil {
		return nil, nil
	}
	var items []string
	switch v := raw.(type) {
	case []string:
		items = v
	case []any:
		items = make([]string, 0, len(v))
		for _, it := range v {
			str, isStr := it.(string)
			if !isStr {
				return nil, fmt.Errorf("extra.cache.%s 的元素必须是字符串，当前 %T", key, it)
			}
			items = append(items, str)
		}
	default:
		return nil, fmt.Errorf("extra.cache.%s 必须是字符串列表，当前 %T", key, raw)
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		pre, verr := normalizeCipherPrefix(it)
		if verr != nil {
			return nil, fmt.Errorf("extra.cache.%s: %w", key, verr)
		}
		out = append(out, pre)
	}
	return out, nil
}

// normalizeCipherPrefix 规范化并校验显式密文前缀（fail-closed：非法即报错，不静默跳过）。
func normalizeCipherPrefix(raw string) (string, error) {
	pre := strings.Trim(strings.TrimSpace(raw), "/")
	if pre == "" {
		return "", fmt.Errorf("前缀不能为空（整卷缓存请用 persist_private）")
	}
	if strings.HasSuffix(pre, ".meta") {
		return "", fmt.Errorf("前缀 %q 不得指向 sidecar（.meta）", pre)
	}
	for seg := range strings.SplitSeq(pre, "/") {
		switch {
		case seg == "" || seg == "." || seg == "..":
			return "", fmt.Errorf("前缀 %q 含非法路径段 %q", pre, seg)
		case strings.HasPrefix(strings.ToLower(seg), ".sproxy-"):
			return "", fmt.Errorf("前缀 %q 命中缓存预留命名空间（.sproxy-）", pre)
		}
	}
	return pre, nil
}

// extraBoolField 读取 extra 子映射里的布尔键（缺失/nil ⇒ false；类型不符 ⇒ 错误）。
func extraBoolField(m map[string]any, key string) (bool, error) {
	raw, ok := m[key]
	if !ok || raw == nil {
		return false, nil
	}
	b, ok := raw.(bool)
	if !ok {
		return false, fmt.Errorf("extra.cache.%s 必须是布尔值，当前 %T", key, raw)
	}
	return b, nil
}

// extraStringField 读取 extra 子映射里的字符串键（缺失/nil ⇒ 空串；类型不符 ⇒ 错误）。
func extraStringField(m map[string]any, key string) (string, error) {
	raw, ok := m[key]
	if !ok || raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("extra.cache.%s 必须是字符串，当前 %T", key, raw)
	}
	return strings.TrimSpace(s), nil
}

// CachePoolByName 按池名查找缓存池配置（未声明返回零值与 false）。
func (c *Config) CachePoolByName(name string) (CachePoolConfig, bool) {
	for _, p := range c.CachePools {
		if p.Name == name {
			return p, true
		}
	}
	return CachePoolConfig{}, false
}

// CachePoolVolumes 返回**声明引用**该池的远程卷名（按 volumes 声明顺序）。
//
// 与 enabled 无关：曾经启用、现在关闭的卷仍需参与启动重建的条目归属（否则盘上的旧缓存
// 无法归属而被忽略）。本地卷不参与缓存（extra.cache 对其无意义），故不计入。
func (c *Config) CachePoolVolumes(name string) []string {
	var out []string
	for _, v := range c.Volumes {
		if v.Type == "" || v.Type == volume.TypeLocal {
			continue
		}
		ex, ok, err := v.CacheExtra()
		if err != nil || !ok || ex.Pool != name {
			continue
		}
		out = append(out, v.Name)
	}
	return out
}

// CacheConfig 把池 name 转换为 cache.Config（供 cache.Open 使用）。
//
// Store 与 Policy 由装配层注入（状态库路径与逐卷策略属于装配职责），PinLease/RebuildPause
// 未暴露配置项 ⇒ 保持零值由 cache 包缺省兜底。
func (c *Config) CacheConfig(name string) (cache.Config, error) {
	p, ok := c.CachePoolByName(name)
	if !ok {
		return cache.Config{}, fmt.Errorf("cache_pools 中不存在池 %q", name)
	}
	return p.cacheConfig(c.CachePoolVolumes(name)), nil
}

// cacheConfig 构造不含 Store/Policy 的领域配置（Volumes 由调用方按卷声明集合给出）。
func (p CachePoolConfig) cacheConfig(volumes []string) cache.Config {
	storages := make([]cache.Storage, len(p.Storages))
	for i, s := range p.Storages {
		storages[i] = cache.Storage{
			Index:    i,
			Root:     filepath.Clean(s.Path),
			MaxBytes: int64(s.MaxBytes),
		}
	}
	return cache.Config{
		Storages:      storages,
		Watermark:     p.effectiveWatermark(),
		ReserveMin:    int64(p.ReserveMin),
		MaxEntryBytes: p.effectiveMaxEntryBytes(),
		Volumes:       append([]string(nil), volumes...),
	}
}

// effectiveWatermark 返回生效水位（0/缺省 ⇒ defaultCacheWatermark）。
func (p CachePoolConfig) effectiveWatermark() float64 {
	if p.Watermark == 0 {
		return defaultCacheWatermark
	}
	return p.Watermark
}

// effectiveMaxEntryBytes 返回生效的单条目上限：显式值优先；0 ⇒ 池容量 1/4；
// 池容量为 0（各盘动态、未配池级总量）⇒ 0 = 不限。
func (p CachePoolConfig) effectiveMaxEntryBytes() int64 {
	if p.MaxEntryBytes > 0 {
		return int64(p.MaxEntryBytes)
	}
	return p.poolCapacityBytes() / 4
}

// poolCapacityBytes 返回池容量口径：池级 max_bytes 优先，否则各固定盘之和
// （动态盘不贡献已知容量 ⇒ 视为 0）。
func (p CachePoolConfig) poolCapacityBytes() int64 {
	if p.MaxBytes > 0 {
		return int64(p.MaxBytes)
	}
	var sum int64
	for _, s := range p.Storages {
		if s.MaxBytes <= 0 {
			continue
		}
		if sum > math.MaxInt64-int64(s.MaxBytes) {
			return math.MaxInt64
		}
		sum += int64(s.MaxBytes)
	}
	return sum
}

// ToPolicyConfig 把池规则转换为 cache.PolicyConfig。
//
// 动作/粒度名在此解析（空动作继承池 default_action；空粒度 = window）。规则体积区间与
// 正则的校验不在此重复：调用方应把结果交给 cache.NewPolicy（唯一校验/编译实现）。
func (p CachePoolConfig) ToPolicyConfig() (cache.PolicyConfig, error) {
	defaultAction := p.DefaultAction
	if strings.TrimSpace(defaultAction) == "" {
		defaultAction = cacheActionNameCache
	}
	def, err := cacheActionOf(defaultAction)
	if err != nil {
		return cache.PolicyConfig{}, fmt.Errorf("default_action: %w", err)
	}
	rules := make([]cache.PolicyRule, len(p.Policy))
	for i, r := range p.Policy {
		action := r.Action
		if strings.TrimSpace(action) == "" {
			action = defaultAction
		}
		act, aerr := cacheActionOf(action)
		if aerr != nil {
			return cache.PolicyConfig{}, fmt.Errorf("policy[%d]: %w", i, aerr)
		}
		part, perr := cachePartOf(r.Part)
		if perr != nil {
			return cache.PolicyConfig{}, fmt.Errorf("policy[%d]: %w", i, perr)
		}
		if r.TTL < 0 {
			return cache.PolicyConfig{}, fmt.Errorf("policy[%d].ttl=%v 非法：不能为负（0 = 不额外限制）", i, r.TTL)
		}
		rules[i] = cache.PolicyRule{
			Match:    r.Match,
			MinBytes: int64(r.MinBytes),
			MaxBytes: int64(r.MaxBytes),
			Action:   act,
			Part:     part,
			Priority: r.Priority,
			TTL:      r.TTL,
		}
	}
	return cache.PolicyConfig{DefaultAction: def, Rules: rules}, nil
}

// cacheActionOf 解析动作名（空串按 cache；其余只接受 cache|nocache）。
func cacheActionOf(name string) (cache.Action, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", cacheActionNameCache:
		return cache.ActionCache, nil
	case cacheActionNameNoCache:
		return cache.ActionNoCache, nil
	default:
		return 0, fmt.Errorf("动作 %q 非法：仅支持 cache|nocache", name)
	}
}

// cachePartOf 解析规则粒度（空串按 window；其余只接受 window|whole）。
func cachePartOf(name string) (cache.PartMode, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", cachePartNameWindow:
		return cache.PartWindow, nil
	case cachePartNameWhole:
		return cache.PartWhole, nil
	default:
		return 0, fmt.Errorf("粒度 %q 非法：仅支持 window|whole", name)
	}
}

// normalizeCacheDefaults 兜底池级缺省值（幂等，仅补零值）。
//
// 显式 0（watermark/ttl_verify）无法与「未配置」区分（viper 零值歧义）：按设计缺省归一，
// 故这两项**没有**「显式 0 生效」的语义，文档需写明（任务 19）。
func (c *Config) normalizeCacheDefaults() {
	for i := range c.CachePools {
		p := &c.CachePools[i]
		if p.Watermark == 0 {
			p.Watermark = defaultCacheWatermark
		}
		if p.DefaultAction == "" {
			p.DefaultAction = cacheActionNameCache
		}
		if p.TTLVerify == 0 {
			p.TTLVerify = defaultCacheTTLVerify
		}
	}
}

// cacheRootRef 是一条「缓存盘不得重叠」的参照路径（storage_root 或某个卷根）。
type cacheRootRef struct {
	label      string // 配置位置（用于错误信息）
	orig       string // 原始配置值
	comparable string // 归一后的比较键（绝对路径 + 符号链接解析 + Windows 大小写折叠）
}

// cachePathRef 是已登记的缓存盘路径（归一比较键 + 配置位置），用于跨盘/跨池防重与防嵌套。
type cachePathRef struct {
	label      string
	comparable string
}

// validateCachePools 校验 cache_pools 与卷级 extra.cache（fail-closed）。
//
// 调用点：Config.Validate（紧随 validateCore 之后——此时 volumes 已归一/校验，卷根集合可用）。
func (c *Config) validateCachePools() error {
	c.normalizeCacheDefaults()
	// 未配置任何池时没有任何缓存盘路径需要归一/比对：跳过 cacheRootRefs 的**文件系统
	// 探测**（comparableCachePath 会 EvalSymlinks 各卷根与 storage_root），保持「默认不启用
	// 缓存」这条主路径零 IO。卷级 extra.cache 的引用校验照常执行（悬空引用仍 fail-closed）。
	if len(c.CachePools) == 0 {
		return c.validateVolumeCacheExtras()
	}
	roots, err := cacheRootRefs(c)
	if err != nil {
		return err
	}
	seenNames := make(map[string]struct{}, len(c.CachePools))
	// seenPaths 登记全部已见缓存盘：同一物理目录被两块盘/两个池共用（或互相嵌套）会让
	// 多套状态库对同一批物理文件各自记账、启动重建把别的池的文件当自己的条目扫描 ⇒ 拒绝。
	var seenPaths []cachePathRef
	for i := range c.CachePools {
		if err := validateCachePool(&c.CachePools[i], i, seenNames, &seenPaths, roots); err != nil {
			return err
		}
	}
	return c.validateVolumeCacheExtras()
}

// ValidateNewCachePool 只校验「新增一个池」相关的规则（池名唯一/容量参数/盘路径不与
// storage_root 或任何卷根重叠/规则合法），**不校验卷声明**。
//
// 运行期创建池（Web UI）用它而不是 cfg.Validate()：后者会连带校验全部卷（如 webdav 卷的
// extra.url），而运行期卷早已通过启动校验，不应因历史声明被再次拒绝。
func (c *Config) ValidateNewCachePool(decl CachePoolConfig) error {
	if c == nil {
		return fmt.Errorf("配置为空")
	}
	c.normalizeCacheDefaults()
	roots, err := cacheRootRefs(c)
	if err != nil {
		return err
	}
	if decl.Watermark == 0 {
		decl.Watermark = defaultCacheWatermark
	}
	seenNames := make(map[string]struct{}, len(c.CachePools)+1)
	var seenPaths []cachePathRef
	for i := range c.CachePools {
		if err := validateCachePool(&c.CachePools[i], i, seenNames, &seenPaths, roots); err != nil {
			return err
		}
	}
	return validateCachePool(&decl, len(c.CachePools), seenNames, &seenPaths, roots)
}

// validateOneVolumePerCachePool 已移除。
//
// 历史上缓存条目的物理名不含卷名（`EntryRef.LocalName()` 只由 owner/路径/窗口派生），同池
// 两卷写同一相对路径会共用同一物理文件（串卷）⇒ 曾在装配期 fail-closed 拒绝「一池多卷」。
// 布局 v1 起物理路径含卷名段（`<卷名>/<路径>`、`.sproxy-parts/<卷名>/...`），同池多卷互不
// 干扰，因此该限制与运行期止血守卫一并移除（`docs/config.md` 同步）。

// validateCachePool 校验单池：身份/容量参数/各盘路径/规则。
func validateCachePool(p *CachePoolConfig, idx int, seenNames map[string]struct{}, seenPaths *[]cachePathRef, roots []cacheRootRef) error {
	if p.Name == "" {
		return fmt.Errorf("cache_pools[%d].name 为空：池名必须非空", idx)
	}
	if !storage.ValidSegmentName(p.Name) {
		return fmt.Errorf("cache_pools[%d].name %q 非法：池名同时是状态库文件名（<storage_root>/meta/cache/<name>.json），须为合法段名（拒绝路径分隔符/保留名/..）", idx, p.Name)
	}
	if _, dup := seenNames[p.Name]; dup {
		return fmt.Errorf("cache_pools[%d].name %q 重复：池名必须唯一", idx, p.Name)
	}
	seenNames[p.Name] = struct{}{}
	if len(p.Storages) == 0 {
		return fmt.Errorf("cache_pools[%d]（%q）未配置任何 storages：缓存池至少需要一块本地存储", idx, p.Name)
	}
	if err := validateCachePoolNumbers(p, idx); err != nil {
		return err
	}
	for j := range p.Storages {
		if err := validateCacheStorage(&p.Storages[j], idx, j, p, seenPaths, roots); err != nil {
			return err
		}
	}
	if err := validateCachePoolPolicy(p, idx); err != nil {
		return err
	}
	return nil
}

// validateCachePoolNumbers 校验池级数值参数与默认动作枚举。
func validateCachePoolNumbers(p *CachePoolConfig, idx int) error {
	if p.MaxBytes < 0 {
		return fmt.Errorf("cache_pools[%d].max_bytes=%d 非法：不能为负（0 = 各盘之和）", idx, int64(p.MaxBytes))
	}
	if p.MaxEntryBytes < 0 {
		return fmt.Errorf("cache_pools[%d].max_entry_bytes=%d 非法：不能为负（0 = 池容量 1/4）", idx, int64(p.MaxEntryBytes))
	}
	if p.ReserveMin < 0 {
		return fmt.Errorf("cache_pools[%d].reserve_min=%d 非法：不能为负", idx, int64(p.ReserveMin))
	}
	if p.TTLVerify < 0 {
		return fmt.Errorf("cache_pools[%d].ttl_verify=%v 非法：不能为负（0 = 缺省 24h）", idx, p.TTLVerify)
	}
	if p.VerifyBudget < 0 {
		return fmt.Errorf("cache_pools[%d].verify_budget=%d 非法：不能为负（0 = 按条目数自动）", idx, p.VerifyBudget)
	}
	if math.IsNaN(p.Watermark) || math.IsInf(p.Watermark, 0) || p.Watermark <= 0 || p.Watermark >= 1 {
		// NaN/Inf 单独拒绝：它们经浮点转换会放大成任意上限，必须 fail-closed。
		return fmt.Errorf("cache_pools[%d].watermark=%v 非法：必须在 (0,1) 内（0/缺省 = %v）", idx, p.Watermark, defaultCacheWatermark)
	}
	switch strings.ToLower(p.DefaultAction) {
	case "", cacheActionNameCache, cacheActionNameNoCache:
	default:
		return fmt.Errorf("cache_pools[%d].default_action=%q 非法：仅支持 cache|nocache", idx, p.DefaultAction)
	}
	return nil
}

// validateCacheStorage 校验单块盘：路径形状/重叠/重复 + 容量非负 + 预留与水位关系。
//
// 重复与嵌套（一块盘在另一块盘之内）都拒绝：嵌套时两层池会扫描到同一批物理文件并把它们的
// 归属判给错误的池；同目录则直接被两套状态库各自记账。
func validateCacheStorage(s *CacheStorageConfig, idx, j int, p *CachePoolConfig, seenPaths *[]cachePathRef, roots []cacheRootRef) error {
	label := fmt.Sprintf("cache_pools[%d].storages[%d]", idx, j)
	if s.MaxBytes < 0 {
		return fmt.Errorf("%s.max_bytes=%d 非法：不能为负（0 = 动态盘）", label, int64(s.MaxBytes))
	}
	comparable, err := validateCacheStoragePath(label, s.Path, roots)
	if err != nil {
		return err
	}
	for _, prev := range *seenPaths {
		if pathsOverlap(comparable, prev.comparable) {
			return fmt.Errorf("%s.path %q 与 %s 指向同一目录或互相嵌套：缓存盘路径不得重复（同一物理目录不允许被两块盘/两个池共用）", label, s.Path, prev.label)
		}
	}
	*seenPaths = append(*seenPaths, cachePathRef{label: label, comparable: comparable})
	// 任务 8 义务：淘汰目标是 floor(max_bytes×watermark) - reserve_min，reserve_min 达到该
	// 水位容量时目标为 0 = 每轮把该盘清空。固定盘（max_bytes>0）在启动期即拒绝该组合；
	// 动态盘以物理可用量为准（无水位容量），不受此约束。
	if s.MaxBytes <= 0 {
		return nil
	}
	capBytes := int64(s.MaxBytes)
	limit := int64(math.Floor(float64(capBytes) * p.Watermark))
	if int64(p.ReserveMin) >= limit {
		return fmt.Errorf("%s.reserve_min=%d 必须小于 floor(max_bytes×watermark)=%d（否则该盘淘汰目标为 0，会清空整盘）",
			label, int64(p.ReserveMin), limit)
	}
	return nil
}

// validateCacheStoragePath 校验盘的路径形状（绝对路径/目录/非符号链接/可创建）并与
// storage_root、卷根比对重叠；返回归一后的比较键（供跨盘/跨池去重）。
func validateCacheStoragePath(label, path string, roots []cacheRootRef) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("%s.path 为空：必须配置本地目录绝对路径", label)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s.path %q 非法：必须为绝对路径（按当前平台解析；缓存目录不随进程工作目录变化）", label, path)
	}
	if err := checkCacheDirShape(label, path); err != nil {
		return "", err
	}
	comparable, err := comparableCachePath(path)
	if err != nil {
		return "", fmt.Errorf("%s.path %q 无法归一为绝对路径: %v", label, path, err)
	}
	for _, r := range roots {
		if pathsOverlap(comparable, r.comparable) {
			return "", fmt.Errorf("%s.path %q 与 %s（%q）重叠：缓存目录不得落在任何卷根/storage_root 之内，也不得包含它们", label, path, r.label, r.orig)
		}
	}
	return comparable, nil
}

// checkCacheDirShape 校验缓存目录形状：已存在时必须是真实目录（非符号链接）；不存在时
// 要求最近的已存在上级是目录（即可创建）。
func checkCacheDirShape(label, path string) error {
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s.path %q 是符号链接：缓存目录必须是真实目录（否则缓存可能落到池外/卷内）", label, path)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s.path %q 不是目录", label, path)
		}
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return checkCacheDirCreatable(label, path)
	default:
		return fmt.Errorf("%s.path %q 无法探测: %v", label, path, err)
	}
}

// checkCacheDirCreatable 在 path 不存在时向上找到最近的已存在项，要求它是目录
// （即可安全 MkdirAll 创建整条路径）。
//
// 上级用 os.Stat（跟随符号链接）：`/mnt/ssd -> /data/ssd` 这类挂载别名是正常部署形态；
// 「不得是符号链接」的约束只作用于缓存目录**自身**（见 checkCacheDirShape）。
func checkCacheDirCreatable(label, path string) error {
	dir := filepath.Dir(filepath.Clean(path))
	for {
		info, err := os.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("%s.path %q 不可创建：上级路径 %q 不是目录", label, path, dir)
			}
			return nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s.path %q 无法探测上级目录 %q: %v", label, path, dir, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return fmt.Errorf("%s.path %q 不可创建：找不到已存在的上级目录", label, path)
		}
		dir = parent
	}
}

// cacheRootRefs 收集「缓存盘不得重叠」的参照集合：storage_root + 各卷根（空根跳过）。
func cacheRootRefs(c *Config) ([]cacheRootRef, error) {
	refs := make([]cacheRootRef, 0, 1+len(c.Volumes))
	add := func(label, p string) error {
		if strings.TrimSpace(p) == "" {
			return nil
		}
		comparable, err := comparableCachePath(p)
		if err != nil {
			return fmt.Errorf("%s %q 无法归一为绝对路径: %v", label, p, err)
		}
		refs = append(refs, cacheRootRef{label: label, orig: p, comparable: comparable})
		return nil
	}
	if err := add("storage_root", c.StorageRoot); err != nil {
		return nil, err
	}
	for i, v := range c.Volumes {
		if err := add(fmt.Sprintf("volumes[%d].root（卷 %q）", i, v.Name), v.Root); err != nil {
			return nil, err
		}
	}
	return refs, nil
}

// comparableCachePath 把路径归一为比较键：绝对路径 + 符号链接解析（不存在时解析最近的
// 已存在上级）+ 大小写不敏感文件系统上的大小写折叠（同一目录的大小写变体必须视为同一处）。
func comparableCachePath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	resolved := abs
	if r, rerr := filepath.EvalSymlinks(abs); rerr == nil {
		resolved = r
	} else if parent, perr := filepath.EvalSymlinks(filepath.Dir(abs)); perr == nil {
		resolved = filepath.Join(parent, filepath.Base(abs))
	}
	if caseInsensitiveFS(runtime.GOOS) {
		resolved = strings.ToLower(resolved)
	}
	return resolved, nil
}

// caseInsensitiveFS 报告该平台的文件系统是否按大小写不敏感处理路径名：Windows 与 macOS
// （APFS/HFS+ 默认卷）都是——同一目录的大小写变体在那里是同一处，若不折叠，「缓存盘与卷根
// 重叠」的 fail-closed 校验会被 `C:\Data` / `c:\data` 这样的写法绕过。
func caseInsensitiveFS(goos string) bool {
	return goos == "windows" || goos == "darwin"
}

// pathsOverlap 判定两条归一路径是否「相同 / 一方在另一方之内」（按路径段边界）。
func pathsOverlap(a, b string) bool {
	return pathWithin(a, b) || pathWithin(b, a)
}

// pathWithin 判定 inner 是否等于 outer 或位于 outer 之下（段边界比较）。
//
// outer 不在末尾追分隔符再比前缀，而是用 filepath.Rel 判定关系：Windows 大小写差异由
// comparableCachePath 的大小写折叠承担，此处只做纯路径代数（不同盘符 Rel 报错 ⇒ 不重叠）。
func pathWithin(outer, inner string) bool {
	rel, err := filepath.Rel(outer, inner)
	if err != nil {
		return false // 不同盘符/无法相对化 ⇒ 必然不重叠
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// validateCachePoolPolicy 校验用户规则：动作/粒度/TTL 由配置转换拒绝，正则与体积区间
// 交给 cache.NewPolicy（与运行期装配**同一实现**，避免两处口径漂移）。
func validateCachePoolPolicy(p *CachePoolConfig, idx int) error {
	pc, err := p.ToPolicyConfig()
	if err != nil {
		return fmt.Errorf("cache_pools[%d].policy 非法: %w", idx, err)
	}
	if _, err := cache.NewPolicy(pc, cache.BuiltinContext{}); err != nil {
		return fmt.Errorf("cache_pools[%d].policy 非法: %w", idx, err)
	}
	return nil
}

// validateVolumeCacheExtras 校验卷级 extra.cache：pool 引用必须已声明；enabled 必须配池。
//
// 本地卷跳过（与 validateExternalVolumeExtras 同口径：本地卷 extra 恒被忽略，且本地卷本身
// 已是本地 I/O，缓存无意义）。
func (c *Config) validateVolumeCacheExtras() error {
	for i := range c.Volumes {
		v := &c.Volumes[i]
		if v.Type == "" || v.Type == volume.TypeLocal {
			continue
		}
		if err := c.validateOneVolumeCacheExtra(v); err != nil {
			return err
		}
	}
	return nil
}

// validateOneVolumeCacheExtra 校验单个远程卷的 extra.cache 段（未声明 ⇒ 空操作）。
func (c *Config) validateOneVolumeCacheExtra(v *VolumeConfig) error {
	ex, configured, err := v.CacheExtra()
	if err != nil || !configured {
		return err
	}
	if ex.Pool != "" {
		if _, ok := c.CachePoolByName(ex.Pool); !ok {
			return fmt.Errorf("卷 %q 的 extra.cache.pool=%q 不存在：请先在 cache_pools 声明该池（fail-closed：悬空引用会让缓存静默不生效）", v.Name, ex.Pool)
		}
	}
	if ex.Enabled && ex.Pool == "" {
		return fmt.Errorf("卷 %q 的 extra.cache.enabled=true 必须配置 extra.cache.pool（引用 cache_pools 中已声明的池）", v.Name)
	}
	return nil
}
