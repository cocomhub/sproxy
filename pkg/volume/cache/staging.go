// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// staging.go 实现 `sync.StagingProvider` 的**唯一实现**：把本地中间态（写一半的上传/
// 转存中间文件）放进缓存池自有的 staging 命名空间 `<盘根>/.sproxy-staging/...`，使
// 「中间文件」与「缓存副本」共用同一份磁盘数据（中间态收敛，设计 §9）。
//
// 三条不可协商的语义：
//  1. **中间文件名恒带 `.sproxy-staging.<nonce>.tmp` 后缀**，且位于各盘 `.sproxy-staging/`
//     保留命名空间内——目标完整文件名在 `CommitStaging` 成功前**不可见**。命名与落盘直接
//     复用 `Pool.BeginWrite` 的同一份实现（`createStaging`），不另造第二套规则。
//  2. **只碰自己的中间文件**：`CommitStaging`/`AbortStaging` 只接受本实现返回过的形态
//     （盘根内 + `.sproxy-staging/` 第一段 + 文件名片段/后缀 + 普通文件），越界或形态不符
//     一律**拒绝**且不删除任何文件——绝不对共享目录做通配 `.tmp` 清理。
//  3. **提交失败不升级为业务失败**：远端写入成功后转正本地副本失败只损失一次命中率
//     （调用方 fail-open），冻结的状态库语义与 `WriteHandle.Commit` 一致（rename 成功而
//     状态落盘失败 ⇒ 保留已转正文件，启动重建按 unverified 兜底）。
//
// 生命周期：返回的绝对路径只在 Commit/Abort 之前有效；进程崩溃遗留的中间文件由启动重建
// （`Rebuild` 的 `removeStagingLeftover`）按专属前缀清理，无需额外记账。
//
// **接入现状（I2，避免误以为已全覆盖）**：
//   - 已接入：baidupcs 上传中间文件（`StorageFS`，`temp` 未配置时）、分块上传的 complete
//     转存（以 `StagedPathReuse` 交付，不落本 provider）；
//   - **未接入（推迟）**：cloud 转存、备份、归档转存、分块上传的在途整文件——它们仍用各自
//     既有本地临时目录；接入需要与各自的重试/续传/清理语义一并设计，不在本实现范围内。
//
// **已知取舍（B，第 4 轮裁决）**：已开缓存的卷上，外层 `CachedFS` 的写穿 tee 与内层
// baidupcs 的 provider **各写一份完整中间文件到同一池** ⇒ 瞬时 2× 池占用与写放大。当前
// **保留注入**（达成「本地中间态统一」目标）并接受该代价：**缓存回填由外层 tee 负责**，
// provider 的职责只是让「未配置本地目录」的上传不再落系统临时目录。彻底消除需 CachedFS
// 与 provider 协调复用同一 staging（改 CachedFS 写路径与 provider 生命周期，成本高），
// 留待后续；文档边界已在计划任务 19 登记。
package cache

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// 类型别名：能力**声明**在 `pkg/sync`（消费方统一引用它），本包只导出实现与构造器。
// 用别名而非独立类型 ⇒ 不是兼容层：`cache.StagingRef` 与 `sync.StagingRef` 是同一类型。
type (
	// StagingRef 见 sync.StagingRef。
	StagingRef = syncpkg.StagingRef
	// StagingProvider 见 sync.StagingProvider。
	StagingProvider = syncpkg.StagingProvider
)

var (
	// ErrStagingPathOutside 表示传入的 staging 路径不在本池的 staging 命名空间内
	// （或形态不符）。实现**拒绝**据此提交/删除任何文件——防按外部提供的路径误删用户数据。
	ErrStagingPathOutside = errors.New("cache: staging 路径不在本池 staging 命名空间内")
	// ErrStagingClosed 表示缓存池已关闭，不再接受 staging 分配/提交。
	ErrStagingClosed = errors.New("cache: 缓存池已关闭（staging 不可用）")
	// ErrStagingDisabled 表示该卷的缓存**运行期开关已关闭**：不再分配 staging（消费方按
	// 「本次不缓存」回退各自既有本地临时目录），也不把已分配中间文件转成缓存条目。
	ErrStagingDisabled = errors.New("cache: 该卷缓存已关闭（staging 不可用）")
)

