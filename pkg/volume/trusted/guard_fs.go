// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trusted

// guard_fs.go 实现 **meta 桶隔离守卫**（分层隔离第 2 层，用户裁定：完全隔离——
// 禁止业务层操作内部元数据桶）。
//
// 背景：可信卷的 sidecar 与凭据（credentials.json）、云任务状态、sync 持久化等
// **关键内部数据**都落在 `meta/` 功能桶。业务层（下载/备份/同步/直传/secrets 等）
// 若拿到能触达 meta 桶的 FS，即可绕过可信层读写 sidecar/凭据——信任保证被旁路。
//
// 本包装器把 meta 桶从业务层 keyspace 中**结构性移除**（fail-closed）：所有 FS 方法
// 的路径参数经 volume.BucketOf 判定，命中 `meta` 桶 → 拒绝（ErrInvalidPath 类）；
// 其余功能命名空间（user/cloud/archive/chunk/version/trash/secrets/backup 等——
// 它们各有正当业务用途，且不承载敏感内部数据）放行透传。
//
// 与 trusted.Wrap 组合为**门面**：业务层只能拿到 `guard(wrapped)`——meta 桶既被
// Wrap 隐藏过滤（读侧）又被 guard 拒绝（写侧/任意方法），类型层面不可达。

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// MetaExtraUpdater 是旁路 Extra 更新能力接口（damaged 源完整性 / transfer_verified 标记
// 写入 meta.Extra）。trusted.Wrap 装饰器实现；Guard 透传（P0-1 修复——生产链
// Guard(Wrap(fs)) 此前遮蔽，cloud transfer 的 metaExtraUpdater 断言恒落空，旁路标记
// 静默丢失）。cloud 侧私有 metaExtraUpdater 接口按方法集匹配，无需引用本类型。
type MetaExtraUpdater interface {
	UpdateMetaExtra(ctx context.Context, rel string, extra map[string]any) error
}

// MetaBucketGuard 是 meta 桶隔离守卫（实现 syncpkg.FS，透明委托 inner）。
// inner 可为可信卷装饰器（Wrap 后）或裸 FS——守卫只做桶判定，与可信增强正交。
type MetaBucketGuard struct {
	inner syncpkg.FS
}

// Guard 包装 inner 为 meta 桶隔离视图（业务层 FS 门面的第二层）。
func Guard(inner syncpkg.FS) *MetaBucketGuard {
	return &MetaBucketGuard{inner: inner}
}

// Inner 返回被守卫的底层 FS。
//
// **不是死代码**（2026-12-07 实测教训）：本包 `transparentUnwrapper` 接口由
// `innermost()` 用**类型断言**逐层剥装饰器（`fs.(transparentUnwrapper)`）。
// 直接调用点为 0 ≠ 无人使用 —— 删掉它会让 `innermost()` 不再把 MetaBucketGuard
// 视为透明装饰器 ⇒ 可信卷拿不到底层真实 FS ⇒ sidecar/配额/copy 全部 500
// （E2E `TestE2E_CLI_Cp_*` 当场抓到）。
//
// 判据：删「看起来无调用」的方法前，必须查它是否是某个接口的**隐式实现**
// （`interface{}` 断言 / 类型集合）—— 按方法名 grep 看不到这类断言。
func (g *MetaBucketGuard) Inner() syncpkg.FS { return g.inner }

// 编译期确认它参与 transparentUnwrapper 契约（删掉会破坏 innermost 的剥离链）。
var _ transparentUnwrapper = (*MetaBucketGuard)(nil)

// WriteFromStagedPath 转发 staging 路径复用能力（先守卫 relPath 再委托 inner）。
func (g *MetaBucketGuard) WriteFromStagedPath(ctx context.Context, relPath, stagedPath string, size, mtime int64) error {
	if err := g.guardPath(relPath); err != nil {
		return err
	}
	sp, ok := g.inner.(syncpkg.StagedPathReuse)
	if !ok {
		return fmt.Errorf("trusted: 底层未实现 WriteFromStagedPath: %w", syncpkg.ErrUnsupported)
	}
	return sp.WriteFromStagedPath(ctx, relPath, stagedPath, size, mtime)
}

