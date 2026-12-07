// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"fmt"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/matchrule"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// cacheableBucket 是唯一允许进入缓存的内部功能桶名。
//
// 判定一律用 volume.BucketOf 的**结构解析**结果比对（该函数把桶名归一小写），
// 不靠 `^meta/` 这类字符串前缀——真实键空间是 `<owner>/<bucket>/...`，前缀匹配会漏判。
// meta/trash/version/chunk/archive 等其余内部桶（含审计归档桶）以及无桶段键一律 nocache。
const cacheableBucket = "user"

// Action 是缓存策略对单个条目的处置。
type Action int

const (
	// ActionCache 表示允许落本地缓存。
	ActionCache Action = iota
	// ActionNoCache 表示跳过缓存、直连远端（fail-open 降级，不影响正确性）。
	ActionNoCache
)

// PartMode 是条目的缓存粒度（`Decision.Part`，由 CachedFS 读路径消费）。
type PartMode int

const (
	// PartWindow 表示按对齐窗口缓存部分条目（默认）：Range 读未命中按 4 MiB 对齐窗口回源并
	// 落 Part 条目。
	PartWindow PartMode = iota
	// PartWhole 表示只缓存完整条目：Range 读**不新建** Part 条目（miss 直读请求区间、不落盘），
	// 整文件 OpenRead 仍缓存完整条目；**既有 Part 条目仍可命中**（只停新建、不废读）。
	PartWhole
)

// PolicyRule 是一条**用户规则**：在 pkg/matchrule 的路径正则 + 体积区间 + 优先级之上，
// 追加缓存动作、分块模式与 TTL。
//
// 语义沿用 matchrule：Match 为 RE2 子串匹配（需要整串语义时自行写 `^...$`），
// MinBytes/MaxBytes 为闭区间（0 = 该侧不限），Priority 大者先、同优先级按声明顺序。
type PolicyRule struct {
	// Match 是 RE2 表达式（子串匹配）。
	Match string
	// MinBytes 是体积下界（闭区间，字节）；0 = 不限，负值非法。
	MinBytes int64
	// MaxBytes 是体积上界（闭区间，字节）；0 = 不限，负值非法。
	MaxBytes int64
	// Action 是命中后的处置。
	Action Action
	// Part 是命中后的缓存粒度。
	Part PartMode
	// Priority 是匹配排序键（大者先）。
	Priority int
	// TTL 是命中条目的**核对到期周期**；0 = 不额外限制（每轮都是候选，由 worker ticker 节流）。
	// 条目在 `LastVerifyAt + TTL` 之前跳过核对，到期后进入候选；**不是硬删除定时器**。
	TTL time.Duration
}

// PolicyConfig 是策略的**用户可配置**部分。
type PolicyConfig struct {
	// DefaultAction 是未命中任何用户规则时的默认处置。
	DefaultAction Action
	// Rules 是用户规则集（与内置规则相比恒处于次要地位）。
	Rules []PolicyRule
}

// EntryContext 是单次判定的**条目级**上下文。
//
// Private 标记私密卷（secretdata / 非直链外部卷），IllegalPath 标记上游路径安全校验
// （Windows 非法字符/保留名/超长/大小写冲突等）已判定不可安全落盘的信号。
type EntryContext struct {
	// Private 表示该条目所属卷为私密卷（明文不得默认落盘）。
	Private bool
	// IllegalPath 表示路径不能安全落盘（由上游安全校验给出）。
	IllegalPath bool
}

// Decision 是一次策略判定的结果。
type Decision struct {
	// Action 是最终处置。
	Action Action
	// Part 是缓存粒度（仅 ActionCache 时有意义）。
	Part PartMode
	// TTL 是条目级**核对到期周期**（0 = 不额外限制：每轮都是候选，由 worker ticker 节流）。
	// 由 `Pool` 的核对侧经 `TTLFunc` 消费；**不直接删条目**（删除只由核对不一致 / LRU /
	// 显式 purge 触发）。
	TTL time.Duration
	// Reason 是判定原因（诊断用；空 = rule/default 命中，见 decisionFor 的日志）。
	Reason string
}