// stagingProvider 是 `sync.StagingProvider` 的缓存池实现（并发安全）。
//
// pending 记录「已分配、未收口」的 staging 路径 → 盘索引/相对名/目标身份：Commit/Abort
// 据此拒绝跨实现路径并保持记账正确。缺失记录（进程重启后不可达）不影响按路径形态恢复
// ——那正是重建清理与「形态校验」两道防线要覆盖的场景。
type stagingProvider struct {
	pool *Pool
	// policy/entry 是本卷**真实生效**的缓存策略与条目上下文（由 `CachedFS` 注入，见
	// `CachedFS.StagingProvider`）。与 `CachedFS.cacheableRef` 使用**同一份判定**
	// （`Policy.Decide`，含 cipher-prefix / private / nocache / 用户规则）——staging 不得
	// 为策略禁止的路径分配或登记缓存条目，否则等于绕过策略层。
	policy *Policy
	entry  EntryContext

	mu      sync.Mutex
	pending map[string]stagingAllocation

	// renameHook 是**可选**的转正实现注入：仅测试用它模拟「目标父目录在 mkdir 之后、
	// rename 之前被并发清理」（实例字段，创建后可设，production 恒 nil ⇒ 用盘根句柄 Rename）。
	renameHook func(root *cacheRoot, oldRel, newRel string) error
}

// stagingAllocation 是一次已分配 staging 文件的进程内事实：目标身份、声明大小与**容量
// 预留句柄**（盘/相对名由路径形态在提交/放弃时重新解析，避免两处解析口径漂移）。
type stagingAllocation struct {
	ref      EntryRef
	declared int64
	resID    uint64
}

// NewStagingProvider 用缓存池构造 staging 提供者（pool 为 nil ⇒ 返回的实现每个方法都
// 返回 ErrStagingClosed，便于装配层无分支地持有句柄）。
//
// 策略取**内置默认**（无用户规则/无私密上下文）；消费方（装配层）应优先用
// `CachedFS.StagingProvider()`——它注入本卷真实策略、条目上下文与运行期开关。
func NewStagingProvider(pool *Pool) syncpkg.StagingProvider {
	return newStagingProvider(pool, fallbackPolicy(), EntryContext{})
}

// newStagingProvider 是真实构造入口（策略与条目上下文由调用方给出，nil 策略回落默认）。
func newStagingProvider(pool *Pool, policy *Policy, entry EntryContext) *stagingProvider {
	if policy == nil {
		policy = fallbackPolicy()
	}
	return &stagingProvider{pool: pool, policy: policy, entry: entry, pending: make(map[string]stagingAllocation)}
}

// cacheable 报告 rel（声明大小 size）是否被**本卷策略**允许缓存——与 `CachedFS.cacheable`
// 同一判据（同一 Policy.Decide 实现），避免两套策略漂移。
func (s *stagingProvider) cacheable(rel string, size int64) bool {
	return s.policy.Decide(rel, size, s.entry).Action == ActionCache
}

// policySize 把「声明大小」归一为策略判定口径：<=0（未知）传 **-1**（与 `CachedFS` 的
// `cacheableRef(p, -1)` 一致）。用 0 会把「未知」判成「空文件」，与 MinBytes 规则组合时
// 判定可能与 CachedFS 相反。
func policySize(size int64) int64 {
	if size <= 0 {
		return -1
	}
	return size
}

