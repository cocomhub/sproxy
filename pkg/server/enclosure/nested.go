// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package enclosure 承载封装卷（nested enclosure）的**用户面语法翻译与运行期装配**：
// `type: <wrapper>` + `extra.target: "<卷>/<子路径>"` → `extra.source`（装配词汇），
// 以及建卷/重启恢复/拆除三条路径的声明校验、封印注入、容量池继承与后端构造。
//
// 边界：本包只做翻译与装配编排，不实现封装处理层（`pkg/volume/enclosure`）与卷集
// （`pkg/volume/registry`）；**不反向依赖装配根 `pkg/server`**。翻译语义是用户面兼容面
// （已存 config / 用户卷 store / Web UI 表单都依赖 target 语法），切片不得改变。
package enclosure

// nested.go 是**嵌套封装的用户面语法 → enclosure 装配机制**的翻译与运行期装配
// （阶段 2 迁移 / 方案甲：enclosure 内部化）。
//
// 用户面语法（历史语义，保留不破）：`type: <wrapper 名>` + `extra.target: "<源卷>/<子路径>"`
// ——「以已创建卷的子目录作底层」的封装卷。装配侧词汇（enclosure 包的声明词汇）：`extra.source:
// "<源卷>:<子路径>"`（+ 可选 `extra.wrapper`，缺省即卷类型）。
//
// **卷描述 Type 不因翻译而改变**（方案甲）：嵌套封装卷的对外 Type 恒为 wrapper 类型
// （secretdata/secrets/…），只多了「按封装声明装配」这一**内部机制**——否则会泄漏内部实现且
// 连锁丢能力：`SchemeOf(type)` 无协议（cloud 转存/归档被拒）、`CategoryOf(type)` 非 wrapper
// （建卷表单/防环校验失据）、`/api/volumes`/CLI/config 回显 type=enclosure。
//
// 为什么在装配层翻译而不是改用户面 schema：已存 config / 用户卷 store / Web UI 表单 / sclient
// 建卷输入都用 target 字段（该字段由后端 schema 声明为 volume-select），直接换语法会一次性打断
// 全部既有输入。故「先翻译、后收敛 schema」——翻译点在本文件的 TranslateNestedVolume，三个入口
// （config 装配 / 建卷 API / 重启恢复）共用同一实现。
//
// **翻译只在内存中发生**：持久化的 `UserVolume`/config 一律保持原形态（store 字节零变化，
// 不产生二次迁移）；每次装配/恢复时再翻译一次。幂等：翻译产物是 (wrapper 类型, source,
// target) 三元组的纯函数结果，重复翻译得到同一 extra，且不会命中「非嵌套」分支。

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	volenclosure "github.com/cocomhub/sproxy/pkg/volume/enclosure"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// nestedTargetKey 是用户面「底层卷/子目录」字段名（后端 schema 声明的 volume-select 字段）。
const nestedTargetKey = "target"

// TranslateNestedVolume 把嵌套封装声明翻译为**装配侧声明词汇**：
//
//	{Type: "secretdata", Extra: {target: "main/videos", …}}
//	→ {Type: "secretdata", Extra: {source: "main:videos", target: "main/videos", …}}
//
// **Type 原样保留**（方案甲）：本卷的对外身份/协议/分类仍按 wrapper 类型语义；`extra.source`
// 的存在使其被 `volenclosure.IsDeclared` 判为封装声明，从而在装配期走 enclosure 路径
// （跳过按类型分派的 registry.NewBackend，改经 volenclosure.BuildBackend 构造）。
//
// 返回 (翻译结果, 是否发生翻译)；未翻译时原卷原样返回（调用方走既有路径，零回归）。
//
// 判定条件（全部满足才翻译）：
//  1. 卷类型是**已注册的封装处理层**（`volenclosure.LookupWrapper(v.Type)`）——把「哪些 type 支持
//     嵌套」交给 wrapper 注册表单一事实源，新增处理层无需改本函数；
//  2. `extra.target` 是嵌套形态 `<源卷>/<子路径>`（无分隔符 / 卷名空 / 子路径空 ⇒ 非嵌套，例如
//     `target: local` + `extra.root` 的本地整卷形态：历史语义照旧）。
//
// **保留 original `target` 键**：① 用户面回显/审计仍是用户输入的原语法；② `secrets` 处理层的
// isLocalTarget 依赖它判本地/远端权限语义；③ 翻译幂等（同一 target 恒产出同一 extra）。
//
// **不产出 `extra.wrapper`**（2026-10-15 用户裁定）：wrapper 恒等于卷类型，该键是冗余声明——
// 装配侧读取仍兼容手写配置，但翻译层不再书写（详见函数内注释）。
func TranslateNestedVolume(v volume.Volume) (volume.Volume, bool) {
	typ, extra, ok := TranslateNestedDecl(v.Type, v.Extra, v.Capacity)
	if !ok {
		return v, false
	}
	v.Extra = extra
	v.Type = typ
	return v, true
}

