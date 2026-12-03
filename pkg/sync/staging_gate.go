// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// staging_gate.go 实现**默认强制**的本地 staging 配额门卫（用户裁定 2026-10-10：
// 独立 staging Scope + 全部外部卷强制；不需要 staging 或只占部分空间的卷**显式实现**
// StagingQuotaExempt 才豁免，获取配额句柄后自行接管的卷实现 StagingQuotaCapable）。
//
// 机制化保证（防新卷遗漏）：装配层对所有外部卷 `be.FS()` **统一包 StagingQuotaGateFS**
// ——WriteFile 前预留 size 到独立 staging Scope、写后释放。未实现任何豁免/自管接口的
// 卷默认被强制预留（fail-safe：宁多勿漏，本地磁盘打满风险由装配层统一兜底，不依赖
// 卷实现者自觉）。

import (
	"context"
	"fmt"
	"io"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// innerFS 是**透明装饰器**（暴露被包装内层 FS 的包装层，如 trusted 的 Guard/Wrap、
// capacity.CapacityFS、本包的 StagingQuotaGateFS）的统一标记。Innermost 据此逐层下探，
// 使「卷自身能力」（豁免/自管）的判定不被转发层污染。
type innerFS interface{ Inner() FS }

// Innermost 逐层剥去透明装饰器，返回**最内层原始 FS**（无限/自环防御）。
// 能力探测必须用它：装饰器会无条件回显可选能力接口（透传契约），直接对装饰层做类型
// 断言会恒真，从而击穿「默认强制 gate」等分支（P0：staging 配额门卫恒被跳过）。
func Innermost(fs FS) FS {
	for {
		u, ok := fs.(innerFS)
		if !ok {
			return fs
		}
		nxt := u.Inner()
		if nxt == nil || nxt == fs {
			return fs
		}
		fs = nxt
	}
}

// StagingQuotaExempted 报告**最内层原始卷**是否显式豁免本地 staging 记账。
func StagingQuotaExempted(fs FS) bool {
	if ex, ok := Innermost(fs).(StagingQuotaExempt); ok {
		return ex.ExemptStagingQuota()
	}
	return false
}

// ApplyStagingQuota 按用户裁定（2026-10-10）对任意 FS 施加本地 staging 配额：
//   - 最内层原始卷显式豁免（StagingQuotaExempt）→ 原样返回；
//   - 最内层原始卷自管（StagingQuotaCapable）→ 经外层透明转发注入句柄后原样返回；
//   - 否则包 StagingQuotaGateFS 强制预留/释放（fail-safe：新卷未实现也不漏）。
//
// q == nil（未装配独立 staging 配额）→ 原样返回（零回归）。
// **判据一律基于 Innermost(fs)**：直接对 `fs` 做断言会被装饰器透传接口恒真击穿。
func ApplyStagingQuota(fs FS, q StagingQuotaTracker) FS {
	if StagingQuotaExempted(fs) {
		return fs
	}
	if q == nil {
		return fs
	}
	if _, ok := Innermost(fs).(StagingQuotaCapable); ok {
		if sc, ok := fs.(StagingQuotaCapable); ok {
			sc.WithStagingQuota(q) // 外层透传至最内层自管卷
		}
		return fs
	}
	return WrapStagingQuota(fs, q)
}

// StagingQuotaGateFS 包装任意 FS 的本地 staging 配额门卫：WriteFile 前经
// StagingQuotaTracker.ReserveUsage(size) 预留、写后 ReleaseUsage——本地磁盘防打满。
// 所有 FS 方法透明委派 inner（gate 只拦截写路径）。
type StagingQuotaGateFS struct {
	inner FS
	quota StagingQuotaTracker
}

// WrapStagingQuota 包装 fs 为带 staging 配额门卫的 FS（quota nil = 不记账直通——
// 无独立 staging Scope 装配时零回归）。
func WrapStagingQuota(fs FS, q StagingQuotaTracker) *StagingQuotaGateFS {
	return &StagingQuotaGateFS{inner: fs, quota: q}
}

// Inner 返回底层 FS（透明装饰器标记：使 Innermost/Wrap 能下探，避免把本转发层误判为
// 「卷自带 meta/能力」——P0 同源缺陷的纵深防御）。
func (g *StagingQuotaGateFS) Inner() FS { return g.inner }

func (g *StagingQuotaGateFS) ListDir(ctx context.Context, path string) ([]Entry, error) {
	return g.inner.ListDir(ctx, path)
}
func (g *StagingQuotaGateFS) Stat(ctx context.Context, path string) (*Entry, error) {
	return g.inner.Stat(ctx, path)
}

// SourceStat 转发「非合成 Stat」（R21/R24）：本层不改写 Stat，故等价转发；内层无该能力时
// 回落普通 Stat（旧装饰器链，行为不变）。
func (g *StagingQuotaGateFS) SourceStat(ctx context.Context, path string) (*Entry, error) {
	if ss, ok := g.inner.(SourceStatter); ok {
		return ss.SourceStat(ctx, path)
	}
	return g.inner.Stat(ctx, path)
}
func (g *StagingQuotaGateFS) OpenRead(ctx context.Context, path string) (io.ReadCloser, error) {
	return g.inner.OpenRead(ctx, path)
}
func (g *StagingQuotaGateFS) WriteFile(ctx context.Context, key LogicalKey, path string, r io.Reader, size, mtime int64) error {
	if g.quota == nil {
		return g.inner.WriteFile(ctx, key, path, r, size, mtime)
	}
	if size > 0 {
		if err := g.quota.ReserveUsage(ctx, size); err != nil {
			return err
		}
		defer g.quota.ReleaseUsage(size)
		return g.inner.WriteFile(ctx, key, path, r, size, mtime)
	}
	// **未知长度**（ContentLength=-1 / copyMeta 类，评审 F3）：写前无从预留，改为读取中按
	// **实测**增量预留——配额耗尽时 Read 阻塞（写路径获得背压），写完释放实测总量。此前直接
	// 透传 size，而 tracker 对 size<=0 是 no-op ⇒ staging 对这类写完全不记账（并发流式写可
	// 打满本地盘而配额不可见）。
	rr := newReservingReader(ctx, g.quota, r)
	defer rr.release()
	return g.inner.WriteFile(ctx, key, path, rr, size, mtime)
}
func (g *StagingQuotaGateFS) Rename(ctx context.Context, from, to string) error {
	return g.inner.Rename(ctx, from, to)
}
func (g *StagingQuotaGateFS) Delete(ctx context.Context, path string) error {
	return g.inner.Delete(ctx, path)
}
func (g *StagingQuotaGateFS) MakeDir(ctx context.Context, path string) error {
	return g.inner.MakeDir(ctx, path)
}

// ---- 能力透传（P1-5 修复）：gate 是最外层装饰器时必须透明转发可选能力，
// 否则转存的 WriteIfAbsent/ReserveSpace/meta.Provider/damaged 标记/staging 豁免/自管
// 会在此层被吞（断言落在 gate 上恒 false），与「门卫只拦截写路径」的定位矛盾。
// 写类能力（WriteIfAbsent）与 WriteFile 同语义：预留 → 写 → 释放。----

// WriteIfAbsent 委托 inner（预留在前、释放在后；inner 未实现 → ErrUnsupported 供调用方回落）。
// 未知长度（size<=0）与 WriteFile 同口径：读取中按实测增量预留（评审 F3）。
func (g *StagingQuotaGateFS) WriteIfAbsent(ctx context.Context, path string, r io.Reader, size, mtime int64) (bool, error) {
	pia, ok := g.inner.(WriteIfAbsent)
	if !ok {
		return false, fmt.Errorf("sync: 底层未实现 WriteIfAbsent: %w", ErrUnsupported)
	}
	if g.quota == nil {
		return pia.WriteIfAbsent(ctx, path, r, size, mtime)
	}
	if size > 0 {
		if err := g.quota.ReserveUsage(ctx, size); err != nil {
			return false, err
		}
		defer g.quota.ReleaseUsage(size)
		return pia.WriteIfAbsent(ctx, path, r, size, mtime)
	}
	rr := newReservingReader(ctx, g.quota, r)
	defer rr.release()
	return pia.WriteIfAbsent(ctx, path, rr, size, mtime)
}

// reservingReader 是**未知长度写**的 staging 记账适配器（评审 F3）：每读取 n 字节即预留 n
// （实测口径，声明长度无从依赖），使 staging 配额在写期间即生效（Read 阻塞=背压）；写完由
// 调用方 release 累计预留。仅由写路径单 goroutine 消费，无需同步。
//
// ctx/quota 经**闭包**捕获（不把 context.Context 放进结构体——containedctx 门禁 + 生命周期
// 语义：本适配器的存活期严格短于构造它的调用栈）。
type reservingReader struct {
	r            io.Reader
	reserve      func(int64) error
	releaseQuota func(int64)
	reserved     int64
}

func newReservingReader(ctx context.Context, q StagingQuotaTracker, r io.Reader) *reservingReader {
	return &reservingReader{
		r:            r,
		reserve:      func(n int64) error { return q.ReserveUsage(ctx, n) },
		releaseQuota: q.ReleaseUsage,
	}
}

func (rr *reservingReader) Read(p []byte) (int, error) {
	n, err := rr.r.Read(p)
	if n > 0 {
		if rerr := rr.reserve(int64(n)); rerr != nil {
			return n, rerr // 预留失败（永久不足/ctx 取消）→ 中断写，调用方清理半截
		}
		rr.reserved += int64(n)
	}
	return n, err
}

// release 释放本次写累计预留的实测总量（幂等）。
func (rr *reservingReader) release() {
	if rr.reserved > 0 {
		rr.releaseQuota(rr.reserved)
		rr.reserved = 0
	}
}

// ReserveSpace 委托 inner（容量预检，不涉及本地 staging 记账）。
func (g *StagingQuotaGateFS) ReserveSpace(ctx context.Context, path string, size int64) error {
	if rs, ok := g.inner.(ReserveSpace); ok {
		return rs.ReserveSpace(ctx, path, size)
	}
	return fmt.Errorf("sync: 底层未实现 ReserveSpace: %w", ErrUnsupported)
}

// LookupByChecksum 转发「按内容反查」（R21/R24；只读，不涉及配额记账）。
func (g *StagingQuotaGateFS) LookupByChecksum(checksum string) []string {
	if cl, ok := g.inner.(ContentLocator); ok {
		return cl.LookupByChecksum(checksum)
	}
	return nil
}

// IsLocalVolume 委托 inner（本地性自述不涉及路径）。
func (g *StagingQuotaGateFS) IsLocalVolume() bool {
	if lv, ok := g.inner.(LocalVolume); ok {
		return lv.IsLocalVolume()
	}
	return false
}

// WriteFromStagedPath 委托 inner（staging 复用路径不额外预留：数据由调用方暂存且已被 gate
// 按 1× 预留，再预留会双计。未实现 → ErrUnsupported）。
func (g *StagingQuotaGateFS) WriteFromStagedPath(ctx context.Context, relPath, stagedPath string, size, mtime int64) error {
	sp, ok := g.inner.(StagedPathReuse)
	if !ok {
		return fmt.Errorf("sync: 底层未实现 WriteFromStagedPath: %w", ErrUnsupported)
	}
	return sp.WriteFromStagedPath(ctx, relPath, stagedPath, size, mtime)
}

// Move 委托 inner（inner 未实现 → ErrUnsupported）。
func (g *StagingQuotaGateFS) Move(ctx context.Context, from, to string) error {
	if mv, ok := g.inner.(Mover); ok {
		return mv.Move(ctx, from, to)
	}
	return fmt.Errorf("sync: 底层未实现 Move: %w", ErrUnsupported)
}

// Copy 委托 inner（inner 未实现 → ErrUnsupported）。
func (g *StagingQuotaGateFS) Copy(ctx context.Context, from, to string) error {
	if cp, ok := g.inner.(Copier); ok {
		return cp.Copy(ctx, from, to)
	}
	return fmt.Errorf("sync: 底层未实现 Copy: %w", ErrUnsupported)
}

// Link 委托 inner（inner 未实现 → ErrUnsupported）。
func (g *StagingQuotaGateFS) Link(ctx context.Context, from, to string) error {
	if lk, ok := g.inner.(Linker); ok {
		return lk.Link(ctx, from, to)
	}
	return fmt.Errorf("sync: 底层未实现 Link: %w", ErrUnsupported)
}

// OpenRangeRead 委托 inner（inner 未实现 → ErrUnsupported）。
func (g *StagingQuotaGateFS) OpenRangeRead(ctx context.Context, path string, offset, size int64) (io.ReadCloser, error) {
	if rr, ok := g.inner.(RangeReader); ok {
		return rr.OpenRangeRead(ctx, path, offset, size)
	}
	return nil, fmt.Errorf("sync: 底层未实现 OpenRangeRead: %w", ErrUnsupported)
}

// DirectURL 委托 inner（inner 未实现 → ErrUnsupported）。
func (g *StagingQuotaGateFS) DirectURL(ctx context.Context, relPath string) (string, bool, error) {
	if d, ok := g.inner.(DirectURLProvider); ok {
		return d.DirectURL(ctx, relPath)
	}
	return "", false, fmt.Errorf("sync: 底层未实现 DirectURL: %w", ErrUnsupported)
}

// FileMeta 委托 inner（meta.Provider：转存读端分块校验 / 下载校验消费）。
func (g *StagingQuotaGateFS) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	if pv, ok := g.inner.(meta.Provider); ok {
		return pv.FileMeta(ctx, rel)
	}
	return nil, fmt.Errorf("sync: 底层未实现 FileMeta: %w", ErrUnsupported)
}