// StagingPath 为 ref 分配 staging 文件并创建空文件，返回其绝对路径。
//
// 选盘复用 `Pool.pickStorageLocked`（含文件亲和）：中间文件与（潜在）缓存条目同盘，
// 使 Commit 的 rename 不跨文件系统。创建复用 `createStaging`（O_EXCL + 随机 nonce）。
//
// **容量约束（MEDIUM-1）**：按调用方**声明大小**（`ref.Size`）选盘并做与 `BeginWrite`
// 同一记账内核的容量预留——声明超 `MaxEntryBytes` 事前拒绝；未知大小（<=0）只能弱约束
// （转正前按实测大小再走一次 `Pool.Reserve`）。预留由 `CommitStaging`/`AbortStaging`
// 消费或释放（幂等）；进程崩溃遗留的预留随进程消失，遗留文件由启动重建清理。
func (s *stagingProvider) StagingPath(ctx context.Context, ref syncpkg.StagingRef) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	eref, err := stagingEntryRef(ref)
	if err != nil {
		return "", err
	}
	declared := max(ref.Size, 0)
	if !s.cacheable(eref.Path, policySize(ref.Size)) {
		return "", fmt.Errorf("%w: %q 被本卷缓存策略拒绝", ErrInvalidRef, eref.Path)
	}
	p := s.pool
	if p == nil {
		return "", ErrStagingClosed
	}
	if p.rebuilding.Load() {
		return "", ErrRebuilding
	}
	if p.cfg.MaxEntryBytes > 0 && declared > p.cfg.MaxEntryBytes {
		return "", fmt.Errorf("%w: 声明大小 %d 超过单条目上限 %d", ErrEntryTooLarge, declared, p.cfg.MaxEntryBytes)
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return "", ErrStagingClosed
	}
	// 按**声明大小**选盘并做容量预留（与 BeginWrite 同纪律）：中间文件在写盘前即占用
	// 池记账，超大/谎报 size 无法在写满缓存盘之前绕过预算。size<=0（未知）只能弱约束，
	// 由 CommitStaging 在转正前按实测大小再校验。
	idx, err := p.pickStorageLocked(eref, declared)
	resID := uint64(0)
	if err == nil && declared > 0 {
		p.nextResID++
		resID = p.nextResID
		p.pending[resID] = reservation{storage: idx, size: declared}
		p.accounted[idx] += declared
		p.syncUsageLocked(idx)
	}
	p.mu.Unlock()
	if err != nil {
		return "", err
	}
	root, ok := p.roots[idx]
	if !ok {
		p.releaseReservation(resID)
		return "", ErrNoStorage
	}
	stagingRel, f, err := createStaging(root.h, eref.LocalName())
	if err != nil {
		p.releaseReservation(resID)
		return "", err
	}
	if cerr := f.Close(); cerr != nil {
		_ = root.h.Remove(stagingRel)
		p.releaseReservation(resID)
		return "", fmt.Errorf("cache: 关闭 staging 文件: %w", cerr)
	}
	abs := root.abs(stagingRel)
	s.mu.Lock()
	s.pending[abs] = stagingAllocation{ref: eref, declared: declared, resID: resID}
	s.mu.Unlock()
	return abs, nil
}

// CommitStaging 把 staging 文件转正为 ref 的完整对象并登记为 `clean` 条目。
//
// **语义前提（M9）**：调用方必须**已把内容成功写入远端**；本方法只把本地中间文件转成
// 「与远端一致」的 clean 缓存副本。若在远端写入失败时调用，会把未交付内容登记成 clean
// （读路径命中它而远端没有）⇒ 违反缓存层的前提。待补传副本请走 `awaiting_upload`（见
// `CachedFS` 写穿），不要经本方法。
//
// 步骤：校验身份与池可用 → 定位盘根与相对名（形态校验）→ fsync（避免崩溃后留下被登记
// 为 clean 的截断文件）→ 上限检查 → 建目标目录 → 冲突重探（同 `WriteHandle.Commit`）
// → rename → 入状态库。
func (s *stagingProvider) CommitStaging(ctx context.Context, ref syncpkg.StagingRef, stagedPath string) error {
	// **先登记收口**（在任何早退之前）：预留与 pending 必须在这条路径上无条件释放/清理，
	// 否则 `commitPreconditions`/`checkAllocation` 的早退会泄漏容量预留（审查 Minor）。
	alloc, _ := s.allocation(stagedPath)
	defer s.forgetPending(stagedPath)
	if s.pool != nil {
		defer s.pool.releaseReservation(alloc.resID)
	}
	p, eref, err := s.commitPreconditions(ctx, ref)
	if err != nil {
		return err
	}
	if aerr := s.checkAllocation(stagedPath, eref); aerr != nil {
		return aerr
	}
	idx, root, stagingRel, err := p.resolveStagingPath(stagedPath)
	if err != nil {
		return err
	}
	if serr := syncStagedFile(root, stagingRel); serr != nil {
		// 与注释一致：刷盘失败的中间文件不留在盘上（否则只能等下次启动重建清理）。
		s.discardStaging(root, stagingRel)
		return serr
	}
	return s.finalizeStaging(idx, p, root, eref, stagingRel, alloc)
}