// TranslateNestedDecl 是 TranslateNestedVolume 的「类型 + extra + 容量」三元组形态：供
// **config 声明**入口（`VolumeConfig`，不经 volume.Volume）与 store/API 入口共用同一实现，
// 避免两处翻译口径漂移。
func TranslateNestedDecl(typ string, extra map[string]any, capacity int64) (string, map[string]any, bool) {
	if typ == "" || typ == volume.TypeLocal {
		return typ, extra, false
	}
	if _, ok := volenclosure.LookupWrapper(typ); !ok {
		return typ, extra, false // 非封装处理层类型（普通外部卷 / 未注册类型）：不进嵌套语义
	}
	base, sub, ok := ParseNestedTarget(extraTargetStr(extra))
	if !ok {
		return typ, extra, false
	}
	out := make(map[string]any, len(extra)+2)
	maps.Copy(out, extra)
	out[volenclosure.SourceKey] = base + ":" + sub
	// **不写 `extra.wrapper`**（用户裁定 2026-10-15：该键冗余）：处理层恒等于卷类型本身
	// （`parseOne` 缺省回落 v.Type；显式写出且不一致时 `ErrWrapperMismatch` fail-closed）。
	// 写下它只会制造「卷类型 vs 处理层」双份事实源；同时清除调用方传入的陈旧键
	// （`delete` 对缺失键是 no-op ⇒ 幂等收敛）。
	delete(out, volenclosure.WrapperKey)
	// 卷级容量 → 声明自身上限（`extra.max_bytes`）：封装卷的 `UserVolume.Capacity`/`vol_capacity`
	// 是**自身上限**，装配侧对应物是 `max_bytes`（缺省 0 = 仅受源卷池约束 = 继承）。显式配置的
	// max_bytes 优先（不覆盖）。
	if _, has := out["max_bytes"]; !has && capacity > 0 {
		out["max_bytes"] = capacity
	}
	return typ, out, true // Type 不变：对外身份恒为 wrapper 类型（enclosure 是内部装配机制）
}

// ParseNestedTarget 解析用户面嵌套语法 `<卷名>/<子路径>`：返回 base（卷名）+ sub（子路径，
// 去首尾 `/`，可多级）。缺分隔符 / 卷名空 / 子路径空 ⇒ ok=false（调用方按非嵌套处理）。
//
// 这是该**用户面语法**的唯一实现（原 pkg/volume.SplitNestedTarget 已随过渡层删除；语法本身
// 作为兼容面保留）。
func ParseNestedTarget(target string) (base, sub string, ok bool) {
	t := strings.TrimSpace(target)
	if t == "" {
		return "", "", false
	}
	i := strings.IndexByte(t, '/')
	if i <= 0 || i == len(t)-1 {
		return "", "", false
	}
	base = t[:i]
	sub = strings.Trim(t[i+1:], "/")
	if base == "" || sub == "" {
		return "", "", false
	}
	return base, sub, true
}

