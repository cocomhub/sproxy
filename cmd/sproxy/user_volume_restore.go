// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// user_volume_restore.go 是用户卷重启恢复装配（U4）：装配层扫描 `<storage_root>/<owner>/meta/volume/`
// 恢复用户卷到 registry.Set（运行时外部卷），供同步任务工厂查询。
//
// 与 baidupcs 系统盘（volumes[] type=baidupcs，装配期静态）互补：用户卷是 per-owner 动态卷
// （U3 管理 API 创建），重启后需经 store.ScanRestore 恢复进 Set.external——否则同步任务
// 工厂查 Set.External(volume) 会 miss 已持久化的用户卷。
//
// 单卷恢复失败（后端构造错误/凭据失效）→ 该卷跳过 + 告警，其余卷继续恢复（仿 baidupcs
// 装配容忍单盘坏）；不整体失败。

import (
	"context"
	"log/slog"
	"path/filepath"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"

	serverenclosure "github.com/cocomhub/sproxy/pkg/server/enclosure"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/enclosure"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secrets"
)

// restoreUserVolumes 扫描全部 owner 的用户卷并恢复进 set（运行时外部卷注册）。单卷失败
// 跳过 + 告警；store 扫描本身失败 → 返回错误（装配 fail-closed）。
//
// **依赖排序（阶段 2 迁移后仍需要）**：嵌套封装卷（enclosure）的装配需要其源卷已登记进卷集
// （`enclosure.SourceFS` 取源特权视图）。原实现依赖 ScanRestore 的 (owner,name) 序，源卷名序在
// 封装卷之后时装配早失败。故按依赖分轮：每轮只恢复「源卷已就绪」的卷，无进展轮对剩余卷逐卷
// 落旧行为（单卷跳过 + 告警，避免死循环）。
// restoreObserver 是可选的「装配状态」观察者（nil 字段安全）：装配层用它把每个用户卷的
// 成功/失败原因同步给 API（`GET /api/volumes/user` 的 state/reason），避免「记录存在但不可用」
// 只在启动日志里出现（2026-12-05 生产实测：`vault` 因源路径冲突静默不可用）。
type restoreObserver struct {
	failed func(name, reason string)
	ok     func(name string)
}

func restoreUserVolumes(set *registry.Set, store *uservolume.Store, log *slog.Logger, obs ...restoreObserver) error {
	if set == nil || store == nil {
		return nil // 防御：未装配卷集合/用户卷 store 时不恢复
	}
	uvs, err := store.ScanRestore()
	if err != nil {
		return err
	}
	// 存量卷 ACL 可观测性（2026-10-15 代码审核 A 轮发现）：S1 的「用户卷强制 owner-only ACL」
	// 只在**创建/恢复时注入**；**旧 store 文件无 acl 字段** ⇒ 读回零值 ACL（Mode=="" =
	// 默认开放）⇒ 该卷对**任意 owner** 可枚举/可写，而此前**无任何提示**（静默 ✗）。
	warnOpenACLUserVolumes(uvs, log)
	onFailed, onOK := bindRestoreObserver(obs)
	pending := uvs
	for {
		var next []uservolume.Volume
		progress := restoreReadyRound(set, store, log, pending, &next, onFailed, onOK)
		if len(next) == 0 {
			return nil
		}
		if !progress {
			// 无进展：剩余卷源卷不可恢复（被跳过/缺失）→ 逐个落位（单卷失败即告警跳过），
			// 避免死循环（兼容旧行为，装配容忍单盘坏）。
			for _, uv := range next {
				restoreOneUserVolume(set, store, log, uv, onFailed, onOK)
			}
			return nil
		}
		pending = next
	}
}

// restoreReadyRound 处理一轮依赖恢复：把「源卷已就绪」的卷恢复进 set，源卷未就绪（嵌套依赖）
// 的卷放入 next 待下轮。返回本轮是否有进展（任一卷被处理）。
func restoreReadyRound(set *registry.Set, store *uservolume.Store, log *slog.Logger, pending []uservolume.Volume, next *[]uservolume.Volume, markFailed func(name, reason string), markOK func(name string)) bool {
	progress := false
	for _, uv := range pending {
		base, _, nested := splitNestedUVTarget(uv)
		if nested && !setVolumeReady(set, base) {
			*next = append(*next, uv) // 源卷未就绪 → 暂缓本轮（依赖后置）。
			continue
		}
		restoreOneUserVolume(set, store, log, uv, markFailed, markOK)
		progress = true
	}
	return progress
}