// commitPreconditions 校验 CommitStaging 的前置条件（ctx/身份/内置排除/池可用/重建中）。
func (s *stagingProvider) commitPreconditions(ctx context.Context, ref syncpkg.StagingRef) (*Pool, EntryRef, error) {
	if err := ctx.Err(); err != nil {
		return nil, EntryRef{}, err
	}
	eref, err := stagingEntryRef(ref)
	if err != nil {
		return nil, EntryRef{}, err
	}
	// 与 StagingPath 同一判据（转正 = 写 clean 缓存条目，同样不得绕过策略；分配在进程
	// 重启后可能已无 pending 记录，故这里必须独立判一次）。
	if !s.cacheable(eref.Path, policySize(ref.Size)) {
		return nil, EntryRef{}, fmt.Errorf("%w: %q 被本卷缓存策略拒绝", ErrInvalidRef, eref.Path)
	}
	p := s.pool
	if p == nil || p.isClosed() {
		return nil, EntryRef{}, ErrStagingClosed
	}
	if p.rebuilding.Load() {
		return nil, EntryRef{}, ErrRebuilding
	}
	return p, eref, nil
}

// finalizeStaging 做转正的物理阶段（上限检查 → 建目录 → 冲突重探 → rename → 入状态库）。
//
// 失败清理（I3）：除「已转正」以外的一切失败都**显式放弃**中间文件 —— 未转正的 staging
// 文件只会在下次启动重建时才被清，期间占盘。pending/预留由 CommitStaging 的 `defer` 统一收口。
func (s *stagingProvider) finalizeStaging(idx int, p *Pool, root *cacheRoot, eref EntryRef, stagingRel string, alloc stagingAllocation) error {
	// 单条目上限（与 BeginWrite 同口径）：staging 文件是**调用方写的**，可能远大于声明；
	// 超限则不转正（缓存条目上限是配置契约），删中间文件并返回可识别错误（调用方忽略）。
	info, ierr := root.h.Lstat(stagingRel)
	if ierr != nil {
		s.discardStaging(root, stagingRel)
		return fmt.Errorf("cache: 检查 staging 文件 %q: %w", root.abs(stagingRel), ierr)
	}
	size := info.Size()
	if p.cfg.MaxEntryBytes > 0 && size > p.cfg.MaxEntryBytes {
		s.discardStaging(root, stagingRel)
		return fmt.Errorf("%w: staging 文件 %d 字节超过单条目上限 %d",
			ErrEntryTooLarge, size, p.cfg.MaxEntryBytes)
	}
	// 声明大小是**容量治理判据**：写入超过声明（撒谎/流式溢出）⇒ 拒绝转正；未知大小
	// （declared<=0）在转正前按实测大小再过一次池容量预检（分配期无法预留）。
	if alloc.declared > 0 && size > alloc.declared {
		s.discardStaging(root, stagingRel)
		return fmt.Errorf("%w: staging 文件 %d 字节超过声明大小 %d",
			ErrEntryTooLarge, size, alloc.declared)
	}
	if alloc.declared <= 0 {
		if rerr := p.Reserve(size); rerr != nil {
			s.discardStaging(root, stagingRel)
			return rerr
		}
	}
	finalRel := eref.LocalName()
	if err := s.promoteStaging(p, root, eref, stagingRel, finalRel); err != nil {
		s.discardStaging(root, stagingRel)
		return err
	}
	// rename 把文件搬走 ⇒ 源目录链通常变空（staging 与 parts 的层级不同，源侧必须清）。
	root.pruneEmptyParents(stagingRel)
	entry := Entry{
		Owner:    eref.Owner,
		Volume:   eref.Volume,
		Path:     eref.Path,
		Size:     size,
		MTime:    info.ModTime().UnixNano(),
		State:    StateClean,
		Storage:  idx,
		AccessAt: time.Now().Unix(),
	}
	// rename 已成功：入状态库失败按 WriteHandle.Commit 同一口径保留已转正的文件（重建按
	// unverified 兜底），只把错误交给调用方（其按「本次未缓存」处理）。resID 非零 ⇒
	// commitEntry 消费容量预留并按实测大小入账（与 BeginWrite 同一记账内核）。
	return p.commitEntry(entry, alloc.resID)
}

