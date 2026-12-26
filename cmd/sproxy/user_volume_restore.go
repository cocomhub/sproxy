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
// **启动非阻塞（2026-12-27）**：远程加密卷（secretdata over 网盘）重启恢复可能因首次/中断
// 扫描耗时数分钟，若同步恢复会阻塞整个服务启动。现改为：
//  1. 同步阶段：读 store 列出待恢复卷 → 观察者标记 `scanning`（API/UI 提示扫描中）；
//  2. 后台 goroutine：按依赖分轮恢复（construction 可能做长扫描；可被 ctx 取消；扫描进度
//     写审计 WAL 作用域、`.scan` 检查点支持重启续扫）；
//  3. 单卷失败跳过 + 告警并标 disabled；其余卷继续恢复；全部结束后关闭 done 通道。
//
// 数据面此时尚未注册该卷（写/读请求 fail-closed 被拒），扫描完成后才 AddExternalVolume
// 对外可用；同步任务恢复通过 syncmgr 的 `RecoverAfter` 等 done 通道，避免卷未就绪时误跑。

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/server/uservolume"

	serverenclosure "github.com/cocomhub/sproxy/pkg/server/enclosure"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/enclosure"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
	"github.com/cocomhub/sproxy/pkg/volume/secrets"
)

// restoreObserver 是可选的「装配状态」观察者（nil 字段安全）：装配层用它把每个用户卷的
// 成功/失败/扫描中状态同步给 API（`GET /api/volumes/user` 的 state/reason），避免「记录
// 存在但不可用」只在启动日志里出现（2026-12-05 生产实测：`vault` 因源路径冲突静默不可用）。
type restoreObserver struct {
	failed   func(owner, name, reason string)
	ok       func(owner, name string)
	scanning func(owner, name string)
}

// restoreUserVolumesAsync 同步扫描 store 并标记待恢复卷为 scanning，随后**后台**执行恢复。
// 返回的 done 通道在全部待恢复卷处理完（成功/失败/跳过）后关闭；store.ScanRestore 本身失败
// 返回 error（同步失败，由调用方告警降级）。
func restoreUserVolumesAsync(ctx context.Context, auditSvc *audit.Service, set *registry.Set,
	store *uservolume.Store, log *slog.Logger, obs ...restoreObserver) (<-chan struct{}, error) {
	if set == nil || store == nil {
		return nil, nil
	}
	uvs, err := store.ScanRestore()
	if err != nil {
		return nil, err
	}
	warnOpenACLUserVolumes(uvs, log)
	onFailed, onOK, onScanning := bindRestoreObserver(obs)
	pending := make([]uservolume.Volume, 0, len(uvs))
	for _, uv := range uvs {
		// 已在 config.yaml 声明的同名卷以配置为准（同步阶段直接标 ok，不进扫描队列）。
		if _, exists := set.ByNameFor("", uv.Name); exists {
			log.Info("用户卷已在配置中定义 ⇒ 跳过持久化记录的恢复（以配置为准，不重复注册）",
				"volume", uv.Name, "owner", uv.Owner)
			onOK(uv.Owner, uv.Name)
			continue
		}
		onScanning(uv.Owner, uv.Name)
		pending = append(pending, uv)
	}
	if len(pending) == 0 {
		return nil, nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		started := time.Now()
		run := &restoreRun{auditSvc: auditSvc, set: set, store: store, log: log,
			markFailed: onFailed, markOK: onOK}
		n := run.list(ctx, pending)
		log.Info("用户卷后台恢复完成", "volumes", n, "pending", len(pending), "elapsed", time.Since(started).String())
	}()
	return done, nil
}

// restoreRun 是一次用户卷恢复的上下文与回调（拆出以控恢复循环认知复杂度）。
type restoreRun struct {
	auditSvc   *audit.Service
	set        *registry.Set
	store      *uservolume.Store
	log        *slog.Logger
	markFailed func(owner, name, reason string)
	markOK     func(owner, name string)
}

// list 是该次恢复的循环主体。
func (r *restoreRun) list(ctx context.Context, uvs []uservolume.Volume) int {
	restored := 0
	pending := uvs
	for {
		var next []uservolume.Volume
		progressed, n := r.round(ctx, pending, &next, restored)
		restored = n
		if len(next) == 0 {
			return restored
		}
		if !progressed {
			// 无进展：剩余卷源卷不可恢复（被跳过/缺失）→ 逐个落位（单卷失败即告警跳过），
			// 避免死循环（兼容旧行为，装配容忍单盘坏）。
			return r.sequential(ctx, next, restored)
		}
		pending = next
	}
}