// guardPath 判定路径是否触达 meta 桶（fail-closed 拒绝）。owner 前缀共享卷经
// volume.BucketOf 结构识别（首段/次段），用户真实目录 `user/dir/meta/x` 的桶段是
// user（meta 是用户子目录，放行——用户目录可叫保留名，用户裁定）。
//
// P2-2 修复：**先归一/拒绝逃逸**——守卫不能依赖调用方归一。否则 `user/../meta/x`
// 经 BucketOf 被判为 user 桶（首段命中保留桶）而放行，inner（LocalFS 等）归一后实际
// 落到 meta 桶（凭据/ sidecar 可达）。同理拒绝空段/`.`/`..`/绝对路径。
func (g *MetaBucketGuard) guardPath(p string) error {
	if p == "" {
		return nil // 桶根/空路径不触达 meta
	}
	// 拒绝反斜杠/NUL（Windows 分隔符绕过：guardPath 只按 "/" 切段，而 inner
	// LocalFS 在 Windows 上会把 "\\" 归一为 "/" 再 path.Clean——`user\..\meta\x`
	// 会绕过桶判定落到 meta 桶。fail-closed 拒绝，不依赖调用方归一；P2 对抗评审）。
	if strings.ContainsAny(p, "\\\x00") {
		return fmt.Errorf("trusted: 路径含非法字符（反斜杠/NUL）: %q", p)
	}
	// 盘符前缀（Windows `C:/x`、`c:foo`）：本守卫只按 "/" 切段，盘符形式结构上不是
	// 「绝对路径」，故需显式拒。**当前实际逃逸已被下层拦下**（fsutil.SanitizeRelPath 的
	// windows 分支拒 `p[1]==':'`；LocalFS confine/within 二次兜底）——此处按**守卫自身
	// fail-closed 口径**统一拒绝，不依赖调用方/内层归一。仅影响「首段为单字母+冒号」的
	// 路径（Windows 本就禁 ':'；Linux 上极罕见且无合法用例）。
	// 盘符判据**按段**检查（m8 修复：此前只看首段两字节，`a/C:/x` 这类中段盘符漏判）。
	// 判据精确到「整段恰为 `<字母>:`」——`C:`/`a/C:` 拒；名称里含冒号的合法文件
	// （POSIX 允许，如 `a:b.txt`）与盘符相对形式（`c:foo`，Windows 上开文件时由 OS/
	// 下层 SanitizeRelPath 拒）不误伤。
	for seg := range strings.SplitSeq(p, "/") {
		if len(seg) == 2 && seg[1] == ':' && isASCIILetter(seg[0]) {
			return fmt.Errorf("trusted: 路径不得含盘符段: %q", p)
		}
	}
	if strings.HasPrefix(p, "/") {
		return fmt.Errorf("trusted: 路径不得为绝对路径: %q", p)
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("trusted: 路径含非法段（空/./..）: %q", p)
		}
	}
	if bucket, _, ok := volume.BucketOf(p); ok && bucket == "meta" {
		return fmt.Errorf("trusted: meta 桶不可达（业务层隔离）: %q", p)
	}
	return nil
}

// isASCIILetter 报告 b 是否为 ASCII 字母（盘符前缀判定用）。
func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// ListDir 委托 inner（meta 桶隔离：目录枚举路径同样守卫）。
func (g *MetaBucketGuard) ListDir(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	if err := g.guardPath(p); err != nil {
		return nil, err
	}
	return g.inner.ListDir(ctx, p)
}

// Stat 委托 inner（meta 桶路径 → fail-closed 拒绝，防凭据/sidecar 探测）。
func (g *MetaBucketGuard) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	if err := g.guardPath(p); err != nil {
		return nil, err
	}
	return g.inner.Stat(ctx, p)
}