// promoteStaging 把 staging 文件转正到 finalRel：**建目录 + 冲突重探 + rename 整体重试**。
//
// 为什么整体重试：并发删除触发的空目录回收（prune.go）会在 mkdir 之后、rename 之前把刚建的
// 父目录删掉 ⇒ rename 报 ENOENT/EACCES。重建目录重试即可（见 retryMkdirThen）。
// 语义拒绝（probeConflict 命中）**不重试**、原样返回。
func (s *stagingProvider) promoteStaging(p *Pool, root *cacheRoot, eref EntryRef, stagingRel, finalRel string) error {
	var probeErr error
	err := retryMkdirThen(root.h.MkdirAll, path.Dir(finalRel), func() error {
		_, owned := p.store.Get(eref)
		if perr := probeConflict(root.h, finalRel, owned); perr != nil {
			probeErr = perr
			return perr
		}
		rename := root.h.Rename
		if s.renameHook != nil {
			rename = func(oldRel, newRel string) error { return s.renameHook(root, oldRel, newRel) }
		}
		if rerr := rename(stagingRel, finalRel); rerr != nil {
			return fmt.Errorf("cache: 转正 staging 文件 %q: %w", root.abs(finalRel), rerr)
		}
		return nil
	})
	if probeErr != nil {
		return probeErr
	}
	return err
}

// AbortStaging 删除 staging 文件（幂等：不存在视为成功）。
//
// 只删除形态合法且确为**普通文件**的路径：符号链接/目录/越界路径一律拒绝，绝不误删
// 用户内容或他人的中间文件。
func (s *stagingProvider) AbortStaging(ctx context.Context, ref syncpkg.StagingRef, stagedPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// 预留/pending 必须先于任何早退登记释放（ref 非法等早退同样要归还容量，并清掉
	// 进程内分配记录——否则该路径的 pending 永久残留，同路径后续分配会看到陈旧记录）。
	alloc, _ := s.allocation(stagedPath)
	if s.pool != nil {
		defer s.pool.releaseReservation(alloc.resID)
	}
	defer s.forgetPending(stagedPath)
	eref, err := stagingEntryRef(ref)
	if err != nil {
		return err
	}
	p := s.pool
	if p == nil {
		return ErrStagingClosed
	}
	if p.isClosed() {
		return ErrStagingClosed
	}
	_, root, stagingRel, err := p.resolveStagingPath(stagedPath)
	if err != nil {
		return err
	}
	if err := s.checkAllocation(stagedPath, eref); err != nil {
		return err
	}
	info, lerr := root.h.Lstat(stagingRel)
	if lerr != nil {
		if errors.Is(lerr, fs.ErrNotExist) {
			return nil // pending 由入口 defer 统一清理
		}
		return fmt.Errorf("cache: 检查 staging 文件 %q: %w", root.abs(stagingRel), lerr)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %q 不是普通文件", ErrStagingPathOutside, root.abs(stagingRel))
	}
	if rerr := root.h.Remove(stagingRel); rerr != nil {
		if !errors.Is(rerr, fs.ErrNotExist) {
			return fmt.Errorf("cache: 删除 staging 文件 %q: %w", root.abs(stagingRel), rerr)
		}
	}
	root.pruneEmptyParents(stagingRel)
	return nil
}

