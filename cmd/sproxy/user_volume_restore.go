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
	"sync"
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
	// retryBase/retryMax 仅测试注入短退避（0 ⇒ 生产默认 30s / 10m）。
	retryBase time.Duration
	retryMax  time.Duration
}

// restoreMaxParallel 是启动后台恢复单个卷的最大并发数（限流：避免多卷同时扫描
// 触发远端限流；同时避免一个慢卷阻塞其它健康卷恢复与同步任务）。
const restoreMaxParallel = 4

// 启动恢复失败的后台自动重试退避（30s 起倍增封顶 10m；仅对记录仍存在且未注册的卷）。
const (
	defaultRestoreRetryBase = 30 * time.Second
	defaultRestoreRetryMax  = 10 * time.Minute
)

type restoreGate struct {
	once sync.Once
	ch   chan struct{}
}

func (g *restoreGate) close() {
	if g != nil {
		g.once.Do(func() { close(g.ch) })
	}
}

func restoreGateKey(owner, name string) string {
	return owner + "\x00" + name
}

// userVolumeRestore 是后台用户卷恢复的句柄：done 在全部卷处理完后关闭；
// gate(owner, name) 返回该卷单独的完成通道（非待恢复卷 ⇒ nil，不等待）。
type userVolumeRestore struct {
	done     <-chan struct{}
	gates    map[string]*restoreGate
	retryWG  sync.WaitGroup
	retrySem chan struct{}
}

// wait 返回某 (owner, 卷名) 的恢复完成通道（nil = 无需等待）。
func (r *userVolumeRestore) wait(owner, name string) <-chan struct{} {
	if r == nil || r.gates == nil {
		return nil
	}
	if g := r.gates[restoreGateKey(owner, name)]; g != nil {
		return g.ch
	}
	return nil
}

// waitShutdown 等待初始恢复与后台重试循环退出（上限 30s；先 cancel 根 ctx，再调用）。
func (r *userVolumeRestore) waitShutdown(log *slog.Logger) {
	if r == nil {
		return
	}
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	if r.done != nil {
		select {
		case <-r.done:
		case <-timer.C:
			if log != nil {
				log.Warn("等待用户卷后台恢复退出超时（继续关闭；扫描进度取决于 .scan 检查点）")
			}
			return
		}
	}
	retryDone := make(chan struct{})
	go func() {
		r.retryWG.Wait()
		close(retryDone)
	}()
	select {
	case <-retryDone:
	case <-timer.C:
		if log != nil {
			log.Warn("等待用户卷后台重试退出超时（继续关闭）")
		}
	}
}

// restoreRetryPolicy 从观察者可选注入解析重试退避（零值 ⇒ 生产默认）。
func restoreRetryPolicy(obs []restoreObserver) (base, max time.Duration) {
	base, max = defaultRestoreRetryBase, defaultRestoreRetryMax
	if len(obs) == 0 {
		return base, max
	}
	if obs[0].retryBase > 0 {
		base = obs[0].retryBase
	}
	if obs[0].retryMax > 0 {
		max = obs[0].retryMax
	}
	return base, max
}

// nextRestoreRetryDelay 返回第 attempt 次（0 起）重试前等待：base 起倍增封顶 max。
func nextRestoreRetryDelay(attempt int, base, max time.Duration) time.Duration {
	if base <= 0 {
		base = defaultRestoreRetryBase
	}
	if max <= 0 || max < base {
		max = defaultRestoreRetryMax
	}
	d := base
	for range attempt {
		if d >= max/2 {
			return max
		}
		d *= 2
	}
	if d > max {
		return max
	}
	return d
}