// warnOpenACLUserVolumes 汇总告警「ACL 未收紧（默认开放）」的存量用户卷。
//
// 判据与 `volume.Authorize` 同源：非 `ModeAllow`（零值/ModeDeny）即「默认开放 + 黑名单」语义
// ⇒ 对任意 owner 放行；即 ModeAllow 但白名单为空也同样无有效授权（属配置异常）。
// 单条聚合日志（数量 + 前若干个卷名），避免多卷部署启动刷屏。
func warnOpenACLUserVolumes(uvs []uservolume.Volume, log *slog.Logger) {
	if log == nil || len(uvs) == 0 {
		return
	}
	var open []string
	for _, uv := range uvs {
		if uv.ACL.Mode == volume.ModeAllow && len(uv.ACL.Owners) > 0 {
			continue // 已按 owner-only 收紧（新建/恢复路径注入）
		}
		open = append(open, uv.Owner+"/"+uv.Name)
	}
	if len(open) == 0 {
		return
	}
	sample := open
	if len(sample) > 5 {
		sample = sample[:5]
	}
	log.Warn("存量用户卷 ACL 未收紧（默认开放：任意 owner 可枚举/写）——建议显式配置 ACL 或重建为 owner-only",
		"count", len(open), "sample", sample)
}

// setVolumeReady 判定源卷 base 已装配进 set（封装卷装配依赖其存在）。
func setVolumeReady(set *registry.Set, base string) bool {
	_, ok := set.ByName(base)
	return ok
}