// discardStaging 放弃未转正的中间文件（失败路径统一收口，I3）。pending 由调用方的
// `defer forgetPending` 统一清理。
func (s *stagingProvider) discardStaging(root *cacheRoot, stagingRel string) {
	_ = root.h.Remove(stagingRel)
	// 中间文件常在自己的目录链末端（`.sproxy-staging/<卷>/<路径>.<nonce>.tmp`）⇒ 删完要清空壳。
	root.pruneEmptyParents(stagingRel)
}

// allocation 返回某 staging 路径的进程内分配记录（无则 ok=false：进程重启后的恢复期）。
func (s *stagingProvider) allocation(stagedPath string) (stagingAllocation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	alloc, ok := s.pending[stagedPath]
	return alloc, ok
}

// checkAllocation 在路径有进程内记录时校验目标身份一致：拿 A 的 staging 路径提交成 B
// 属于调用方错误 ⇒ 显式拒绝且不改动任何文件（文件仍可按原 ref Abort 清理）。
// 无记录（进程重启后的恢复期/重建清理）不阻断——形态校验已是安全边界。
func (s *stagingProvider) checkAllocation(path string, eref EntryRef) error {
	s.mu.Lock()
	alloc, ok := s.pending[path]
	s.mu.Unlock()
	if !ok || alloc.ref.key() == eref.key() {
		return nil
	}
	return fmt.Errorf("%w: staging 路径属于 %q，调用方声明的是 %q",
		ErrInvalidRef, alloc.ref.Path, eref.Path)
}

// forgetPending 清除路径的进程内记录（幂等）。
func (s *stagingProvider) forgetPending(path string) {
	s.mu.Lock()
	delete(s.pending, path)
	s.mu.Unlock()
}

// stagingEntryRef 把外部 StagingRef 归一为可安全落盘的条目身份。
//
// Owner 缺省时取 Path 首段（与缓存池 `ownerOf` 同口径）；Volume 必填（条目身份需要它）。
func stagingEntryRef(ref syncpkg.StagingRef) (EntryRef, error) {
	volume := strings.TrimSpace(ref.Volume)
	if volume == "" {
		return EntryRef{}, fmt.Errorf("%w: 缺少 volume", ErrInvalidRef)
	}
	// 路径**不做任何归一**（不 TrimSpace、不 TrimPrefix "/"）：CachedFS 的条目身份直接以
	// 调用方路径为准（`EntryRef.Validate` 会拒绝首尾空白/以 "/" 开头的段），此处若先归一
	// 就会让两条路径的判据不一致（「一边拒绝、一边放行」）。
	path := ref.Path
	// Owner 与 `CachedFS.wholeRef` 同口径：**由路径首段推导**；调用方给了就必须一致
	// （不一致意味着有人把 A 的路径按 B 的身份处理 ⇒ 拒绝，而不是静默采信某一侧）。
	owner := ownerOf(path)
	if given := strings.TrimSpace(ref.Owner); given != "" && given != owner {
		return EntryRef{}, fmt.Errorf("%w: Owner %q 与路径首段 %q 不一致", ErrInvalidRef, given, owner)
	}
	eref := EntryRef{Owner: owner, Volume: volume, Path: path}
	if err := eref.Validate(); err != nil {
		return EntryRef{}, fmt.Errorf("%w: %v", ErrInvalidRef, err)
	}
	// 与 `Pool.BeginWrite` 同一判据：本地物理名（末段 + 中间文件后缀）不得超段名上限。
	// 本入口不经 BeginWrite，必须自行校验，否则超长名会在 createStaging 处以底层错误失败
	// （调用方无从区分「本条目不可缓存」与「磁盘故障」）。
	if localNameTooLong(eref.LocalName()) {
		return EntryRef{}, fmt.Errorf("%w: %q", ErrLocalNameTooLong, eref.LocalName())
	}
	return eref, nil
}