// OpenRead 委托 inner（meta 桶路径 → 拒绝）。
func (g *MetaBucketGuard) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	if err := g.guardPath(p); err != nil {
		return nil, err
	}
	return g.inner.OpenRead(ctx, p)
}

// WriteFile 委托 inner（meta 桶路径 → 拒绝——业务层不能写 sidecar/凭据）。
func (g *MetaBucketGuard) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, size, mtime int64) error {
	if err := g.guardPath(p); err != nil {
		return err
	}
	return g.inner.WriteFile(ctx, key, p, r, size, mtime)
}

// Rename 委托 inner（源/目标任一路径触达 meta 桶 → 拒绝）。
func (g *MetaBucketGuard) Rename(ctx context.Context, from, to string) error {
	if err := g.guardPath(from); err != nil {
		return err
	}
	if err := g.guardPath(to); err != nil {
		return err
	}
	return g.inner.Rename(ctx, from, to)
}

// Delete 委托 inner（meta 桶路径 → 拒绝——业务层不能删 sidecar/凭据）。
func (g *MetaBucketGuard) Delete(ctx context.Context, p string) error {
	if err := g.guardPath(p); err != nil {
		return err
	}
	return g.inner.Delete(ctx, p)
}

// MakeDir 委托 inner（meta 桶路径 → 拒绝）。
func (g *MetaBucketGuard) MakeDir(ctx context.Context, p string) error {
	if err := g.guardPath(p); err != nil {
		return err
	}
	return g.inner.MakeDir(ctx, p)
}

// ---- 可选能力透传（守卫透明委托，业务层能力不降级）----

// WriteIfAbsent 委托 inner（meta 桶路径拒绝）。
func (g *MetaBucketGuard) WriteIfAbsent(ctx context.Context, p string, r io.Reader, size, mtime int64) (bool, error) {
	if err := g.guardPath(p); err != nil {
		return false, err
	}
	if pia, ok := g.inner.(syncpkg.WriteIfAbsent); ok {
		return pia.WriteIfAbsent(ctx, p, r, size, mtime)
	}
	return false, fmt.Errorf("trusted: 底层未实现 WriteIfAbsent: %w", syncpkg.ErrUnsupported)
}

// ReserveSpace 委托 inner。
func (g *MetaBucketGuard) ReserveSpace(ctx context.Context, p string, size int64) error {
	if err := g.guardPath(p); err != nil {
		return err
	}
	if rs, ok := g.inner.(syncpkg.ReserveSpace); ok {
		return rs.ReserveSpace(ctx, p, size)
	}
	return fmt.Errorf("trusted: 底层未实现 ReserveSpace: %w", syncpkg.ErrUnsupported)
}

// IsLocalVolume 委托 inner（本地性判定不涉及路径，直接透传）。
func (g *MetaBucketGuard) IsLocalVolume() bool {
	if lv, ok := g.inner.(syncpkg.LocalVolume); ok {
		return lv.IsLocalVolume()
	}
	return false
}

// Move 委托 inner（源/目标触达 meta 桶拒绝）。
func (g *MetaBucketGuard) Move(ctx context.Context, from, to string) error {
	if err := g.guardPath(from); err != nil {
		return err
	}
	if err := g.guardPath(to); err != nil {
		return err
	}
	if mv, ok := g.inner.(syncpkg.Mover); ok {
		return mv.Move(ctx, from, to)
	}
	return fmt.Errorf("trusted: 底层未实现 Move: %w", syncpkg.ErrUnsupported)
}

// Copy 委托 inner（源/目标触达 meta 桶拒绝）。
func (g *MetaBucketGuard) Copy(ctx context.Context, from, to string) error {
	if err := g.guardPath(from); err != nil {
		return err
	}
	if err := g.guardPath(to); err != nil {
		return err
	}
	if cp, ok := g.inner.(syncpkg.Copier); ok {
		return cp.Copy(ctx, from, to)
	}
	return fmt.Errorf("trusted: 底层未实现 Copy: %w", syncpkg.ErrUnsupported)
}