// BuiltinContext 是策略的**卷级内置上下文**（构造期注入，运行期不变）。
type BuiltinContext struct {
	// AllowPrivate 对应卷状态 persist_private：true 时才允许私密卷内容按正常规则落盘。
	// 默认 false（安全默认：私密卷一律 nocache）。
	AllowPrivate bool
	// AllowPrivatePrefixes 是**路径级**私密放行（与 AllowPrivate 正交）：仅当条目相对路径
	// 命中任一前缀（路径段边界；"" = 整卷）且**前缀自身**属于 user 桶时才视为可缓存。
	// 用于「密文容器」场景——同一卷上只有容器子路径存密文，其余路径仍是明文，绝不能整卷放行。
	//
	// 命中后**整棵密文子树放行**（不再对后缀做桶判定）：secretdata 的真实底层是「逻辑目录 =
	// 随机/hash 命名容器 + blob」，容器内**不含** `<owner>/<bucket>/...` 段（见
	// pkg/volume/secretdata 的布局与 shardseal.DirNameFor），按后缀判定会恒失败 ⇒ 永不命中。
	// `.meta` 后缀与 `.sproxy-` 预留段的检查仍按**原始相对路径**（不得因前缀放行而放过 sidecar）。
	//
	// **空前缀不在此放行**：整卷足迹（`<卷>:` / 裸卷名）不经形态校验，无法证明「整卷密文专用」，
	// 自动推导只接受 user 桶子路径前缀；需要整卷缓存时必须由用户显式 `extra.cache.persist_private`。
	AllowPrivatePrefixes []string
	// PrivatePrefixProvider 是 AllowPrivatePrefixes 的**请求期实时来源**（可选）。
	//
	// 非 nil 时每次 `Decide` 调用一次，结果与 AllowPrivatePrefixes 合并生效。用于装配层把
	// 「密文目标卷前缀」做成**运行期可变**的登记：装饰链在卷装配时构造一次、运行期不重建，
	// 若前缀在构造期固化，之后才登记（运行期新建 secretdata 卷）的前缀永远不生效
	// （Important-2）。未登记时返回 nil ⇒ 天然全 `nocache`（无明文落盘风险）。
	//
	// 返回的前缀语义与 AllowPrivatePrefixes 完全一致（去首尾 `/`；空前缀不放行；前缀自身
	// 必须是 user 桶）。
	PrivatePrefixProvider func() []string
	// ExplicitCipherPrefixesProvider 返回**操作者显式声明**的密文前缀
	// （`extra.cache.cipher_prefixes`，装配层已校验它必须落在某 secretdata wrapper 的
	// **封印子树**内 ⇒ 只有 wrapper 能写 ⇒ 内容只能是密文）。
	//
	// 与 AllowPrivatePrefixes/PrivatePrefixProvider 的差别：**不要求前缀自身属于 user 桶**。
	// 密文容器路径形如 `s/<container>/...`，首段是容器/业务段而非 owner 桶；若沿用 user 桶
	// 判据，`target: <卷>/s` 这类既有布局永远无法缓存（2026-11-30 生产实测：缓存恒不生效）。
	// 结构性拒绝（空前缀、`.meta` 后缀、`.sproxy-` 预留段）仍然生效。
	ExplicitCipherPrefixesProvider func() []string
}

// Policy 是编译后的只读缓存策略，构造后不再变化，可被多 goroutine 并发使用。
//
// 判定顺序：内置规则（恒先生效且用户不可覆盖）→ 用户规则（matchrule，Priority 降序
// + 声明顺序）→ 默认动作。内置规则覆盖：非法路径、私密卷（未显式允许）、非 user 桶、
// `.meta` sidecar 后缀、`.sproxy-` 预留路径段。
type Policy struct {
	defaultAction Action
	rules         []PolicyRule
	// compiled 是用户规则的预编译快照（写路径只做 MatchString）。
	compiled *matchrule.Compiled
	builtin  BuiltinContext
}

