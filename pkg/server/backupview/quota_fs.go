// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backupview

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// QuotaFS 是备份目标写面的配额记账装饰器：WriteFile 前对文件 size 在三本账上预留
// ——owner user 桶 Scope、目标卷容量池（与 syncexec.quotaLocalFS 同构）、以及本地卷目标的
// **持久容量账本** capacity.StorageManager（M9b，强一致），超限拒绝（该文件计入
// Report.Failed，不中止整体）；写成功 Commit、失败 Release。其余方法透传 inner。
type QuotaFS struct {
	inner syncpkg.FS
	scope *quota.Scope
	pool  *quota.Pool
	sm    *capacity.StorageManager // 持久容量账本（仅本地卷目标；nil = 未装配或外部卷）
	cat   capacity.StorageCategory // 记账类别（与用户文件写面一致）
	log   *slog.Logger
	// waitTimeout 是容量等待上限（0 = capacity.DefaultWaitTimeout 30s）。**测试可注入缩短**：
	// 「容量故意打满断言拒绝」的用例各白等 30s 会让 pkg/server 全量拖到 5min+（CI 实测）；
	// 生产恒 0 语义不变。与 h.quotaWaitTimeout 同构（写路径配额排队等待的测试注入先例）。
	waitTimeout time.Duration
	// phys 是本卷的**记账口径折算**（nil = 恒等）：加密卷 ⇒ `storage.EncryptedPhysicalSize`。
	//
	// 为什么必须有（2026-10-16 高风险区审核发现）：本装饰器的记账口径必须与**上传路径**同源
	// （`files.settleSize` ⇒ 物理），否则加密卷上「**备份按逻辑记账、上传按物理记账**」⇒
	// owner Scope **少记**（磁盘实际占用 = 物理 > 逻辑），且 owner 配额侧**永不收敛**（只有卷池
	// 靠磁盘扫描收敛）⇒ **可超真实配额**（违反 G1「绝不超真实配额」）。
	//
	// 链路依据：本地目标 = `PrefixFS(Guard(Wrap(NewRootFS(tnt.Root()))))` ⇒ `RootFS.Stat` 返回
	// `LogicalSize`（**逻辑**）、`RootFS.WriteFile` 经 `writeUserVisible` **透明加密** ⇒ 落盘为
	// 物理。故所有进入账本的尺寸都必须先经本字段折算。
	phys func(int64) int64
}

// physSize 把**逻辑**字节折算为本卷的**记账口径**（物理占用）；nil / 非正值 ⇒ 原样返回。
// **每个值只折算一次**（调用点：`statSize` 与 `WriteFile` 入口），避免双重折算。
func (q *QuotaFS) physSize(n int64) int64 {
	if n <= 0 || q.phys == nil {
		return n
	}
	return q.phys(n)
}

// Reservation 是 scope+pool+持久账本三预留的聚合（任一为空则跳过）。
type Reservation struct {
	scope, pool *quota.Reservation
	sm          *capacity.StorageManager
	cat         capacity.StorageCategory
	log         *slog.Logger
	smPre       int64 // 持久账本上已预留字节；0 = 未预留
}

func (r *Reservation) Commit(actual int64) {
	if r.scope != nil {
		r.scope.Commit(actual)
	}
	if r.pool != nil {
		r.pool.Commit(actual)
	}
	r.settleSM(actual)
}

func (r *Reservation) Release() {
	if r.scope != nil {
		r.scope.Release()
	}
	if r.pool != nil {
		r.pool.Release()
	}
	r.releaseSM()
}

// settleSM 把持久账本上的预留调到实际落盘大小（Commit(actual) 的持久账本版）：
// 账本无 Adjust，走「Release(pre) + TryReserve(actual)」（与云端归档/云下载回退路径同款）。
// actual>pre 且 TryReserve 失败属罕见（声明失真）：文件已在盘上，账本待下次扫描校准，
// 此处只告警不改变写入结果（禁静默）。
func (r *Reservation) settleSM(actual int64) {
	if r.sm == nil || r.smPre <= 0 {
		return
	}
	pre := r.smPre
	r.smPre = 0
	r.sm.Release(pre, r.cat)
	if actual <= 0 {
		return
	}
	if err := r.sm.TryReserve(actual, r.cat); err != nil && r.log != nil {
		r.log.Warn("备份目标容量账本对账未达（已落盘，待下次扫描校准）", "error", err, "actual", actual)
	}
}