// resolveStagingPath 把一个绝对路径解析回（盘索引、盘根、相对 staging 名）。
//
// 形态校验即安全边界：路径必须落在某盘根内、第一段是 `.sproxy-staging`（大小写不敏感，
// 与 Windows/macOS 的目录别名一致）、文件名含 `.sproxy-staging.` 片段且以 `.tmp` 结尾，
// 逐段非空且不等于 `."/".."`。任一不符 ⇒ ErrStagingPathOutside（调用方不得据此做 IO）。
func (p *Pool) resolveStagingPath(path string) (int, *cacheRoot, string, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return 0, nil, "", fmt.Errorf("%w: %q 不是绝对路径", ErrStagingPathOutside, path)
	}
	for idx, root := range p.roots {
		rel, err := filepath.Rel(root.path, clean)
		if err != nil {
			continue
		}
		slash := filepath.ToSlash(rel)
		if rel == "." || isParentRel(rel) || filepath.IsAbs(rel) || !isStagingLocalName(slash) {
			continue
		}
		return idx, root, slash, nil
	}
	return 0, nil, "", fmt.Errorf("%w: %q", ErrStagingPathOutside, path)
}

// isStagingNamespaceRel 报告 rel 的第一段是否为 `.sproxy-staging` 保留命名空间（大小写
// 不敏感，与 Windows/macOS 的目录别名一致）。重建据此把该子树整体交给中间文件清理，
// **不**把其中内容登记成缓存条目。
func isStagingNamespaceRel(rel string) bool {
	segs := strings.Split(filepath.ToSlash(rel), "/")
	return len(segs) > 1 && strings.EqualFold(segs[0], stagingNamespace)
}

// isStagingLocalName 报告 rel 是否是**本层中间文件**的形态（单一实现，重建清理与
// staging 提供者的路径解析共用）：位于 `.sproxy-staging/` 命名空间、逐段非空/非 `..`、
// 末段含 `.sproxy-staging.` 片段且以 `.tmp` 结尾。
func isStagingLocalName(rel string) bool {
	segs := strings.Split(filepath.ToSlash(rel), "/")
	if len(segs) < 2 || !strings.EqualFold(segs[0], stagingNamespace) || !validStagingSegments(segs) {
		return false
	}
	base := segs[len(segs)-1]
	return strings.Contains(base, stagingInfix) && strings.HasSuffix(base, stagingSuffix)
}

// validStagingSegments 报告路径段中不含空段/`.`/`..`（防解析歧义与穿越）。
func validStagingSegments(segs []string) bool {
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// isParentRel 报告文件系统相对路径是否指向盘根之外（`..` 或 `../...`）。
// 只判精确父段前缀：名为 `..foo` 的合法目录不受影响（其仍会被首段命名空间校验拦下）。
func isParentRel(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// syncStagedFile 在转正前把 staging 文件内容刷到盘。
//
// 为什么必须：状态库在 rename 之后落盘；若内容尚未刷盘就崩溃，重启后该文件会被登记为
// clean（大小可能是 0/截断）⇒ 读路径返回坏内容且不会回源。一次 Sync 的代价换来
// 「clean 即完整」的持久语义。
//
// 以 **O_RDWR** 打开：Windows 上对只读句柄调 FlushFileBuffers 会返回「拒绝访问」
// （实测），写句柄才能落盘。
func syncStagedFile(root *cacheRoot, rel string) error {
	f, err := root.h.OpenFile(rel, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("cache: 打开 staging 文件 %q: %w", root.abs(rel), err)
	}
	defer func() { _ = f.Close() }()
	if serr := f.Sync(); serr != nil {
		return fmt.Errorf("cache: 刷写 staging 文件 %q: %w", root.abs(rel), serr)
	}
	return nil
}

// 编译期断言：实现 `sync.StagingProvider`（能力声明唯一处在 pkg/sync）。
var _ syncpkg.StagingProvider = (*stagingProvider)(nil)