// ChecksumAndSize 转发可选能力（R21）。
func (g *StagingQuotaGateFS) ChecksumAndSize(ctx context.Context, rel string) (string, int64, error) {
	if cp, ok := g.inner.(meta.ChecksumProvider); ok {
		return cp.ChecksumAndSize(ctx, rel)
	}
	return "", 0, fmt.Errorf("sync: 底层未实现 ChecksumAndSize: %w", ErrUnsupported)
}

// RegisterMeta 委托 inner（presign 直传 meta 登记）。
func (g *StagingQuotaGateFS) RegisterMeta(ctx context.Context, rel string, size int64, sha256 string, mtime int64, extra map[string]any) error {
	r, ok := g.inner.(MetaRegistrar)
	if !ok {
		return fmt.Errorf("sync: 底层未实现 RegisterMeta: %w", ErrUnsupported)
	}
	return r.RegisterMeta(ctx, rel, size, sha256, mtime, extra)
}

// UpdateMetaExtra 委托 inner（damaged 源完整性 / transfer_verified 旁路标记）。
func (g *StagingQuotaGateFS) UpdateMetaExtra(ctx context.Context, rel string, extra map[string]any) error {
	ue, ok := g.inner.(interface {
		UpdateMetaExtra(ctx context.Context, rel string, extra map[string]any) error
	})
	if !ok {
		return fmt.Errorf("sync: 底层未实现 UpdateMetaExtra: %w", ErrUnsupported)
	}
	return ue.UpdateMetaExtra(ctx, rel, extra)
}