// Link 委托 inner（源/目标触达 meta 桶拒绝）。
func (g *MetaBucketGuard) Link(ctx context.Context, from, to string) error {
	if err := g.guardPath(from); err != nil {
		return err
	}
	if err := g.guardPath(to); err != nil {
		return err
	}
	if lk, ok := g.inner.(syncpkg.Linker); ok {
		return lk.Link(ctx, from, to)
	}
	return fmt.Errorf("trusted: 底层未实现 Link: %w", syncpkg.ErrUnsupported)
}

// OpenRangeRead 透传 RangeReader（服务端随机访问读回——secretdata 视频关键帧
// 定点读；meta 桶路径拒绝）。
func (g *MetaBucketGuard) OpenRangeRead(ctx context.Context, p string, offset, size int64) (io.ReadCloser, error) {
	if err := g.guardPath(p); err != nil {
		return nil, err
	}
	if rr, ok := g.inner.(syncpkg.RangeReader); ok {
		return rr.OpenRangeRead(ctx, p, offset, size)
	}
	return nil, fmt.Errorf("trusted: 底层未实现 RangeReader: %w", syncpkg.ErrUnsupported)
}

// DirectURL 透传 DirectURLProvider（集群出口 302 直链；meta 桶路径拒绝）。
func (g *MetaBucketGuard) DirectURL(ctx context.Context, relPath string) (string, bool, error) {
	if err := g.guardPath(relPath); err != nil {
		return "", false, err
	}
	if d, ok := g.inner.(syncpkg.DirectURLProvider); ok {
		return d.DirectURL(ctx, relPath)
	}
	return "", false, fmt.Errorf("trusted: 底层未实现 DirectURL: %w", syncpkg.ErrUnsupported)
}

// ---- P0-1 修复：能力透传补齐（业务门面能力不降级）----
// Guard(Wrap(fs)) 生产链此前遮蔽内层 Wrap 的 meta.Provider / staging 配额能力——
// `fs.(meta.Provider)` 断言落在 Guard 上恒 false，转存分块校验/下载校验/staging
// 豁免/自管全链路静默失效。以下逐一透明委托 inner（meta 桶路径仍 fail-closed 拒绝）。

// FileMeta 委托 inner（meta.Provider：转存读端分块校验 / 外部卷下载校验消费）。
func (g *MetaBucketGuard) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	if err := g.guardPath(rel); err != nil {
		return nil, err
	}
	if pv, ok := g.inner.(meta.Provider); ok {
		return pv.FileMeta(ctx, rel)
	}
	return nil, fmt.Errorf("trusted: 底层未实现 FileMeta: %w", syncpkg.ErrUnsupported)
}

// SourceStat 转发「非合成 Stat」（R21/R24）：先过保留桶防护，再委托内层（不改写值）。

// ChecksumAndSize 转发可选能力（R21）；同样先过保留桶防护。
func (g *MetaBucketGuard) SourceStat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	if err := g.guardPath(p); err != nil {
		return nil, err
	}
	if ss, ok := g.inner.(syncpkg.SourceStatter); ok {
		return ss.SourceStat(ctx, p)
	}
	return g.inner.Stat(ctx, p)
}

// ChecksumAndSize 转发可选能力（R21）；同样先过保留桶防护。
func (g *MetaBucketGuard) ChecksumAndSize(ctx context.Context, rel string) (string, int64, error) {
	if err := g.guardPath(rel); err != nil {
		return "", 0, err
	}
	if cp, ok := g.inner.(meta.ChecksumProvider); ok {
		return cp.ChecksumAndSize(ctx, rel)
	}
	return "", 0, fmt.Errorf("trusted: 底层未实现 ChecksumAndSize: %w", syncpkg.ErrUnsupported)
}