// restoreUserVolumesAsync 同步扫描 store 并标记待恢复卷为 scanning，随后**后台**执行恢复。
// 独立卷按有界并发恢复（restoreMaxParallel），嵌套封装卷按源卷就绪分轮；
// 每卷完成（成功/失败）即关闭该卷的等待门，供 syncmgr 按卷唤醒持久化同步任务。
// store.ScanRestore 本身失败返回 error（同步失败，由调用方告警降级）。
func restoreUserVolumesAsync(ctx context.Context, auditSvc *audit.Service, set *registry.Set,
	store *uservolume.Store, log *slog.Logger, obs ...restoreObserver) (*userVolumeRestore, error) {
	if set == nil || store == nil {
		return nil, nil
	}
	uvs, err := store.ScanRestore()
	if err != nil {
		return nil, err
	}
	warnOpenACLUserVolumes(uvs, log)
	onFailed, onOK, onScanning := bindRestoreObserver(obs)
	gates := make(map[string]*restoreGate, len(uvs))
	pending := prepareRestorePending(uvs, set, log, onOK, onScanning, gates)
	if len(pending) == 0 {
		return nil, nil
	}
	done := make(chan struct{})
	retryBase, retryMax := restoreRetryPolicy(obs)
	res := &userVolumeRestore{done: done, gates: gates, retrySem: make(chan struct{}, restoreMaxParallel)}
	go func() {
		defer close(done)
		// 任何未走到 markOK/markFailed 的卷（如 ctx 取消跳过）也必须放行等待它的同步任务，
		// 绝不让恢复门永久悬空。
		defer func() {
			for _, g := range gates {
				g.close()
			}
		}()
		started := time.Now()
		run := newRestoreRun(auditSvc, set, store, log, onFailed, onOK, onScanning, gates)
		n := run.list(ctx, pending)
		log.Info("用户卷后台恢复完成", "volumes", n, "pending", len(pending), "elapsed", time.Since(started).String())
		// 失败/跳过但记录仍存在且未注册的卷：启动后台退避重试（永不自动复活已删除记录）。
		spawnRestoreRetries(ctx, res, run, pending, retryBase, retryMax)
	}()
	return res, nil
}

// prepareRestorePending 处理配置同名跳过、标记 scanning 并建立每卷完成门。
func prepareRestorePending(uvs []uservolume.Volume, set *registry.Set, log *slog.Logger,
	onOK func(owner, name string), onScanning func(owner, name string),
	gates map[string]*restoreGate) []uservolume.Volume {
	pending := make([]uservolume.Volume, 0, len(uvs))
	for _, uv := range uvs {
		if _, exists := set.ByNameFor("", uv.Name); exists {
			log.Info("用户卷已在配置中定义 ⇒ 跳过持久化记录的恢复（以配置为准，不重复注册）",
				"volume", uv.Name, "owner", uv.Owner)
			onOK(uv.Owner, uv.Name)
			continue
		}
		onScanning(uv.Owner, uv.Name)
		gates[restoreGateKey(uv.Owner, uv.Name)] = &restoreGate{ch: make(chan struct{})}
		pending = append(pending, uv)
	}
	return pending
}

// newRestoreRun 组装一次性恢复上下文（完成门关闭回调用闭包捕获 gates）。
func newRestoreRun(auditSvc *audit.Service, set *registry.Set, store *uservolume.Store, log *slog.Logger,
	onFailed func(owner, name, reason string), onOK func(owner, name string), onScanning func(owner, name string),
	gates map[string]*restoreGate) *restoreRun {
	closeGate := func(owner, name string) {
		if g := gates[restoreGateKey(owner, name)]; g != nil {
			g.close()
		}
	}
	return &restoreRun{
		auditSvc: auditSvc, set: set, store: store, log: log, markScanning: onScanning,
		markFailed: func(owner, name, reason string) {
			onFailed(owner, name, reason)
			closeGate(owner, name)
		},
		markOK: func(owner, name string) {
			onOK(owner, name)
			closeGate(owner, name)
		},
	}
}

// spawnRestoreRetries 为初始失败但记录仍存在的卷启动后台退避重试（受 retrySem 限并发）。
func spawnRestoreRetries(ctx context.Context, res *userVolumeRestore, run *restoreRun,
	pending []uservolume.Volume, base, max time.Duration) {
	for _, uv := range pending {
		if ctx.Err() != nil {
			return
		}
		if _, exists := run.set.ByNameFor(uv.Owner, uv.Name); exists {
			continue
		}
		if cur, gerr := run.store.Get(uv.Owner, uv.Name); gerr != nil || cur == nil {
			continue
		}
		res.retryWG.Add(1)
		go func(uv uservolume.Volume) {
			defer res.retryWG.Done()
			run.retryOne(ctx, uv, base, max, res.retrySem)
		}(uv)
	}
}