// WithStagingQuota 委托 inner（StagingQuotaCapable 自管：注入配额句柄）。
func (g *StagingQuotaGateFS) WithStagingQuota(q StagingQuotaTracker) {
	if qc, ok := g.inner.(StagingQuotaCapable); ok {
		qc.WithStagingQuota(q)
	}
}

// ExemptStagingQuota 委托 inner（StagingQuotaExempt 显式豁免）。
func (g *StagingQuotaGateFS) ExemptStagingQuota() bool {
	if ex, ok := g.inner.(StagingQuotaExempt); ok {
		return ex.ExemptStagingQuota()
	}
	return false
}

// 编译期断言：gate 实现全部能力接口（能力透传契约，防未来新增能力接口后遗漏）。
var (
	_ FS                  = (*StagingQuotaGateFS)(nil)
	_ StagedPathReuse     = (*StagingQuotaGateFS)(nil)
	_ WriteIfAbsent       = (*StagingQuotaGateFS)(nil)
	_ ReserveSpace        = (*StagingQuotaGateFS)(nil)
	_ LocalVolume         = (*StagingQuotaGateFS)(nil)
	_ Mover               = (*StagingQuotaGateFS)(nil)
	_ Copier              = (*StagingQuotaGateFS)(nil)
	_ Linker              = (*StagingQuotaGateFS)(nil)
	_ RangeReader         = (*StagingQuotaGateFS)(nil)
	_ DirectURLProvider   = (*StagingQuotaGateFS)(nil)
	_ meta.Provider       = (*StagingQuotaGateFS)(nil)
	_ StagingQuotaCapable = (*StagingQuotaGateFS)(nil)
	_ StagingQuotaExempt  = (*StagingQuotaGateFS)(nil)
)