// releaseSM 回退持久账本预留（写失败/取消）。
func (r *Reservation) releaseSM() {
	if r.sm == nil || r.smPre <= 0 {
		return
	}
	r.sm.Release(r.smPre, r.cat)
	r.smPre = 0
}

// smAdoptOverwrite 覆盖写成功后把持久账本调整到新大小：预留只按净增量（size-prev）进行，
// WaitReserve 已把增量计入占用；因此 size>prev 无需再释放（否则会少记 prev），
// size<prev 释放差额。与 Scope/Pool 的 Adjust(prev,size) 同效果。
func (r *Reservation) smAdoptOverwrite(prev, size int64) {
	if r.sm == nil {
		return
	}
	if prev > size {
		r.sm.Release(prev-size, r.cat)
	}
	r.smPre = 0
}

// reserveMemory 预留 Scope 与卷池（二者可空，任一失败自动回退已成功的一侧）。
// timeout 是排队等待上限（<=0 ⇒ quota.DefaultWaitTimeout 30s）；调用方（QuotaFS）
// 透传测试注入的短值，生产恒 0 语义不变。
func (r *Reservation) reserveMemory(ctx context.Context, size int64, scope *quota.Scope, pool *quota.Pool, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = quota.DefaultWaitTimeout
	}
	if scope != nil {
		s, err := scope.WaitReserve(ctx, size, timeout)
		if err != nil {
			return err
		}
		r.scope = s
	}
	if pool != nil {
		p, err := pool.WaitReserve(ctx, size, timeout)
		if err != nil {
			r.releaseScope()
			return err
		}
		r.pool = p
	}
	return nil
}

func (r *Reservation) releaseScope() {
	if r.scope != nil {
		r.scope.Release()
		r.scope = nil
	}
}

func (r *Reservation) releasePool() {
	if r.pool != nil {
		r.pool.Release()
		r.pool = nil
	}
}

func (q *QuotaFS) reserve(ctx context.Context, size int64) (*Reservation, error) {
	if q.scope == nil && q.pool == nil && q.sm == nil {
		return nil, nil
	}
	res := Reservation{sm: q.sm, cat: q.cat, log: q.log}
	if err := res.reserveMemory(ctx, size, q.scope, q.pool, q.waitTimeout); err != nil {
		return nil, err
	}
	if q.sm != nil {
		// waitTimeout 是容量等待上限（测试可注入缩短；0 = capacity.DefaultWaitTimeout 30s）。
		// 30s 默认在「容量恰好打满断言拒绝」的用例里白等（CI 实测把 pkg/server 拖到 5min+），
		// 生产语义不变（默认 30s 排队等释放，超时按容量不足拒绝）。
		timeout := q.waitTimeout
		if timeout <= 0 {
			timeout = capacity.DefaultWaitTimeout
		}
		if err := q.sm.WaitReserve(ctx, size, q.cat, timeout); err != nil {
			res.releaseScope()
			res.releasePool()
			return nil, err
		}
		res.smPre = size
	}
	return &res, nil
}

func (q *QuotaFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, relPath string, r io.Reader, size, mtime int64) error {
	logicalSize := size
	// 记账口径折算（见 `phys` 字段注释）：**入账前**把逻辑长度折成本卷物理占用。
	// 只在此处折一次，下方 reserve/Adjust/Commit/smAdoptOverwrite 均以折算后的值为准；
	// 传给 inner 的仍必须是逻辑长度（inner 可能据此初始化 meta 计算器等）。
	size = q.physSize(size)
	// 覆盖写差分（P1）：备份引擎对 manifest 不匹配的同 rel 做覆盖写、且每轮重写 manifest；
	// 原实现只 TryReserve+Commit(size) 而无 prev 差分 → 旧字节永不释放，Scope/池随每轮备份
	// 单调上涨 → 后续上传/备份被 507 误拒（对照上传路径 Commit(prev,written) 与 multipart
	// Adjust(prev,total)）。预留同样只按净增量：旧字节已计入占用，若覆盖写仍预留全量，
	// 配额恰好用满时连同大小覆盖都会被 507/超时误拒。
	prev := q.statSize(ctx, relPath)
	reserveSize := max(size-prev, 0)
	res, err := q.reserve(ctx, reserveSize)
	if err != nil {
		return fmt.Errorf("备份目标配额不足: %w", err)
	}
	if res == nil {
		return q.inner.WriteFile(ctx, key, relPath, r, logicalSize, mtime)
	}
	if werr := q.inner.WriteFile(ctx, key, relPath, r, logicalSize, mtime); werr != nil {
		res.Release()
		return werr
	}
	if prev > 0 {
		// 覆盖：占用从 prev 调到 size（负 diff 沿父链按本层实际生效量传播）。
		if q.scope != nil {
			q.scope.Adjust(prev, size)
			res.scope.Release()
		}
		if q.pool != nil {
			q.pool.Adjust(prev, size)
			res.pool.Release()
		}
		res.smAdoptOverwrite(prev, size)
	} else {
		res.Commit(size)
	}
	return nil
}