// RegisterMeta 委托 inner（presign 直传 meta 登记）。
func (g *MetaBucketGuard) RegisterMeta(ctx context.Context, rel string, size int64, sha256 string, mtime int64, extra map[string]any) error {
	if r, ok := g.inner.(syncpkg.MetaRegistrar); ok {
		return r.RegisterMeta(ctx, rel, size, sha256, mtime, extra)
	}
	return fmt.Errorf("trusted: 底层未实现 RegisterMeta: %w", syncpkg.ErrUnsupported)
}

// UpdateMetaExtra 委托 inner（damaged 源完整性标记写入 meta.Extra）。
func (g *MetaBucketGuard) UpdateMetaExtra(ctx context.Context, rel string, extra map[string]any) error {
	if err := g.guardPath(rel); err != nil {
		return err
	}
	if ue, ok := g.inner.(MetaExtraUpdater); ok {
		return ue.UpdateMetaExtra(ctx, rel, extra)
	}
	return fmt.Errorf("trusted: 底层未实现 UpdateMetaExtra: %w", syncpkg.ErrUnsupported)
}

// WithStagingQuota 委托 inner（StagingQuotaCapable 自管：baidupcs 获取配额句柄内部接管）。
func (g *MetaBucketGuard) WithStagingQuota(q syncpkg.StagingQuotaTracker) {
	if qc, ok := g.inner.(syncpkg.StagingQuotaCapable); ok {
		qc.WithStagingQuota(q)
	}
}

// ExemptStagingQuota 委托 inner（StagingQuotaExempt 显式豁免：s3 流式直传不落本地盘）。
func (g *MetaBucketGuard) ExemptStagingQuota() bool {
	if ex, ok := g.inner.(syncpkg.StagingQuotaExempt); ok {
		return ex.ExemptStagingQuota()
	}
	return false
}

// 编译期断言：Guard 实现全部能力接口（能力透传契约，防未来新增能力接口后遗漏）。
var (
	_ syncpkg.FS              = (*MetaBucketGuard)(nil)
	_ syncpkg.StagedPathReuse = (*MetaBucketGuard)(nil)
	_ meta.Provider           = (*MetaBucketGuard)(nil)
	_ MetaExtraUpdater        = (*MetaBucketGuard)(nil)
	// 同一能力的规范化声明（pkg/sync 为能力枚举单一事实源，R21 门禁据此检查）。
	_ syncpkg.MetaExtraUpdater    = (*TrustedVolumeFS)(nil)
	_ syncpkg.MetaRegistrar       = (*TrustedVolumeFS)(nil)
	_ syncpkg.MetaRegistrar       = (*MetaBucketGuard)(nil)
	_ syncpkg.StagingQuotaCapable = (*MetaBucketGuard)(nil)
	_ syncpkg.StagingQuotaExempt  = (*MetaBucketGuard)(nil)
	_ syncpkg.WriteIfAbsent       = (*MetaBucketGuard)(nil)
	_ syncpkg.ReserveSpace        = (*MetaBucketGuard)(nil)
	_ syncpkg.Mover               = (*MetaBucketGuard)(nil)
	_ syncpkg.Copier              = (*MetaBucketGuard)(nil)
	_ syncpkg.Linker              = (*MetaBucketGuard)(nil)
	_ syncpkg.RangeReader         = (*MetaBucketGuard)(nil)
	_ syncpkg.DirectURLProvider   = (*MetaBucketGuard)(nil)
	_ syncpkg.LocalVolume         = (*MetaBucketGuard)(nil)
)

// ListDirNames 转发轻量列举（未实现时回落 ListDir）。
func (g *MetaBucketGuard) ListDirNames(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	if nl, ok := syncpkg.AssertNameLister(g.inner); ok {
		return nl.ListDirNames(ctx, p)
	}
	return g.inner.ListDir(ctx, p)
}

// ListDirWithMD5 转发带摘要列举（未实现时回落 ListDir）：与 ListDirNames 同理，
// 装饰器漏转发 ⇒ 消费方退回昂贵路径（baidupcs 逐文件 meta，实测 41.8s vs 0.44s）。
func (g *MetaBucketGuard) ListDirWithMD5(ctx context.Context, path string) ([]syncpkg.Entry, error) {
	if ml, ok := syncpkg.AssertMD5Lister(g.inner); ok {
		return ml.ListDirWithMD5(ctx, path)
	}
	return g.ListDir(ctx, path)
}