// ListDirNames 转发轻量列举（未实现时回落 ListDir）。
func (g *StagingQuotaGateFS) ListDirNames(ctx context.Context, path string) ([]Entry, error) {
	if nl, ok := AssertNameLister(g.inner); ok {
		return nl.ListDirNames(ctx, path)
	}
	return g.inner.ListDir(ctx, path)
}

// ListDirWithMD5 转发带摘要列举（未实现时回落 ListDir）：与 ListDirNames 同理，
// 装饰器漏转发 ⇒ 消费方退回昂贵路径（baidupcs 逐文件 meta，实测慢 95 倍）。
func (g *StagingQuotaGateFS) ListDirWithMD5(ctx context.Context, path string) ([]Entry, error) {
	if ml, ok := AssertMD5Lister(g.inner); ok {
		return ml.ListDirWithMD5(ctx, path)
	}
	return g.ListDir(ctx, path)
}

// _ 能力断言：StagingQuotaGateFS 必须转发 NameLister。
var (
	_ NameLister = (*StagingQuotaGateFS)(nil)

	_ MD5Lister = (*StagingQuotaGateFS)(nil)
)

// 编译期能力断言（门禁 R21）：透明装饰器必须声明全部 `pkg/sync` 可选能力，否则上层
// `fs.(能力)` 断言恒 false ⇒ **静默降级**（批量校验 / 秒传刷新被悄悄跳过）。
var (
	_ BatchVerifier    = (*StagingQuotaGateFS)(nil)
	_ RapidRefresher   = (*StagingQuotaGateFS)(nil)
	_ CacheInvalidator = (*StagingQuotaGateFS)(nil)
)