// restoreOneUserVolume 恢复单卷：**嵌套封装卷**（用户面 target 语法）经装配层翻译出封装声明
// 词汇后走 `serverenclosure.AttachEnclosureVolume`（声明校验 + 封印注入 + 容量池继承 + 后端构造一体；
// 卷描述 Type 保持 wrapper 类型），其余类型维持 `registry.NewBackend` + CapacityFS 计数器包装。
//
// 翻译与建卷路径共用 `serverenclosure.TranslateNestedVolume`（单一实现）；持久化仍是原形态
// （store 字节零变化：同一份 store 在迁移前后都能恢复）。返回是否恢复成功（false = 单卷跳过，
// 不阻塞其余卷）。
func restoreOneUserVolume(set *registry.Set, store *uservolume.Store, log *slog.Logger, uv uservolume.Volume, markFailed func(name, reason string), markOK func(name string)) bool {
	// 存量记录显式拒绝（决策④，2026-10-15）：`type: enclosure` 自 f97e9346a 起不是可写卷类型，
	// 且**历史实现也从不持久化该 type**（翻译层只在内存改写 Type，store 恒存用户面原形态
	// `wrapper 类型 + extra.target`；建卷 API 对该 type 在落盘前即失败）。故正常 store 不会出现
	// 该记录——若出现（人工编辑/外部工具写入），按「明确拒绝并告警」处理，绝不猜测其 wrapper。
	if uv.Type == enclosure.TypeEnclosure {
		log.Warn("用户卷恢复拒绝：type=enclosure 是内部装配机制，不是可持久化卷类型"+
			"（请把该记录改写为 wrapper 类型 + extra.source）", "volume", uv.Name, "owner", uv.Owner)
		return false
	}
	// **幂等**（2026-12-04 真实数据）：同名卷若已由 config.yaml 注册，则持久化记录只作历史，
	// 以**配置为准**跳过恢复（此前会走到 AddExternalVolume 撞「卷名必须唯一」⇒ 每次重启一条
	// `用户卷恢复跳过（注册失败）` WARN，实测 3 天 57 次）。
	// 注意判据必须用 `ByName`（卷描述表）而不是 `External`（外部卷句柄表）：
	// 配置卷经 `RegisterStorageVolume` 登记，**不进** `external` 映射 —— 用 `External`
	// 会在生产上漏判（实测：部署后仍出现 1 条同 WARN）。
	if _, exists := set.ByName(uv.Name); exists {
		log.Info("用户卷已在配置中定义 ⇒ 跳过持久化记录的恢复（以配置为准，不重复注册）",
			"volume", uv.Name, "owner", uv.Owner)
		markOK(uv.Name) // 配置已注册 ⇒ 对用户而言可用
		return true
	}
	base, _, nested := splitNestedUVTarget(uv)
	localTarget := nested && set.HasLocalRoot(base)
	uv.Extra = uservolume.EnsureDefaultSecretSnapshotPath(store.Root(), uv.Owner, uv.Name, uv.Type, uv.Extra, localTarget)
	v := uservolume.VolumeFrom(uv)
	// **owner 必须随 ctx 传入恢复路径**（2026-12-14 部署实测）：用户卷的
	// `secret_url: secrets://default-secrets/<名>` 指向 per-owner 默认 secrets 桶
	// （`<storage_root>/<owner>/meta/secrets/`），解析需要 ctx 中的 owner。创建路径
	// （`POST /api/volumes/user`）已注入 `secrets.WithOwner`，但恢复路径用裸
	// `context.Background()` ⇒ 这类卷**重启后永远装配失败**（state=disabled，重启前
	// 明明可用），错误文案甚至反向建议“改用带身份的建卷请求”。卷记录自带 owner，
	// 恢复时它就是唯一正确的身份，直接注入。
	ctx := secrets.WithOwner(context.Background(), uv.Owner)
	tv, nested := serverenclosure.TranslateNestedVolume(v)
	if nested {
		// 封装卷的容量计量经**继承池**（父链聚合到源卷池）+ 持久化计数器（AttachEnclosureVolume
		// 内包 CapacityFS），与本进程内建卷路径同源 ⇒ 重启前后额度口径一致。
		if err := serverenclosure.AttachEnclosureVolume(ctx, set, log, store.Root(), tv); err != nil {
			log.Warn("用户卷恢复跳过（封装卷装配失败）", "volume", uv.Name, "owner", uv.Owner, "error", err)
			markFailed(uv.Name, "封装卷装配失败："+err.Error())
			return false
		}
		log.Info("用户卷已恢复", "volume", uv.Name, "owner", uv.Owner, "type", uv.Type, "capacity", uv.Capacity, "enclosure", true)
		markOK(uv.Name)
		return true
	}
	be, bErr := registry.NewBackend(ctx, v)
	if bErr != nil {
		log.Warn("用户卷恢复跳过（后端构造失败）", "volume", uv.Name, "owner", uv.Owner, "error", bErr)
		markFailed(uv.Name, "后端构造失败："+bErr.Error())
		return false
	}
	// C2 卷级计数：包 CapacityFS。计数器是**唯一实现**（分片日志账本，建在**原始**卷 FS 上
	// ⇒ 不自记账、跨进程正确、重启从已占用起算）。限额 = 元数据里的**生效上限**
	// （创建/重建时经 `capacity.LoadVolumeLimit` 处理 F6 继承后落库）。
	statePath := capacity.VolumeLimitPath(store.Root(), uv.Owner, uv.Name)
	baselineUsed := capacity.LoadVolumeUsed(statePath)
	// 账本落点：secretdata（加密卷）按**底层本地性**（探测在 WrapStorageVolume 内部）——
	// 本地 ⇒ 落**节点本地**明文目录（写卷 FS 上会被加密成随机内容分块，污染卷物理布局）；
	// 共享 ⇒ 账本留卷 FS（跨进程正确，配额不被绕过）。与建卷路径同口径。
	opts := []capacity.WrapOption{}
	if uv.Type == volume.TypeSecretdata {
		opts = append(opts, capacity.WithLedgerDirIfLocal(
			filepath.Join(store.Root(), uv.Owner, "meta", "quota", uv.Name)))
	}
	be = capacity.WrapStorageVolume(uv.Name, be, nil, nil, uv.Capacity, baselineUsed, opts...)
	if lerr := capacity.WriteVolumeState(statePath, uv.Capacity, baselineUsed); lerr != nil {
		log.Warn("用户卷状态持久化失败（重建将无法继承上限/用量）", "volume", uv.Name, "owner", uv.Owner, "error", lerr)
	}
	if aErr := set.AddExternalVolume(v, be); aErr != nil {
		log.Warn("用户卷恢复跳过（注册失败）", "volume", uv.Name, "owner", uv.Owner, "error", aErr)
		_ = be.Close()
		markFailed(uv.Name, "注册失败："+aErr.Error())
		return false
	}
	log.Info("用户卷已恢复", "volume", uv.Name, "owner", uv.Owner, "type", uv.Type, "capacity", uv.Capacity, "enclosure", false)
	markOK(uv.Name)
	return true
}

// splitNestedUVTarget 从 UserVolume.Extra 解析嵌套封装 target（`<卷>/<子目录>`）的**源卷段**
// （依赖排序只需源卷名）。非嵌套 / 无 target → ok=false。
func splitNestedUVTarget(uv uservolume.Volume) (base, subdir string, ok bool) {
	target, _ := uv.Extra["target"].(string)
	return serverenclosure.ParseNestedTarget(target)
}

// bindRestoreObserver 把（可选的）观察者解包成 nil-safe 回调（拆出来以控制认知复杂度）。
func bindRestoreObserver(obs []restoreObserver) (failed func(name, reason string), ok func(name string)) {
	var rawFailed func(name, reason string)
	var rawOK func(name string)
	if len(obs) > 0 {
		rawFailed, rawOK = obs[0].failed, obs[0].ok
	}
	failed = func(name, reason string) {
		if rawFailed != nil {
			rawFailed(name, reason)
		}
	}
	ok = func(name string) {
		if rawOK != nil {
			rawOK(name)
		}
	}
	return failed, ok
}