// NewPolicy 校验并编译缓存策略。
//
// 校验在构造期一次完成：默认动作、每条规则的动作/分块模式/体积区间必须合法，
// 正则可编译（委托 matchrule.Compile，错误带规则下标）。任何不合法都返回错误且不
// 返回部分构造的 Policy——策略错误不应静默退化为「全部缓存」。
func NewPolicy(cfg PolicyConfig, b BuiltinContext) (*Policy, error) {
	if !validAction(cfg.DefaultAction) {
		return nil, fmt.Errorf("cache: 非法默认动作 %d", cfg.DefaultAction)
	}
	mr := make([]matchrule.Rule, len(cfg.Rules))
	for i, r := range cfg.Rules {
		if !validAction(r.Action) {
			return nil, fmt.Errorf("cache: 规则 %d 动作非法 %d", i, r.Action)
		}
		if !validPart(r.Part) {
			return nil, fmt.Errorf("cache: 规则 %d 分块模式非法 %d", i, r.Part)
		}
		if r.MinBytes < 0 || r.MaxBytes < 0 {
			return nil, fmt.Errorf("cache: 规则 %d 体积区间非法 [%d,%d]", i, r.MinBytes, r.MaxBytes)
		}
		if r.MinBytes > 0 && r.MaxBytes > 0 && r.MinBytes > r.MaxBytes {
			return nil, fmt.Errorf("cache: 规则 %d 体积区间倒置 [%d,%d]", i, r.MinBytes, r.MaxBytes)
		}
		mr[i] = matchrule.Rule{
			Match:    r.Match,
			MinBytes: r.MinBytes,
			MaxBytes: r.MaxBytes,
			Priority: r.Priority,
		}
	}
	compiled, err := matchrule.Compile(mr)
	if err != nil {
		return nil, fmt.Errorf("cache: 编译用户规则: %w", err)
	}
	return &Policy{
		defaultAction: cfg.DefaultAction,
		rules:         append([]PolicyRule(nil), cfg.Rules...),
		compiled:      compiled,
		builtin:       b,
	}, nil
}

// Decide 对卷内相对路径 rel（含 owner 首段，"/" 分隔）与该条目大小 size 给出处置。
//
// 内置规则先于用户规则且用户不可覆盖；用户规则按 matchrule 语义首命中即停；
// 全部未命中返回默认动作（默认粒度 PartWindow、无 TTL）。size<0（未知长度）时
// 忽略用户规则的体积约束、只按路径匹配。
func (p *Policy) Decide(rel string, size int64, ctx EntryContext) Decision {
	if p == nil {
		return Decision{Action: ActionNoCache, Reason: "nil_policy"}
	}
	if excluded, reason := p.builtinExcludes(rel, ctx); excluded {
		return Decision{Action: ActionNoCache, Reason: reason}
	}
	if idx, ok := p.compiled.ResolveIndex(rel, size); ok {
		r := p.rules[idx]
		return Decision{Action: r.Action, Part: r.Part, TTL: r.TTL, Reason: "rule"}
	}
	return Decision{Action: p.defaultAction, Reason: "default"}
}

// priorityOf 返回 rel 命中的**用户规则**的 Priority（未命中返回 0）；仅供淘汰排序使用。
//
// 体积传 -1（未知）：淘汰按文件路径给整组定优先级，体积区间规则在组粒度上无法唯一取值，
// 因此只按路径匹配。内置排除规则不参与优先级（能进入缓存的条目已通过策略判定）。
func (p *Policy) priorityOf(rel string) int {
	if p == nil {
		return 0
	}
	if idx, ok := p.compiled.ResolveIndex(rel, -1); ok {
		return p.rules[idx].Priority
	}
	return 0
}