// _ 能力断言：漏转发会让上层静默降级。
var (
	_ syncpkg.NameLister = (*MetaBucketGuard)(nil)

	_ syncpkg.MD5Lister = (*MetaBucketGuard)(nil)
)

// 编译期能力断言（门禁 R21）：透明装饰器必须声明全部 `pkg/sync` 可选能力，否则上层
// `fs.(能力)` 断言恒 false ⇒ **静默降级**（批量校验 / 秒传刷新被悄悄跳过）。
var (
	_ syncpkg.BatchVerifier  = (*MetaBucketGuard)(nil)
	_ syncpkg.RapidRefresher = (*MetaBucketGuard)(nil)
)

// VerifyMany 转发批量校验（透明装饰器必须转发，否则上层 `AssertBatchVerifier` 恒 false）。
//
// 底层未实现该能力 ⇒ 返回 **nil**：调用方（secretdata.verifyBatchAndRepair）已有「结果长度
// 与请求不符 ⇒ 无法判定 ⇒ 跳过批量校验」的防御分支，且 Put 内部本就逐块即时复核 ⇒ 零回归。
// **不得**返回「全部 mismatch」——那会被读成需要重传而触发无谓重传。
func (g *MetaBucketGuard) VerifyMany(ctx context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	bv, ok := g.inner.(syncpkg.BatchVerifier)
	if !ok {
		return nil
	}
	return bv.VerifyMany(ctx, items)
}

// RapidRefresh 转发秒传刷新（零传输刷新远端 meta）；底层未实现 ⇒ ErrUnsupported（调用方回落重传）。
func (g *MetaBucketGuard) RapidRefresh(ctx context.Context, item syncpkg.VerifyItem) (bool, error) {
	rr, ok := g.inner.(syncpkg.RapidRefresher)
	if !ok {
		return false, fmt.Errorf("MetaBucketGuard: 底层未实现 RapidRefresh: %w", syncpkg.ErrUnsupported)
	}
	return rr.RapidRefresh(ctx, item)
}

// ---- 存储审查能力转发（2026-11-11 能力下沉 pkg/sync 后必须转发）----
//
// 为什么必须转发：装饰器不实现这两个接口时，上层 `fs.(StorageInspector)` 断言恒 false ⇒
// **静默降级**（把"底层支持审查"误判为"不支持"）。底层未实现 ⇒ 返回 ErrUnsupported，
// 由调用方按"未实现"处置，而**不是**让断言失败。
func (g *MetaBucketGuard) Trace(ctx context.Context, rel string, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	if f, ok := any(g.inner).(syncpkg.StorageInspector); ok {
		return f.Trace(ctx, rel, mode)
	}
	return nil, syncpkg.ErrUnsupported
}

func (g *MetaBucketGuard) Explain(ctx context.Context, realRel string, mode syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	if f, ok := any(g.inner).(syncpkg.StorageInspector); ok {
		return f.Explain(ctx, realRel, mode)
	}
	return nil, syncpkg.ErrUnsupported
}

func (g *MetaBucketGuard) TraceTree(ctx context.Context, rel string, depth int, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	if f, ok := any(g.inner).(syncpkg.TreeInspector); ok {
		return f.TraceTree(ctx, rel, depth, mode)
	}
	return nil, syncpkg.ErrUnsupported
}

// CleanupStaleDirMeta 转发目录 meta 残留清理（2026-11-12 能力下沉 pkg/sync 后必须转发）。
//
// 与审查能力同口径：不转发 ⇒ 上层 `fs.(syncpkg.DirMetaCleaner)` 断言恒 false ⇒ 静默降级。
func (g *MetaBucketGuard) CleanupStaleDirMeta(ctx context.Context, container string) (int, error) {
	if c, ok := any(g.inner).(syncpkg.DirMetaCleaner); ok {
		return c.CleanupStaleDirMeta(ctx, container)
	}
	return 0, syncpkg.ErrUnsupported
}