// restoreRun 是一次用户卷恢复的上下文与回调（拆出以控恢复循环认知复杂度）。
type restoreRun struct {
	auditSvc     *audit.Service
	set          *registry.Set
	store        *uservolume.Store
	log          *slog.Logger
	markFailed   func(owner, name, reason string)
	markOK       func(owner, name string)
	markScanning func(owner, name string)
}

// retryOne 对恢复失败的卷做后台退避重试（直到成功/ctx 取消/记录被删除）。
func (r *restoreRun) retryOne(ctx context.Context, uv uservolume.Volume, base, max time.Duration, sem chan struct{}) {
	for attempt := 0; ; attempt++ {
		if !waitRestoreRetry(ctx, nextRestoreRetryDelay(attempt, base, max)) {
			return
		}
		cur, ok := r.prepareRetry(uv.Owner, uv.Name)
		if !ok {
			return
		}
		if r.runRetryAttempt(ctx, cur, sem) || ctx.Err() != nil {
			return
		}
		if !restoreRecordExists(r.store, cur) {
			return
		}
	}
}

// waitRestoreRetry 等待一次重试退避（可被 ctx 取消）。
func waitRestoreRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// prepareRetry 在重试前核验记录仍存在且未注册；标记 scanning 后再复核防删除竞态。
func (r *restoreRun) prepareRetry(owner, name string) (uservolume.Volume, bool) {
	cur, gerr := r.store.Get(owner, name)
	if gerr != nil || cur == nil {
		return uservolume.Volume{}, false
	}
	if _, exists := r.set.ByNameFor(owner, name); exists {
		return uservolume.Volume{}, false
	}
	if r.markScanning != nil {
		r.markScanning(owner, name)
	}
	cur, gerr = r.store.Get(owner, name)
	if gerr != nil || cur == nil {
		r.markOK(owner, name)
		return uservolume.Volume{}, false
	}
	if _, exists := r.set.ByNameFor(owner, name); exists {
		r.markOK(owner, name)
		return uservolume.Volume{}, false
	}
	return *cur, true
}

// runRetryAttempt 在并发闸内执行一次重试恢复。
func (r *restoreRun) runRetryAttempt(ctx context.Context, uv uservolume.Volume, sem chan struct{}) bool {
	acquired := false
	if sem != nil {
		select {
		case sem <- struct{}{}:
			acquired = true
		case <-ctx.Done():
			return false
		}
	}
	ok := r.restoreOne(ctx, uv)
	if acquired {
		<-sem
	}
	return ok
}

// list 按依赖分轮恢复用户卷：每轮把「非嵌套或源卷已就绪」的卷并发恢复（有界并发），
// 未就绪源卷的嵌套卷留到下一轮；无进展轮逐卷兜底（源卷失败/缺失时单卷告警跳过，避免死循环）。
func (r *restoreRun) list(ctx context.Context, uvs []uservolume.Volume) int {
	restored := 0
	pending := append([]uservolume.Volume(nil), uvs...)
	for len(pending) > 0 {
		if ctx.Err() != nil {
			return restored
		}
		ready := make([]uservolume.Volume, 0, len(pending))
		deferred := make([]uservolume.Volume, 0, len(pending))
		for _, uv := range pending {
			base, _, nested := splitNestedUVTarget(uv)
			if nested && !setVolumeReadyFor(r.set, uv.Owner, base) {
				deferred = append(deferred, uv) // 源卷未就绪 → 暂缓本轮（依赖后置）。
				continue
			}
			ready = append(ready, uv)
		}
		if len(ready) == 0 {
			// 无进展：剩余卷源卷不可恢复 → 逐个落位（单卷失败即告警跳过），
			// 避免死循环（兼容旧行为，装配容忍单盘坏）。
			return r.sequential(ctx, deferred, restored)
		}
		restored += r.restoreWave(ctx, ready)
		pending = deferred
	}
	return restored
}