// VerifyMany 转发批量校验（透明装饰器必须转发，否则上层 `AssertBatchVerifier` 恒 false）。
//
// 底层未实现该能力 ⇒ 返回 **nil**：调用方（secretdata.verifyBatchAndRepair）已有「结果长度
// 与请求不符 ⇒ 无法判定 ⇒ 跳过批量校验」的防御分支，且 Put 内部本就逐块即时复核 ⇒ 零回归。
// **不得**返回「全部 mismatch」——那会被读成需要重传而触发无谓重传。
func (g *StagingQuotaGateFS) VerifyMany(ctx context.Context, items []VerifyItem) []VerifyResult {
	bv, ok := g.inner.(BatchVerifier)
	if !ok {
		return nil
	}
	return bv.VerifyMany(ctx, items)
}

// RapidRefresh 转发秒传刷新（零传输刷新远端 meta）；底层未实现 ⇒ ErrUnsupported（调用方回落重传）。
func (g *StagingQuotaGateFS) RapidRefresh(ctx context.Context, item VerifyItem) (bool, error) {
	rr, ok := g.inner.(RapidRefresher)
	if !ok {
		return false, fmt.Errorf("StagingQuotaGateFS: 底层未实现 RapidRefresh: %w", ErrUnsupported)
	}
	return rr.RapidRefresh(ctx, item)
}

// ---- 存储审查能力转发（2026-11-11 能力下沉 pkg/sync 后必须转发）----
//
// 为什么必须转发：装饰器不实现这两个接口时，上层 `fs.(StorageInspector)` 断言恒 false ⇒
// **静默降级**（把"底层支持审查"误判为"不支持"）。底层未实现 ⇒ 返回 ErrUnsupported，
// 由调用方按"未实现"处置，而**不是**让断言失败。
func (g *StagingQuotaGateFS) Trace(ctx context.Context, rel string, mode InspectMode) (*PathTrace, error) {
	if f, ok := any(g.inner).(StorageInspector); ok {
		return f.Trace(ctx, rel, mode)
	}
	return nil, ErrUnsupported
}