// InvalidateCachedObject 转发缓存失效（R21 透明装饰器契约）：卷层在检测到解密/校验失败时
// 调用它让缓存失效并回源重取；本层不判定内容（只看密文窗口，不知道边界）。
func (g *MetaBucketGuard) InvalidateCachedObject(ctx context.Context, rel string) error {
	ci, ok := any(g.inner).(syncpkg.CacheInvalidator)
	if !ok {
		return nil // 底层无缓存能力 ⇒ no-op（无缓存时无需失效）
	}
	return ci.InvalidateCachedObject(ctx, rel)
}

var (
	_ syncpkg.StorageInspector = (*MetaBucketGuard)(nil)
	_ syncpkg.TreeInspector    = (*MetaBucketGuard)(nil)
	_ syncpkg.DirMetaCleaner   = (*MetaBucketGuard)(nil)
)

// 编译期契约：本装饰器必须支持 `DecoratorCapabilities` 的**全部**共同可选能力
// ⇒ 新增可选能力（加入该聚合接口）会**在此处编译失败**，强制补齐转发。
var (
	_ syncpkg.DecoratorCapabilities = (*MetaBucketGuard)(nil)
	_ syncpkg.SourceStatter         = (*MetaBucketGuard)(nil)
)

// LookupByChecksum 转发「按内容反查」可选能力（R21/R24：透明装饰器必须转发，否则装配链上
// 断言恒失败 ⇒ 功能静默不可用 ✗）。只是键空间守卫，不改内容身份语义 ⇒ 直接委托 inner。
func (m *MetaBucketGuard) LookupByChecksum(checksum string) []string {
	if cl, ok := m.inner.(syncpkg.ContentLocator); ok {
		return cl.LookupByChecksum(checksum)
	}
	return nil
}

// 编译期断言：MetaBucketGuard 必须转发「按内容反查」（R21/R24，漏转发会静默降级）。
var (
	_ syncpkg.ContentLocator = (*MetaBucketGuard)(nil)
)

// OrphanChunks 转发「孤儿审计」可选能力（R21/R24：聚合接口强制，漏转发编译期失败）。
// 只读、无副作用 ⇒ 直接委托；底层未实现 ⇒ ErrUnsupported（调用方按"不支持"处理）。
func (m *MetaBucketGuard) OrphanChunks(ctx context.Context) (syncpkg.OrphanReport, error) {
	if a, ok := m.inner.(syncpkg.OrphanAuditor); ok {
		return a.OrphanChunks(ctx)
	}
	return syncpkg.OrphanReport{}, fmt.Errorf("MetaBucketGuard: 底层未实现孤儿审计: %w", syncpkg.ErrUnsupported)
}

// 编译期断言：必须转发「孤儿审计」能力（R21/R24）。
var (
	_ syncpkg.OrphanAuditor = (*MetaBucketGuard)(nil)
)

// AuditMeta 转发「元数据审计」可选能力（R21/R24：聚合接口强制）。
func (m *MetaBucketGuard) AuditMeta(ctx context.Context) (syncpkg.MetaAuditReport, error) {
	if a, ok := m.inner.(syncpkg.MetaAuditor); ok {
		return a.AuditMeta(ctx)
	}
	return syncpkg.MetaAuditReport{}, fmt.Errorf("MetaBucketGuard: 底层未实现元数据审计: %w", syncpkg.ErrUnsupported)
}

// 编译期断言：必须转发「元数据审计」能力（R21/R24）。
var (
	_ syncpkg.MetaAuditor = (*MetaBucketGuard)(nil)
)

// 编译期断言：本装饰器必须转发「缓存条目失效」（R21/R24：聚合接口强制，漏转发编译期失败）。
var (
	_ syncpkg.CacheInvalidator = (*MetaBucketGuard)(nil)
)