// restoreWave 并发恢复一轮已就绪卷（上限 restoreMaxParallel，取消时尽快收敛）。
func (r *restoreRun) restoreWave(ctx context.Context, ready []uservolume.Volume) int {
	if len(ready) == 1 {
		if ctx.Err() != nil {
			return 0
		}
		if r.restoreOne(ctx, ready[0]) {
			return 1
		}
		return 0
	}
	sem := make(chan struct{}, restoreMaxParallel)
	var wg sync.WaitGroup
	var mu sync.Mutex
	n := 0
	for _, uv := range ready {
		sem <- struct{}{}
		if ctx.Err() != nil {
			<-sem
			break
		}
		wg.Add(1)
		go func(uv uservolume.Volume) {
			defer wg.Done()
			defer func() { <-sem }()
			if r.restoreOne(ctx, uv) {
				mu.Lock()
				n++
				mu.Unlock()
			}
		}(uv)
	}
	wg.Wait()
	return n
}

// sequential 是无进展轮的兜底：逐卷尝试恢复（单卷失败跳过，不阻塞其它卷）。
func (r *restoreRun) sequential(ctx context.Context, list []uservolume.Volume, restored int) int {
	for _, uv := range list {
		if ctx.Err() != nil {
			return restored
		}
		if r.restoreOne(ctx, uv) {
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

// restoreOne 恢复单个用户卷（普通外部卷或嵌套封装卷）；失败已回调 markFailed。
func (r *restoreRun) restoreOne(ctx context.Context, uv uservolume.Volume) bool {
	if uv.Type == enclosure.TypeEnclosure {
		r.log.Warn("用户卷恢复拒绝：type=enclosure 是内部装配机制，不是可持久化卷类型"+
			"（请把该记录改写为 wrapper 类型 + extra.source）", "volume", uv.Name, "owner", uv.Owner)
		r.markFailed(uv.Owner, uv.Name, "type=enclosure 是内部装配机制，不是可持久化卷类型")
		return false
	}
	// 同名卷若已由 config.yaml 注册 ⇒ 持久化记录只作历史，以配置为准跳过。
	if _, exists := r.set.ByNameFor("", uv.Name); exists {
		r.log.Info("用户卷已在配置中定义 ⇒ 跳过持久化记录的恢复（以配置为准，不重复注册）",
			"volume", uv.Name, "owner", uv.Owner)
		r.markOK(uv.Owner, uv.Name)
		return true
	}
	base, _, nested := splitNestedUVTarget(uv)
	localTarget := nested && r.set.HasLocalRoot(base)
	uv.Extra = uservolume.EnsureDefaultSecretSnapshotPath(r.store.Root(), uv.Owner, uv.Name, uv.Type, uv.Extra, localTarget)
	v := uservolume.VolumeFrom(uv)
	volCtx := secrets.WithOwner(ctx, uv.Owner)
	volCtx = withRestoreScanJournal(volCtx, r.auditSvc, uv, r.log)
	if tv, isNested := serverenclosure.TranslateNestedVolume(v); isNested {
		return r.restoreNested(volCtx, uv, tv)
	}
	return r.restorePlain(volCtx, uv, v)
}

// restoreNested 走嵌套封装卷装配路径（含记录删除竞态的登记前/后校验与回滚）。
func (r *restoreRun) restoreNested(volCtx context.Context, uv uservolume.Volume, tv volume.Volume) bool {
	if !restoreRecordExists(r.store, uv) {
		r.log.Info("用户卷记录已删除 ⇒ 取消恢复装配", "volume", uv.Name, "owner", uv.Owner)
		r.markOK(uv.Owner, uv.Name)
		return false
	}
	if err := serverenclosure.AttachEnclosureVolume(volCtx, r.set, r.log, r.store.Root(), tv); err != nil {
		r.log.Warn("用户卷恢复跳过（封装卷装配失败）", "volume", uv.Name, "owner", uv.Owner, "error", err)
		r.markFailed(uv.Owner, uv.Name, "封装卷装配失败："+err.Error())
		return false
	}
	if !restoreRecordExists(r.store, uv) {
		r.log.Info("用户卷恢复期间记录被删除 ⇒ 回滚封装卷注册", "volume", uv.Name, "owner", uv.Owner)
		serverenclosure.DetachEnclosureVolume(r.set, r.log, tv)
		r.markOK(uv.Owner, uv.Name)
		return false
	}
	r.log.Info("用户卷已恢复", "volume", uv.Name, "owner", uv.Owner, "type", uv.Type, "capacity", uv.Capacity, "enclosure", true)
	r.markOK(uv.Owner, uv.Name)
	return true
}

// restorePlain 走普通外部卷：后端构造 → 容量记账装饰 → 记录存在复核 → Set 注册 → 注册后复核。
func (r *restoreRun) restorePlain(volCtx context.Context, uv uservolume.Volume, v volume.Volume) bool {
	be, bErr := registry.NewBackend(volCtx, v)
	if bErr != nil {
		r.log.Warn("用户卷恢复跳过（后端构造失败）", "volume", uv.Name, "owner", uv.Owner, "error", bErr)
		r.markFailed(uv.Owner, uv.Name, "后端构造失败："+bErr.Error())
		return false
	}
	statePath := capacity.VolumeLimitPath(r.store.Root(), uv.Owner, uv.Name)
	baselineUsed := capacity.LoadVolumeUsed(statePath)
	opts := []capacity.WrapOption{capacity.WithFSDecoratorKey(volume.VolumeInstanceKey(uv.Owner, uv.Name))}
	if uv.Type == volume.TypeSecretdata {
		opts = append(opts, capacity.WithLedgerDirIfLocal(
			filepath.Join(r.store.Root(), uv.Owner, "meta", "quota", uv.Name)))
	}
	be = capacity.WrapStorageVolume(uv.Name, be, nil, nil, uv.Capacity, baselineUsed, opts...)
	if lerr := capacity.WriteVolumeState(statePath, uv.Capacity, baselineUsed); lerr != nil {
		r.log.Warn("用户卷状态持久化失败（重建将无法继承上限/用量）", "volume", uv.Name, "owner", uv.Owner, "error", lerr)
	}
	if !restoreRecordExists(r.store, uv) {
		r.log.Info("用户卷记录已删除 ⇒ 取消恢复注册", "volume", uv.Name, "owner", uv.Owner)
		_ = be.Close()
		r.markOK(uv.Owner, uv.Name)
		return false
	}
	if aErr := r.set.AddExternalVolume(v, be); aErr != nil {
		r.log.Warn("用户卷恢复跳过（注册失败）", "volume", uv.Name, "owner", uv.Owner, "error", aErr)
		_ = be.Close()
		r.markFailed(uv.Owner, uv.Name, "注册失败："+aErr.Error())
		return false
	}
	if !restoreRecordExists(r.store, uv) {
		r.log.Info("用户卷恢复期间记录被删除 ⇒ 移除已注册卷", "volume", uv.Name, "owner", uv.Owner)
		_ = r.set.RemoveExternalVolumeFor(uv.Owner, uv.Name)
		r.markOK(uv.Owner, uv.Name)
		return false
	}
	r.log.Info("用户卷已恢复", "volume", uv.Name, "owner", uv.Owner, "type", uv.Type, "capacity", uv.Capacity, "enclosure", false)
	r.markOK(uv.Owner, uv.Name)
	return true
}

// restoreRecordExists 判定 store 中该卷记录是否仍存在（后台重试与删除并发时的防复活校验）。
func restoreRecordExists(store *uservolume.Store, uv uservolume.Volume) bool {
	if store == nil {
		return true
	}
	cur, err := store.Get(uv.Owner, uv.Name)
	return err == nil && cur != nil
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