func (g *StagingQuotaGateFS) Explain(ctx context.Context, realRel string, mode InspectMode) (*RealExplanation, error) {
	if f, ok := any(g.inner).(StorageInspector); ok {
		return f.Explain(ctx, realRel, mode)
	}
	return nil, ErrUnsupported
}

func (g *StagingQuotaGateFS) TraceTree(ctx context.Context, rel string, depth int, mode InspectMode) (*PathTrace, error) {
	if f, ok := any(g.inner).(TreeInspector); ok {
		return f.TraceTree(ctx, rel, depth, mode)
	}
	return nil, ErrUnsupported
}

// ---- 目录 meta 清理能力转发（2026-11-12 能力下沉 pkg/sync 后必须转发）----
//
// 与审查能力同口径：装饰器不实现 ⇒ 上层 `fs.(DirMetaCleaner)` 断言恒 false ⇒ 静默降级；
// 底层未实现 ⇒ ErrUnsupported（调用方按"未实现"处置，而不是让断言失败）。
func (g *StagingQuotaGateFS) CleanupStaleDirMeta(ctx context.Context, container string) (int, error) {
	if c, ok := any(g.inner).(DirMetaCleaner); ok {
		return c.CleanupStaleDirMeta(ctx, container)
	}
	return 0, ErrUnsupported
}

// InvalidateCachedObject 转发缓存失效（R21 透明装饰器契约）：卷层在检测到解密/校验失败时
// 调用它让缓存失效并回源重取；本层不判定内容（只看密文窗口，不知道边界）。
func (g *StagingQuotaGateFS) InvalidateCachedObject(ctx context.Context, rel string) error {
	ci, ok := any(g.inner).(CacheInvalidator)
	if !ok {
		return nil // 底层无缓存能力 ⇒ no-op（无缓存时无需失效）
	}
	return ci.InvalidateCachedObject(ctx, rel)
}

var (
	_ StorageInspector = (*StagingQuotaGateFS)(nil)
	_ TreeInspector    = (*StagingQuotaGateFS)(nil)
	_ DirMetaCleaner   = (*StagingQuotaGateFS)(nil)
	_ SourceStatter    = (*StagingQuotaGateFS)(nil)
)

// 编译期契约：本装饰器必须支持 `DecoratorCapabilities` 的**全部**共同可选能力
// ⇒ 新增可选能力（加入该聚合接口）会**在此处编译失败**，强制补齐转发。
var (
	_ DecoratorCapabilities = (*StagingQuotaGateFS)(nil)
)

// 编译期断言：StagingQuotaGateFS 必须转发「按内容反查」（R21/R24，漏转发会静默降级）。
var (
	_ ContentLocator = (*StagingQuotaGateFS)(nil)
)

// OrphanChunks 转发「孤儿审计」可选能力（R21/R24：聚合接口强制，漏转发编译期失败）。
// 只读、无副作用 ⇒ 直接委托；底层未实现 ⇒ ErrUnsupported（调用方按"不支持"处理）。
func (g *StagingQuotaGateFS) OrphanChunks(ctx context.Context) (OrphanReport, error) {
	if a, ok := g.inner.(OrphanAuditor); ok {
		return a.OrphanChunks(ctx)
	}
	return OrphanReport{}, fmt.Errorf("StagingQuotaGateFS: 底层未实现孤儿审计: %w", ErrUnsupported)
}

// 编译期断言：必须转发「孤儿审计」能力（R21/R24）。
var (
	_ OrphanAuditor = (*StagingQuotaGateFS)(nil)
)

// AuditMeta 转发「元数据审计」可选能力（R21/R24：聚合接口强制）。
func (g *StagingQuotaGateFS) AuditMeta(ctx context.Context) (MetaAuditReport, error) {
	if a, ok := g.inner.(MetaAuditor); ok {
		return a.AuditMeta(ctx)
	}
	return MetaAuditReport{}, fmt.Errorf("StagingQuotaGateFS: 底层未实现元数据审计: %w", ErrUnsupported)
}

// 编译期断言：必须转发「元数据审计」能力（R21/R24）。
var (
	_ MetaAuditor = (*StagingQuotaGateFS)(nil)
)