// builtinExcludes 报告内置规则是否把该条目排除在缓存之外（任一命中即 nocache）。
//
// 判据（全部先于用户规则）：非法路径；私密卷且未显式允许；`.meta` sidecar 后缀；
// 任一 `.sproxy-` 预留路径段；非 user 桶（含无桶段键，靠 volume.BucketOf 结构判定）。
func (p *Policy) builtinExcludes(rel string, ctx EntryContext) (bool, string) {
	if ctx.IllegalPath {
		return true, "illegal_path"
	}
	// 密文容器前缀：按**前缀自身**的桶归属决定是否放行；命中后整棵密文子树可缓存
	// （容器内是随机/hash 目录 + blob，没有 `<owner>/<bucket>` 段，按后缀判定会恒失败）。
	// 空前缀**不自动放行**（整卷足迹未经形态校验），整卷缓存须显式 persist_private。
	// 显式密文前缀（extra.cache.cipher_prefixes）**不受 Private 限制**：装配层已校验它落在
	// 某 secretdata 封印子树内（只有 wrapper 能写 ⇒ 只可能是密文）。外部卷若具备直链能力
	// （baidupcs/S3 等），volumeTypePrivate 会判为非私密 ⇒ 若仍把显式前缀挂在 Private 上，
	// `target: <卷>/s` 的密文缓存**永不生效**（2026-12-06 真机实测：cache_hits=0）。
	// 自动推导前缀（AllowPrivatePrefixes / PrivatePrefixProvider）仍要求 Private（保持原安全口径）。
	cipherSubtree := p.builtin.explicitPrefixAllows(rel) ||
		(ctx.Private && p.builtin.autoPrefixAllows(rel))
	if ctx.Private && !p.builtin.AllowPrivate && !cipherSubtree {
		return true, "private_not_allowed"
	}
	// 内置排除恒按**原始路径**判定：前缀放行不得放过 sidecar/预留命名空间。
	if strings.HasSuffix(rel, ".meta") {
		return true, "meta_suffix"
	}
	for seg := range strings.SplitSeq(rel, "/") {
		if isReservedSegment(seg) {
			return true, "reserved_segment"
		}
	}
	if cipherSubtree {
		return false, ""
	}
	bucket, _, ok := volume.BucketOf(rel)
	if !ok || bucket != cacheableBucket {
		return true, "non_user_bucket"
	}
	return false, ""
}

// autoPrefixAllows 是**自动推导**通道（secretdata target/source）：前缀自身必须是 user 桶。
func (b BuiltinContext) autoPrefixAllows(rel string) bool {
	if len(b.AllowPrivatePrefixes) == 0 && b.PrivatePrefixProvider == nil {
		return false
	}
	for _, pre := range b.privatePrefixes() {
		pre = strings.Trim(pre, "/")
		if pre == "" || !matchPrefix(rel, pre) {
			continue
		}
		bucket, _, ok := volume.BucketOf(pre)
		return ok && bucket == cacheableBucket
	}
	return false
}

// explicitPrefixAllows 是**操作者显式声明**通道（extra.cache.cipher_prefixes）：
// 不查桶形态（装配层已校验封印子树），但仍拒绝空前缀、sidecar 后缀与预留命名空间。
func (b BuiltinContext) explicitPrefixAllows(rel string) bool {
	if b.ExplicitCipherPrefixesProvider == nil {
		return false
	}
	for _, pre := range b.ExplicitCipherPrefixesProvider() {
		pre = strings.Trim(strings.TrimSpace(pre), "/")
		if !validExplicitCipherPrefix(pre) {
			continue
		}
		if matchPrefix(rel, pre) {
			return true
		}
	}
	return false
}

// validExplicitCipherPrefix 报告显式前缀是否可安全放行（结构性判据，不查桶形态）。
func validExplicitCipherPrefix(pre string) bool {
	if pre == "" || strings.HasSuffix(pre, ".meta") {
		return false
	}
	for seg := range strings.SplitSeq(pre, "/") {
		if isReservedSegment(seg) {
			return false
		}
	}
	return true
}

// matchPrefix 报告 rel 是否等于前缀或落在其下（路径段边界）。
func matchPrefix(rel, pre string) bool {
	return rel == pre || strings.HasPrefix(rel, pre+"/")
}

// privatePrefixes 返回本次判定生效的前缀集合：静态声明 + 运行期实时来源（非 nil 时）。
//
// 实时来源每判定一次即调用一次（装配层据此让运行期新建的密文目标卷立即生效）；返回副本
// 以避免调用方共享切片被并发改写。
func (b BuiltinContext) privatePrefixes() []string {
	out := b.AllowPrivatePrefixes
	if b.PrivatePrefixProvider != nil {
		live := b.PrivatePrefixProvider()
		if len(live) > 0 {
			out = append(append([]string(nil), out...), live...)
		}
	}
	return out
}

// validAction 报告 a 是否为已知动作。
func validAction(a Action) bool {
	return a == ActionCache || a == ActionNoCache
}

// validPart 报告 m 是否为已知分块模式。
func validPart(m PartMode) bool {
	return m == PartWindow || m == PartWhole
}