// statSize 取目标已存在文件大小（不存在/目录/失败 → 0）。
//
// 口径：`inner.Stat`（链尾 `RootFS`）返回的是 **`LogicalSize`（明文长度）** ⇒ 必须折算为物理，
// 否则覆盖写的 `prev` 与结算值不同源 ⇒ 每次覆盖写泄漏 `(物理 − 逻辑)`（幽灵占用/反向漂移）。
func (q *QuotaFS) statSize(ctx context.Context, relPath string) int64 {
	e, err := q.inner.Stat(ctx, relPath)
	if err != nil || e == nil || e.IsDir {
		return 0
	}
	return q.physSize(e.Size)
}

// releaseBytes 从 scope/pool 扣减已确认占用 n（删除/覆盖改名时对称释放，C-MAJOR-2 同语义）。
func (q *QuotaFS) releaseBytes(n int64) {
	if n <= 0 {
		return
	}
	if q.scope != nil {
		q.scope.Adjust(n, 0)
	}
	if q.pool != nil {
		q.pool.Adjust(n, 0)
	}
	if q.sm != nil {
		q.sm.Release(n, q.cat)
	}
}

func (q *QuotaFS) ListDir(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return q.inner.ListDir(ctx, p)
}

func (q *QuotaFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return q.inner.Stat(ctx, p)
}

func (q *QuotaFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	return q.inner.OpenRead(ctx, p)
}

func (q *QuotaFS) Rename(ctx context.Context, from, to string) error {
	// 覆盖改名（manifest .tmp → 正式名）：目标旧字节已计入账本 → 释放（源字节已在
	// WriteFile 时计入，改名后仍代表同一批字节，不再重计）。
	prevDest := q.statSize(ctx, to)
	if err := q.inner.Rename(ctx, from, to); err != nil {
		return err
	}
	q.releaseBytes(prevDest)
	return nil
}

func (q *QuotaFS) Delete(ctx context.Context, p string) error {
	prev := q.statSize(ctx, p)
	if err := q.inner.Delete(ctx, p); err != nil {
		return err
	}
	q.releaseBytes(prev)
	return nil
}

// Inner 暴露被包装 FS（供 syncpkg.Innermost 下探最内层原始卷——staging 能力判定依赖）。
func (q *QuotaFS) Inner() syncpkg.FS { return q.inner }

// WithStagingQuota 转发到内层（P1：外层不转发会让 ApplyStagingQuota 静默不包 gate）。
func (q *QuotaFS) WithStagingQuota(t syncpkg.StagingQuotaTracker) {
	if sc, ok := q.inner.(syncpkg.StagingQuotaCapable); ok {
		sc.WithStagingQuota(t)
	}
}

func (q *QuotaFS) MakeDir(ctx context.Context, p string) error {
	return q.inner.MakeDir(ctx, p)
}

// _ 编译期断言：QuotaFS 实现 sync.FS。
var _ syncpkg.FS = (*QuotaFS)(nil)

// NewQuotaFS 包装备份目标写面：逐文件写前在三本账上预留（owner user 桶 Scope +
// 目标卷容量池 + 本地卷目标的持久容量账本），超限拒绝、写成功 Commit、失败 Release。
//
//   - scope/pool 可 nil（未装配 = 不记该账）；
//   - sm 仅本地卷目标传（外部卷无本地容量账本）；
//   - phys 是记账口径折算（nil = 恒等）：加密卷传 storage.EncryptedPhysicalSize，
//     必须与上传路径同源（`files.RootPhysSizer`），否则「备份按逻辑、上传按物理」
//     会让 owner 配额永不收敛（G1）。
func NewQuotaFS(inner syncpkg.FS, scope *quota.Scope, pool *quota.Pool,
	sm *capacity.StorageManager, cat capacity.StorageCategory,
	log *slog.Logger, waitTimeout time.Duration, phys func(int64) int64) syncpkg.FS {
	return &QuotaFS{inner: inner, scope: scope, pool: pool, sm: sm, cat: cat,
		log: log, waitTimeout: waitTimeout, phys: phys}
}