// round 处理一轮依赖恢复：返回（是否有进展，累计成功数），未就绪源卷的卷拷入 next。
func (r *restoreRun) round(ctx context.Context, pending []uservolume.Volume, next *[]uservolume.Volume, restored int) (bool, int) {
	progressed := false
	for _, uv := range pending {
		if ctx.Err() != nil {
			// 关闭/取消：未恢复卷保持 scanning 状态不可服务（进程即将退出，无影响）。
			return progressed, restored
		}
		base, _, nested := splitNestedUVTarget(uv)
		if nested && !setVolumeReadyFor(r.set, uv.Owner, base) {
			*next = append(*next, uv) // 源卷未就绪 → 暂缓本轮（依赖后置）。
			continue
		}
		if restoreOneUserVolume(ctx, r.auditSvc, r.set, r.store, r.log, uv, r.markFailed, r.markOK) {
			restored++
		}
		progressed = true
	}
	return progressed, restored
}

// sequential 是无进展轮的兜底：逐卷尝试恢复（单卷失败跳过，不阻塞其它卷）。
func (r *restoreRun) sequential(ctx context.Context, list []uservolume.Volume, restored int) int {
	for _, uv := range list {
		if ctx.Err() != nil {
			return restored
		}
		if restoreOneUserVolume(ctx, r.auditSvc, r.set, r.store, r.log, uv, r.markFailed, r.markOK) {
			restored++
		}
	}
	return restored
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

// setVolumeReadyFor 判定源卷 base 已在 owner 可见命名空间装配（用户维度卷命名空间）。
func setVolumeReadyFor(set *registry.Set, owner, base string) bool {
	if set == nil {
		return false
	}
	_, ok := set.ByNameFor(owner, base)
	return ok
}

func restoreOneUserVolume(ctx context.Context, auditSvc *audit.Service, set *registry.Set,
	store *uservolume.Store, log *slog.Logger, uv uservolume.Volume,
	markFailed func(owner, name, reason string), markOK func(owner, name string)) bool {
	// 存量记录显式拒绝（决策④，2026-10-15）：`type: enclosure` 自 f97e9346a 起不是可写卷类型，
	// 且**历史实现也从不持久化该 type**（翻译层只在内存改写 Type，store 恒存用户面原形态
	// `wrapper 类型 + extra.target`；建卷 API 对该 type 在落盘前即失败）。故正常 store 不会出现
	// 该记录——若出现（人工编辑/外部工具写入），按「明确拒绝并告警」处理，绝不猜测其 wrapper。
	if uv.Type == enclosure.TypeEnclosure {
		log.Warn("用户卷恢复拒绝：type=enclosure 是内部装配机制，不是可持久化卷类型"+
			"（请把该记录改写为 wrapper 类型 + extra.source）", "volume", uv.Name, "owner", uv.Owner)
		markFailed(uv.Owner, uv.Name, "type=enclosure 是内部装配机制，不是可持久化卷类型")
		return false
	}
	// **幂等**（2026-12-04 真实数据）：同名卷若已由 config.yaml 注册，则持久化记录只作历史，
	// 以**配置为准**跳过恢复（此前会走到 AddExternalVolume 撞「卷名必须唯一」⇒ 每次重启一条
	// `用户卷恢复跳过（注册失败）` WARN，实测 3 天 57 次）。
	// 注意判据必须用 `ByName`（卷描述表）而不是 `External`（外部卷句柄表）：
	// 配置卷经 `RegisterStorageVolume` 登记，**不进** `external` 映射 —— 用 `External`
	// 会在生产上漏判（实测：部署后仍出现 1 条同 WARN）。
	// 只跳过「全局配置卷已定义同名」的记录恢复；不同 owner 的同名用户卷各自恢复。
	if _, exists := set.ByNameFor("", uv.Name); exists {
		log.Info("用户卷已在配置中定义 ⇒ 跳过持久化记录的恢复（以配置为准，不重复注册）",
			"volume", uv.Name, "owner", uv.Owner)
		markOK(uv.Owner, uv.Name) // 配置已注册 ⇒ 对用户而言可用
		return true
	}
	base, _, nested := splitNestedUVTarget(uv)
	localTarget := nested && set.HasLocalRoot(base)
	uv.Extra = uservolume.EnsureDefaultSecretSnapshotPath(store.Root(), uv.Owner, uv.Name, uv.Type, uv.Extra, localTarget)
	v := uservolume.VolumeFrom(uv)
	// **owner 必须随 ctx 传入恢复路径**（2026-12-14 部署实测）：用户卷的
	// `secret_url: secrets://default-secrets/<名>` 指向 per-owner 默认 secrets 桶
	// （`<storage_root>/<owner>/meta/secrets/`），解析需要 ctx 中的 owner。卷记录自带 owner，
	// 恢复时它就是唯一正确的身份，直接注入。
	volCtx := secrets.WithOwner(ctx, uv.Owner)
	volCtx = withRestoreScanJournal(volCtx, auditSvc, uv, log)
	tv, nested := serverenclosure.TranslateNestedVolume(v)
	if nested {
		// 封装卷的容量计量经**继承池**（父链聚合到源卷池）+ 持久化计数器（AttachEnclosureVolume
		// 内包 CapacityFS），与本进程内建卷路径同源 ⇒ 重启前后额度口径一致。
		if err := serverenclosure.AttachEnclosureVolume(volCtx, set, log, store.Root(), tv); err != nil {
			log.Warn("用户卷恢复跳过（封装卷装配失败）", "volume", uv.Name, "owner", uv.Owner, "error", err)
			markFailed(uv.Owner, uv.Name, "封装卷装配失败："+err.Error())
			return false
		}
		log.Info("用户卷已恢复", "volume", uv.Name, "owner", uv.Owner, "type", uv.Type, "capacity", uv.Capacity, "enclosure", true)
		markOK(uv.Owner, uv.Name)
		return true
	}
	be, bErr := registry.NewBackend(volCtx, v)
	if bErr != nil {
		log.Warn("用户卷恢复跳过（后端构造失败）", "volume", uv.Name, "owner", uv.Owner, "error", bErr)
		markFailed(uv.Owner, uv.Name, "后端构造失败："+bErr.Error())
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
	opts := []capacity.WrapOption{capacity.WithFSDecoratorKey(volume.VolumeInstanceKey(uv.Owner, uv.Name))}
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
		markFailed(uv.Owner, uv.Name, "注册失败："+aErr.Error())
		return false
	}
	log.Info("用户卷已恢复", "volume", uv.Name, "owner", uv.Owner, "type", uv.Type, "capacity", uv.Capacity, "enclosure", false)
	markOK(uv.Owner, uv.Name)
	return true
}

// withRestoreScanJournal 为 secretdata 卷恢复挂上审计 WAL 扫描进度作用域（失败仅告警）。
func withRestoreScanJournal(ctx context.Context, auditSvc *audit.Service, uv uservolume.Volume, log *slog.Logger) context.Context {
	if auditSvc == nil || uv.Type != volume.TypeSecretdata {
		return ctx
	}
	j, err := secretdata.OpenAuditScanJournal(ctx, auditSvc, uv.Owner, uv.Name)
	if err != nil {
		if log != nil {
			log.Warn("用户卷扫描审计作用域打开失败（仅告警，扫描继续）",
				"volume", uv.Name, "owner", uv.Owner, "error", err)
		}
		return ctx
	}
	if j == nil {
		return ctx
	}
	return volume.WithScanJournal(ctx, j)
}

// splitNestedUVTarget 从 UserVolume.Extra 解析嵌套封装 target（`<卷>/<子目录>`）的**源卷段**
// （依赖排序只需源卷名）。非嵌套 / 无 target → ok=false。
func splitNestedUVTarget(uv uservolume.Volume) (base, subdir string, ok bool) {
	target, _ := uv.Extra["target"].(string)
	return serverenclosure.ParseNestedTarget(target)
}

// bindRestoreObserver 把（可选的）观察者解包成 nil-safe 回调（拆出来以控制认知复杂度）。
func bindRestoreObserver(obs []restoreObserver) (failed func(owner, name, reason string), ok func(owner, name string), scanning func(owner, name string)) {
	var raw restoreObserver
	if len(obs) > 0 {
		raw = obs[0]
	}
	failed = func(owner, name, reason string) {
		if raw.failed != nil {
			raw.failed(owner, name, reason)
		}
	}
	ok = func(owner, name string) {
		if raw.ok != nil {
			raw.ok(owner, name)
		}
	}
	scanning = func(owner, name string) {
		if raw.scanning != nil {
			raw.scanning(owner, name)
		}
	}
	return failed, ok, scanning
}