// ValidateEnclosureDecl 对「当前卷集 + 待新增卷」做完整声明校验（**无副作用**，建卷前置检查）：
// 源卷存在 / wrapper 已注册 / 无环 / 深度 / 唯一性 / **足迹重叠互斥**。返回解析出的声明。
//
// 声明解析必须按 **owner 作用域**（全局卷 + 本人用户卷）：不同 owner 允许拥有同名用户卷
// （用户维度卷命名空间）；若把 `set.All()` 全量交给 `Parse`，同名声明会在按名索引时互相
// 覆盖，后建者会误用先建者的路径（真机实测：alice/bob 同名 enc1 重启后均读到空卷）。
// 同时仍做跨 owner 物理足迹互斥校验（同名不同 owner 不得指向同一物理区间）。
func ValidateEnclosureDecl(set *registry.Set, v volume.Volume) (volenclosure.Decl, []volenclosure.Decl, error) {
	if set == nil {
		return volenclosure.Decl{}, nil, fmt.Errorf("封装卷 %q 校验失败：卷集未装配", v.Name)
	}
	decls, err := parseOwnerScope(set, v.Owner, &v)
	if err != nil {
		return volenclosure.Decl{}, nil, err
	}
	d, ok := declByName(decls, v.Name)
	if !ok {
		return volenclosure.Decl{}, nil, fmt.Errorf("封装卷 %q 声明解析后缺失（内部错误）", v.Name)
	}
	if err := validateCrossOwnerFootprintOverlap(set, v, d, decls); err != nil {
		return volenclosure.Decl{}, nil, err
	}
	return d, decls, nil
}

// AttachEnclosureVolume 在**运行期**登记并装配一个（已翻译的）封装声明卷：建卷 API 与重启
// 恢复共用。调用约定：v 尚未登记进卷集（本函数负责登记元数据 + 句柄 + 容量池）；v 的 Type 是
// wrapper 类型（方案甲：enclosure 只是装配机制，不写进卷描述），登记进卷集的即该形态。
//
// 步骤（与装配期 `applyEnclosureSeals` + `volenclosure.AttachAll` 同口径，只是作用于「已有卷集
// + 一个新卷」）：
//  1. 声明校验：`volenclosure.Parse(已登记卷 + 本卷)` —— 全部 fail-closed（错误由调用方映射 4xx）；
//  2. 封印注入：按**最终落盘卷**聚合规则后整体重设（本地源 `Root.SetSeals` 全量替换；外部源
//     `ApplyBackendSeals` 剥净重施加）——幂等且可回收；
//  3. 容量池继承：`quota.NewPoolWithParent(有效源卷池, max_bytes)` 登记进卷集（提交进自身池即
//     沿父链聚合到源卷池，取代过渡层的 `DelegatePool` 子 Scope 例外）；
//  4. 后端构造（`volenclosure.BuildBackend`：源特权视图 + wrapper + 持久化容量计数器）并
//     `AddExternalVolume` 一次性登记元数据与句柄。
//
// 链式嵌套（源卷本身也是封装卷）天然可用：`Parse` 返回拓扑序，且封印/配额经
// `EffectiveTarget`/`EffectiveFootprint` 落到真正的基底卷。
// enclosureAttachMu 串行化运行期封装卷装配（校验 → 封印 → 配额 → 登记）。
//
// 为什么必须串行化（2026-10-15 代码审核 B 轮发现）：装配是「**读**卷集校验足迹 → **写**卷集
// 登记」的**非原子**序列，而「同基底卷上两条无祖先关系的声明不得重叠」这条互斥占用不变量
// 正是靠该校验维持。两个并发建卷请求可**同时通过校验**（TOCTOU）⇒ 两卷登记进同一足迹区间
// ⇒ 互斥被破坏（删其一会擦除另一卷的数据，见本函数内 CheckFootprintRegionsFree 的注释）。
// 锁只覆盖装配临界区；建卷是低频操作，串行化成本可忽略。
var enclosureAttachMu sync.Mutex

func AttachEnclosureVolume(ctx context.Context, set *registry.Set, log *slog.Logger, storageRoot string, v volume.Volume) error {
	enclosureAttachMu.Lock()
	defer enclosureAttachMu.Unlock()
	if log == nil {
		log = slog.Default()
	}
	d, decls, err := ValidateEnclosureDecl(set, v)
	if err != nil {
		return err
	}
	// 防误删前置校验（与旧过渡层 adoptableNestedDir 同语义，阶段 2 迁移补回）：声明足迹区间若
	// **已存在且含非本卷内容**（普通目录形态 / 被文件占据）→ fail-closed 拒绝装配。缺此校验时，
	// owner 限定声明（`target: <卷>/<owner>/user/<目录>`，足迹 = 用户真实数据区）覆盖既有目录后，
	// 删除该封装卷会擦除整个区间（eraseEnclosureRegion）⇒ 用户数据损失。
	if rerr := volenclosure.CheckFootprintRegionsFreeFor(ctx, set, v.Owner, d, decls); rerr != nil {
		return fmt.Errorf("封装卷 %q 目标区间不可独占: %w", v.Name, rerr)
	}
	base, _, ferr := volenclosure.EffectiveFootprint(d, decls)
	if ferr != nil {
		return ferr
	}
	baseVol, ok := set.ByNameFor(v.Owner, base)
	if !ok {
		return fmt.Errorf("封装卷 %q 的有效源卷 %q 未装配（既无本地根也无外部后端）", v.Name, base)
	}
	if err := reapplyEnclosureSealsForBase(set, &v, baseVol.Owner, baseVol.Name); err != nil {
		return err
	}
	inheritEnclosurePool(set, decls, v.Owner, d)
	be, berr := volenclosure.BuildBackend(ctx, set, d, v, volenclosure.AttachOptions{})
	if berr != nil {
		return berr
	}
	if aerr := set.AddExternalVolume(v, be); aerr != nil {
		return fmt.Errorf("封装卷 %q 登记失败: %w", v.Name, aerr)
	}
	// 密文↔原始文件解析器登记（缓存运维面「按原始文件聚合」用）：target/source 决定物理卷与
	// 前缀；只有内容处理层（secretdata）实现该后端能力，其它 wrapper 自动跳过。
	if set.RegisterBlobResolverForBackend(base, be) {
		log.Info("已登记密文 blob 解析器（按原始文件聚合缓存视图可用）", "volume", v.Name, "target", base)
	}
	log.Info("封装卷运行期装配完成（经服务器处理读写；源目录已封印）",
		"enclosure", d.Vol, "wrapper", d.Wrapper, "source", d.Source, "path", d.Path,
		"effective_source", base, "max_bytes", d.MaxBytes)
	return nil
}

// detachEnclosureVolume 在**运行期**拆除一个封装卷（卷句柄与元数据已从卷集移除后调用）：
// 回收封印 + 归还并摘除容量池 + 擦除占用区间内容。整条链路 fail-closed 但**尽力而为**
// （任一子步骤失败只告警并继续，避免「删卷接口因清理失败而回滚」）。
//
// 为什么必须回收封印与擦除内容（与过渡层的 links/cleanupWrapperBaseDir 同语义）：
//   - 封印不回收 ⇒ 源区间永久只读（客户端既看不到也写不回，且该区间无法再被复用）；
//   - 内容不擦除 ⇒ 密文/容器残留在源卷（占磁盘；封印解除后以原始形态对客户端可见）。
//     擦除范围 = 本声明在基底卷上的**封印足迹**（正是本卷独占的区间），不会触碰其它数据。
func DetachEnclosureVolume(set *registry.Set, log *slog.Logger, v volume.Volume) {
	if set == nil {
		return
	}
	// **与装配共用同一临界区**（2026-10-15 高风险区审核发现）：拆除的最后一步是**擦除占用区间**
	// （不可逆），而 attach 的「读卷集校验足迹 → 写卷集登记」与之必须互斥。否则「删封装卷 A +
	// 在同一区间新建封装卷 B」并发时，A 的擦除可能落在 B **已写入的新内容**上 ⇒ B 数据被删
	// （且 B 的装配校验当时看到的是「空区间」⇒ 不会察觉）。
	// 代价：擦除最长 30s（见 eraseEnclosureRegion 的 ctx 超时）会阻塞并发的卷装配——正确性优先
	// （建卷是低频操作，而被误擦的数据不可恢复）。
	enclosureAttachMu.Lock()
	defer enclosureAttachMu.Unlock()
	if log == nil {
		log = slog.Default()
	}
	// ① 先取本卷的足迹（用「owner 作用域 + 本卷」重解析，故与调用时序无关且不受同名跨
	// owner 声明干扰）。
	base, rules := enclosureFootprintOf(set, log, v)
	// ② 封印回收：按**移除后**的全 owner 声明集合聚合该基底卷的规则后重设（空 = 清空）。
	// 不能再全量 `Parse(set.All())`：跨 owner 同名卷会按名覆盖（真机实测误擦他人区间）。
	if base != "" {
		baseOwner := v.Owner
		if bv, ok := set.ByNameFor(v.Owner, base); ok {
			baseOwner = bv.Owner
		}
		if serr := reapplyEnclosureSealsForBase(set, nil, baseOwner, base); serr != nil {
			log.Warn("封装卷拆除：剩余声明重解析失败，跳过封印回收", "volume", v.Name, "error", serr)
		}
	}
	// ③ 容量池：已确认占用归还父链后摘除登记（防「删卷后源卷池永久虚高」）。
	if p := set.PoolFor(v.Owner, v.Name); p != nil {
		p.ReleaseCommitted(p.Usage())
		set.SetPoolFor(v.Owner, v.Name, nil)
	}
	// ④ 擦除占用区间内容。
	if base != "" {
		eraseEnclosureRegion(set, log, v, base, rules)
	}
}

// enclosureFootprintOf 解析卷在基底卷上的封印足迹（卷可能已从卷集移除：用「当前集合 + 本卷」
// 重解析）。失败返回空串（调用方跳过清理）。
func enclosureFootprintOf(set *registry.Set, log *slog.Logger, v volume.Volume) (base string, rules []string) {
	decls, err := parseOwnerScope(set, v.Owner, &v)
	if err != nil {
		log.Warn("封装卷拆除：声明重解析失败，跳过区间清理", "volume", v.Name, "error", err)
		return "", nil
	}
	d, ok := declByName(decls, v.Name)
	if !ok {
		return "", nil
	}
	base, rs, ferr := volenclosure.EffectiveFootprint(d, decls)
	if ferr != nil {
		log.Warn("封装卷拆除：足迹解析失败，跳过区间清理", "volume", v.Name, "error", ferr)
		return "", nil
	}
	for _, r := range rs {
		rules = append(rules, r.Path)
	}
	return base, rules
}

// eraseEnclosureRegion 擦除封装卷在源卷上的独占区间（footprint 各路径下的全部内容）。经
// **特权源视图**删除（不受封印影响）；任一步失败即告警保留（fail-closed 不误删其它数据）。
func eraseEnclosureRegion(set *registry.Set, log *slog.Logger, v volume.Volume, base string, rules []string) {
	src, serr := volenclosure.SourceFSFor(set, v.Owner, volenclosure.Decl{Vol: v.Name, Source: base})
	if serr != nil {
		log.Warn("封装卷拆除：取源特权视图失败，跳过内容清理", "volume", v.Name, "base", base, "error", serr)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, rel := range rules {
		if rel == "" {
			continue // 整卷封装：不擦（会把源卷全部数据删掉；由运维自行处置）
		}
		if derr := deleteFSContents(ctx, src, rel); derr != nil {
			log.Warn("封装卷拆除：占用区间内容清理失败（可能有残留，重建同区间会继承残留）",
				"volume", v.Name, "base", base, "path", rel, "error", derr)
			continue
		}
		if derr := src.Delete(ctx, rel); derr != nil {
			log.Info("封装卷拆除：移除空区间目录失败（重建同区间不受影响）",
				"volume", v.Name, "base", base, "path", rel, "error", derr)
		}
	}
}

// applyEnclosureSealsFor 把**给定声明集合**推导出的封印整体重设到 base 卷上（幂等：规则集合
// 恒等于当前声明集合的推导结果，空集合 = 清空封印）。
func applyEnclosureSealsFor(set *registry.Set, decls []volenclosure.Decl, owner, base string) error {
	byVol, err := volenclosure.SealsByBaseVolume(decls)
	if err != nil {
		return err
	}
	rules := byVol[base]
	actualOwner := owner
	if v, ok := set.ByNameFor(owner, base); ok {
		actualOwner = v.Owner
	}
	return applySealsToResolvedBase(set, actualOwner, base, rules)
}

// applySealsToResolvedBase 把规则整体重设到已解析的基底卷（本地根或外部后端），空规则 = 清空。
func applySealsToResolvedBase(set *registry.Set, baseOwner, base string, rules []storage.SealRule) error {
	if rt := set.RootFor(baseOwner, base); rt != nil {
		if serr := rt.SetSeals(rules); serr != nil {
			return fmt.Errorf("向源卷 %q 注入封印失败（fail-closed）: %w", base, serr)
		}
		return nil
	}
	be := set.ExternalFor(baseOwner, base)
	if be == nil {
		if len(rules) == 0 {
			return nil // 已摘除的卷 + 无规则：无需处理
		}
		return fmt.Errorf("封装卷的有效源卷 %q 未装配（既无本地根也无外部后端）：无法注入封印", base)
	}
	return set.ReplaceExternalFor(baseOwner, base, volenclosure.ApplyBackendSeals(be, rules))
}

// reapplyEnclosureSealsForBase 按**全 owner 作用域**聚合基底卷上的封印规则并重设（幂等全量替换）。
//
// 不能只聚合本 owner：多个 owner 的同名/不同名封装卷可共享同一全局源卷（如 default），
// 每次 attach/detach 都须把该基底卷上所有 owner 的声明规则并集作为最终封印集。
// `extra` 是尚未进入卷集（attach）或刚被移除（detach）的本卷；函数内部按 owner 作用域把它
// 仅并入对应作用域，避免同名跨 owner 串声明。
func reapplyEnclosureSealsForBase(set *registry.Set, extra *volume.Volume, baseOwner, baseName string) error {
	rules, err := aggregateSealsForBase(set, extra, baseOwner, baseName)
	if err != nil {
		return err
	}
	return applySealsToResolvedBase(set, baseOwner, baseName, rules)
}

// aggregateSealsForBase 汇总全 owner 作用域中落在物理基底卷 (baseOwner,baseName) 上的封印规则。
func aggregateSealsForBase(set *registry.Set, extra *volume.Volume, baseOwner, baseName string) ([]storage.SealRule, error) {
	targetKey := volume.VolumeInstanceKey(baseOwner, baseName)
	var out []storage.SealRule
	seen := map[storage.SealRule]bool{}
	for _, owner := range sealScopeOwners(set, extra) {
		rules, err := ownerSealsForBase(set, extra, owner, targetKey)
		if err != nil {
			return nil, err
		}
		for _, r := range rules {
			if seen[r] {
				continue
			}
			seen[r] = true
			out = append(out, r)
		}
	}
	return out, nil
}

// ownerSealsForBase 汇总单个 owner 作用域中落到物理基底卷 targetKey 上的规则。
func ownerSealsForBase(set *registry.Set, extra *volume.Volume, owner, targetKey string) ([]storage.SealRule, error) {
	decls, err := parseOwnerScope(set, owner, extra)
	if err != nil {
		return nil, err
	}
	var out []storage.SealRule
	for _, d := range decls {
		base, rules, ferr := volenclosure.EffectiveFootprint(d, decls)
		if ferr != nil {
			return nil, ferr
		}
		bv, ok := set.ByNameFor(owner, base)
		if !ok || volume.VolumeInstanceKey(bv.Owner, bv.Name) != targetKey {
			continue
		}
		out = append(out, rules...)
	}
	return out, nil
}

// sealScopeOwners 返回参与声明聚合的 owner 作用域列表（全局 + 各用户 owner + extra 的 owner）。
func sealScopeOwners(set *registry.Set, extra *volume.Volume) []string {
	owners := []string{""}
	seen := map[string]bool{"": true}
	if set != nil {
		for _, v := range set.All() {
			if v.Owner == "" || seen[v.Owner] {
				continue
			}
			seen[v.Owner] = true
			owners = append(owners, v.Owner)
		}
	}
	if extra != nil && extra.Owner != "" && !seen[extra.Owner] {
		owners = append(owners, extra.Owner)
	}
	return owners
}

// ownerScopeVolumes 返回某 owner 的声明命名空间：全局卷 + 本人用户卷（可附带一个尚未入集/已
// 移出卷集的 extra；同 (owner,name) 已存在时不重复追加）。
func ownerScopeVolumes(set *registry.Set, owner string, extra *volume.Volume) []volume.Volume {
	if set == nil {
		return nil
	}
	all := set.All()
	out := make([]volume.Volume, 0, len(all)+1)
	extraIncluded := false
	for _, v := range all {
		if v.Owner != "" && (owner == "" || v.Owner != owner) {
			continue
		}
		if extra != nil && v.Owner == extra.Owner && v.Name == extra.Name {
			extraIncluded = true
		}
		out = append(out, v)
	}
	if extra != nil && !extraIncluded && (extra.Owner == "" || (owner != "" && extra.Owner == owner)) {
		out = append(out, *extra)
	}
	return out
}

// parseOwnerScope 在 owner 命名空间内解析封装声明（同名跨 owner 不互相覆盖）。
func parseOwnerScope(set *registry.Set, owner string, extra *volume.Volume) ([]volenclosure.Decl, error) {
	return volenclosure.Parse(ownerScopeVolumes(set, owner, extra))
}

// OwnerScopeDecls 导出 owner 作用域声明解析（供删除引用检查等调用方复用同一口径）。
func OwnerScopeDecls(set *registry.Set, owner string) ([]volenclosure.Decl, error) {
	return parseOwnerScope(set, owner, nil)
}

// validateCrossOwnerFootprintOverlap 校验新声明的物理封印足迹不与其它 owner 的声明重叠
// （同名不同 owner 不能绕过同基底卷的互斥占用约束）。
func validateCrossOwnerFootprintOverlap(set *registry.Set, v volume.Volume, d volenclosure.Decl, decls []volenclosure.Decl) error {
	newBase, newRules, err := volenclosure.EffectiveFootprint(d, decls)
	if err != nil {
		return err
	}
	newBV, ok := set.ByNameFor(v.Owner, newBase)
	if !ok {
		return nil // 后续装配步骤会给出源卷未装配错误
	}
	newKey := volume.VolumeInstanceKey(newBV.Owner, newBV.Name)
	newPaths := sealRulePaths(newRules)
	for _, owner := range otherUserOwners(set, v.Owner) {
		if err := ownerFootprintOverlap(set, owner, newKey, newPaths, d.Vol, v.Owner, newBV.Name); err != nil {
			return err
		}
	}
	return nil
}

// otherUserOwners 返回集合中除 exclude 外的非空 owner（按首次出现顺序去重）。
func otherUserOwners(set *registry.Set, exclude string) []string {
	seen := map[string]bool{"": true, exclude: true}
	var out []string
	for _, vv := range set.All() {
		if vv.Owner == "" || seen[vv.Owner] {
			continue
		}
		seen[vv.Owner] = true
		out = append(out, vv.Owner)
	}
	return out
}

// ownerFootprintOverlap 检查 owner 作用域中是否有声明落到 targetKey 且与 newPaths 重叠。
func ownerFootprintOverlap(set *registry.Set, owner, targetKey string, newPaths []string,
	newVol, newOwner, baseName string) error {
	otherDecls, perr := parseOwnerScope(set, owner, nil)
	if perr != nil {
		return perr
	}
	for _, od := range otherDecls {
		base, rules, ferr := volenclosure.EffectiveFootprint(od, otherDecls)
		if ferr != nil {
			return ferr
		}
		bv, bok := set.ByNameFor(owner, base)
		if !bok || volume.VolumeInstanceKey(bv.Owner, bv.Name) != targetKey {
			continue
		}
		if volenclosure.PathsOverlapAny(newPaths, sealRulePaths(rules)) {
			return fmt.Errorf("%w: 卷 %q（owner=%s）与卷 %q（owner=%s）在基底卷 %q 上封印足迹重叠",
				volenclosure.ErrFootprintOverlap, newVol, newOwner, od.Vol, owner, baseName)
		}
	}
	return nil
}

// sealRulePaths 提取规则的路径集合（供跨 owner 足迹重叠判定）。
func sealRulePaths(rules []storage.SealRule) []string {
	out := make([]string, 0, len(rules))
	for _, r := range rules {
		out = append(out, r.Path)
	}
	return out
}

// inheritEnclosurePool 让新声明的容量池继承**有效源卷池**（默认仅受源卷约束，配 max_bytes
// 双重约束）——与装配期 `inheritPools` 同口径，链式嵌套下自然逐层聚合到基底池。
func inheritEnclosurePool(set *registry.Set, decls []volenclosure.Decl, owner string, d volenclosure.Decl) {
	baseVol, _ := volenclosure.EffectiveTarget(d, decls)
	actualOwner := owner
	if v, ok := set.ByNameFor(owner, baseVol); ok {
		actualOwner = v.Owner
	}
	srcPool := set.PoolFor(actualOwner, baseVol)
	if srcPool == nil {
		return // 源卷无池（未纳管）：不阻塞（与装配期一致）
	}
	set.SetPoolFor(owner, d.Vol, quota.NewPoolWithParent(srcPool, d.MaxBytes))
}

// declByName 按卷名查声明。
func declByName(decls []volenclosure.Decl, name string) (volenclosure.Decl, bool) {
	for _, d := range decls {
		if d.Vol == name {
			return d, true
		}
	}
	return volenclosure.Decl{}, false
}

// extraTargetStr 从卷 Extra 读用户面 target 字段（nil 安全）。
func extraTargetStr(extra map[string]any) string {
	if extra == nil {
		return ""
	}
	s, _ := extra[nestedTargetKey].(string)
	return s
}

// SealedAt 判定 volName 卷上 rootRel（**卷根相对键**，如 `<owner>/user/<rel>`）是否
// 落在封装封印区间内：命中返回可 `errors.Is(err, storage.ErrSealed)` 归因的错误（调用方映射
// 403/409）；未命中/未装配 → nil。
//
// 用途：**不走卷 FS 的旁路写面**——最典型是 S3 预签名直传（客户端直连对象存储，绕过一切 FS
// 装饰器与 storage.Root 封印，服务端看不到那次写 ⇒ 只能在签发期拦）。其余写面（DAV / S3 /
// S3 multipart / 版本恢复 / sync / 路由 / 转存）都经 storage.Root（本地卷）或后端 FS（外部卷，
// 封印在装配处套 SealFS）⇒ 封印天然生效，无需逐面判定。
func SealedAt(set *registry.Set, volName, rootRel string) error {
	if set == nil {
		return nil
	}
	v, ok := volume.FindUniqueVolumeByName(set.All(), volName)
	if !ok {
		return nil
	}
	return SealedAtFor(set, v.Owner, volName, rootRel)
}

// SealedAtFor 按 owner 命名空间判定卷上 rootRel 是否落在封装封印区间内。
func SealedAtFor(set *registry.Set, owner, volName, rootRel string) error {
	if set == nil || volName == "" || rootRel == "" {
		return nil
	}
	if rt := set.RootFor(owner, volName); rt != nil {
		return storage.SealError(rt.SealAt(rootRel), rootRel, true)
	}
	if be := set.ExternalFor(owner, volName); be != nil {
		return storage.SealError(volenclosure.SealedAt(be, rootRel), rootRel, true)
	}
	return nil
}

// deleteFSContents 递归删除 FS 路径下的全部内容（自底向上：先删子项内容，再删子目录）。
// 路径不存在/不可列 → 视为无内容返回 nil（调用方随后按需 Delete 判定）。任一删除失败 →
// 返回错误（fail-closed：不静默丢目录，调用方记录残留待人工清理）。
func deleteFSContents(ctx context.Context, fsys syncpkg.FS, path string) error {
	entries, err := fsys.ListDir(ctx, path)
	if err != nil {
		return nil // 路径不存在/不可列 → 无内容（父目录删除由调用方判定）。
	}
	for _, e := range entries {
		child := e.Name
		if path != "" {
			child = path + "/" + e.Name
		}
		if e.IsDir {
			if derr := deleteFSContents(ctx, fsys, child); derr != nil {
				return derr
			}
			if err := fsys.Delete(ctx, child); err != nil {
				return err
			}
			continue
		}
		if err := fsys.Delete(ctx, child); err != nil {
			return err
		}
	}
	return nil
}
