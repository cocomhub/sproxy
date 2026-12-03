// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncexec

import (
	"context"
	"fmt"
	"io"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// capabilities.go 为 quotaLocalFS 补齐**可选能力透明转发**（评审 P2：此前它只实现基础 7 方法，
// 把内层刚补好的能力又全剥掉 ⇒ sync pull 本地目标上 `meta.Provider`/`WriteIfAbsent`/`Mover`/
// `Copier`/`RangeReader`/`StagedPathReuse`/`MetaExtraUpdater` 等断言恒 false，静默降级）。
//
// 契约与 pkg/sync.PrefixFS 同口径：无条件转发；底层未实现 → ErrUnsupported（能力探测语义：
// 「未实现」必须与「空操作成功」可区分）。BlockAccessor 与其余装饰器一致豁免（引擎回退语义
// 需 Capability 探测）。
func (q *quotaLocalFS) Inner() syncpkg.FS { return q.inner }

// ListDirWithMD5 转发带摘要列举（未实现时回落 ListDir）：与其它装饰器同理，
// 漏转发 ⇒ 消费方退回昂贵路径（baidupcs 逐文件 meta，实测 41.8s vs 0.44s）。
func (q *quotaLocalFS) ListDirWithMD5(ctx context.Context, path string) ([]syncpkg.Entry, error) {
	if ml, ok := syncpkg.AssertMD5Lister(q.inner); ok {
		return ml.ListDirWithMD5(ctx, path)
	}
	return q.ListDir(ctx, path)
}

// SourceStat 转发「非合成 Stat」（R21/R24）：本层不改写 Stat，等价转发。
func (q *quotaLocalFS) SourceStat(ctx context.Context, path string) (*syncpkg.Entry, error) {
	if ss, ok := q.inner.(syncpkg.SourceStatter); ok {
		return ss.SourceStat(ctx, path)
	}
	return q.inner.Stat(ctx, path)
}

// WriteIfAbsent 转发（配额预留仅在真实写入分支上做，见 WriteFile）。
func (q *quotaLocalFS) WriteIfAbsent(ctx context.Context, path string, r io.Reader, size, mtime int64) (bool, error) {
	wa, ok := q.inner.(syncpkg.WriteIfAbsent)
	if !ok {
		return false, fmt.Errorf("syncexec: 底层未实现 WriteIfAbsent: %w", syncpkg.ErrUnsupported)
	}
	return wa.WriteIfAbsent(ctx, path, r, size, mtime)
}

func (q *quotaLocalFS) WriteFromStagedPath(ctx context.Context, relPath, stagedPath string, size, mtime int64) error {
	sp, ok := q.inner.(syncpkg.StagedPathReuse)
	if !ok {
		return fmt.Errorf("syncexec: 底层未实现 WriteFromStagedPath: %w", syncpkg.ErrUnsupported)
	}
	return sp.WriteFromStagedPath(ctx, relPath, stagedPath, size, mtime)
}

func (q *quotaLocalFS) Move(ctx context.Context, from, to string) error {
	m, ok := q.inner.(syncpkg.Mover)
	if !ok {
		return fmt.Errorf("syncexec: 底层未实现 Move: %w", syncpkg.ErrUnsupported)
	}
	return m.Move(ctx, from, to)
}

func (q *quotaLocalFS) Copy(ctx context.Context, from, to string) error {
	c, ok := q.inner.(syncpkg.Copier)
	if !ok {
		return fmt.Errorf("syncexec: 底层未实现 Copy: %w", syncpkg.ErrUnsupported)
	}
	return c.Copy(ctx, from, to)
}

func (q *quotaLocalFS) Link(ctx context.Context, from, to string) error {
	l, ok := q.inner.(syncpkg.Linker)
	if !ok {
		return fmt.Errorf("syncexec: 底层未实现 Link: %w", syncpkg.ErrUnsupported)
	}
	return l.Link(ctx, from, to)
}

func (q *quotaLocalFS) ReserveSpace(ctx context.Context, relPath string, size int64) error {
	rs, ok := q.inner.(syncpkg.ReserveSpace)
	if !ok {
		return fmt.Errorf("syncexec: 底层未实现 ReserveSpace: %w", syncpkg.ErrUnsupported)
	}
	return rs.ReserveSpace(ctx, relPath, size)
}

func (q *quotaLocalFS) OpenRangeRead(ctx context.Context, path string, offset, size int64) (io.ReadCloser, error) {
	rr, ok := q.inner.(syncpkg.RangeReader)
	if !ok {
		return nil, fmt.Errorf("syncexec: 底层未实现 OpenRangeRead: %w", syncpkg.ErrUnsupported)
	}
	return rr.OpenRangeRead(ctx, path, offset, size)
}

func (q *quotaLocalFS) DirectURL(ctx context.Context, relPath string) (string, bool, error) {
	dp, ok := q.inner.(syncpkg.DirectURLProvider)
	if !ok {
		return "", false, fmt.Errorf("syncexec: 底层未实现 DirectURL: %w", syncpkg.ErrUnsupported)
	}
	return dp.DirectURL(ctx, relPath)
}

func (q *quotaLocalFS) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	pv, ok := q.inner.(meta.Provider)
	if !ok {
		return nil, fmt.Errorf("syncexec: 底层未实现 FileMeta: %w", syncpkg.ErrUnsupported)
	}
	return pv.FileMeta(ctx, rel)
}

// ChecksumAndSize 转发可选能力（R21）。
func (q *quotaLocalFS) ChecksumAndSize(ctx context.Context, rel string) (string, int64, error) {
	cp, ok := q.inner.(meta.ChecksumProvider)
	if !ok {
		return "", 0, fmt.Errorf("syncexec: 底层未实现 ChecksumAndSize: %w", syncpkg.ErrUnsupported)
	}
	return cp.ChecksumAndSize(ctx, rel)
}

func (q *quotaLocalFS) RegisterMeta(ctx context.Context, rel string, size int64, sha256 string, mtime int64, extra map[string]any) error {
	r, ok := q.inner.(syncpkg.MetaRegistrar)
	if !ok {
		return fmt.Errorf("syncexec: 底层未实现 RegisterMeta: %w", syncpkg.ErrUnsupported)
	}
	return r.RegisterMeta(ctx, rel, size, sha256, mtime, extra)
}

func (q *quotaLocalFS) UpdateMetaExtra(ctx context.Context, rel string, extra map[string]any) error {
	ue, ok := q.inner.(syncpkg.MetaExtraUpdater)
	if !ok {
		return fmt.Errorf("syncexec: 底层未实现 UpdateMetaExtra: %w", syncpkg.ErrUnsupported)
	}
	return ue.UpdateMetaExtra(ctx, rel, extra)
}

func (q *quotaLocalFS) IsLocalVolume() bool {
	lv, ok := q.inner.(syncpkg.LocalVolume)
	return ok && lv.IsLocalVolume()
}

func (q *quotaLocalFS) ExemptStagingQuota() bool {
	ex, ok := q.inner.(syncpkg.StagingQuotaExempt)
	return ok && ex.ExemptStagingQuota()
}

func (q *quotaLocalFS) WithStagingQuota(t syncpkg.StagingQuotaTracker) {
	if sc, ok := q.inner.(syncpkg.StagingQuotaCapable); ok {
		sc.WithStagingQuota(t)
	}
}

// 编译期能力断言（R21：登记为透明装饰器后必须声明或显式豁免；BlockAccessor 同口径豁免）。
var (
	_ syncpkg.FS                  = (*quotaLocalFS)(nil)
	_ syncpkg.WriteIfAbsent       = (*quotaLocalFS)(nil)
	_ syncpkg.StagedPathReuse     = (*quotaLocalFS)(nil)
	_ syncpkg.MD5Lister           = (*quotaLocalFS)(nil)
	_ syncpkg.Mover               = (*quotaLocalFS)(nil)
	_ syncpkg.Copier              = (*quotaLocalFS)(nil)
	_ syncpkg.Linker              = (*quotaLocalFS)(nil)
	_ syncpkg.ReserveSpace        = (*quotaLocalFS)(nil)
	_ syncpkg.RangeReader         = (*quotaLocalFS)(nil)
	_ syncpkg.DirectURLProvider   = (*quotaLocalFS)(nil)
	_ meta.Provider               = (*quotaLocalFS)(nil)
	_ syncpkg.MetaExtraUpdater    = (*quotaLocalFS)(nil)
	_ syncpkg.LocalVolume         = (*quotaLocalFS)(nil)
	_ syncpkg.StagingQuotaExempt  = (*quotaLocalFS)(nil)
	_ syncpkg.StagingQuotaCapable = (*quotaLocalFS)(nil)
)

// ---- 存储审查能力转发（2026-11-11 能力下沉 pkg/sync 后必须转发）----
//
// 为什么必须转发：装饰器不实现这两个接口时，上层 `fs.(StorageInspector)` 断言恒 false ⇒
// **静默降级**（把"底层支持审查"误判为"不支持"）。底层未实现 ⇒ 返回 ErrUnsupported，
// 由调用方按"未实现"处置，而**不是**让断言失败。
func (q *quotaLocalFS) Trace(ctx context.Context, rel string, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	if f, ok := any(q.inner).(syncpkg.StorageInspector); ok {
		return f.Trace(ctx, rel, mode)
	}
	return nil, syncpkg.ErrUnsupported
}

func (q *quotaLocalFS) Explain(ctx context.Context, realRel string, mode syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	if f, ok := any(q.inner).(syncpkg.StorageInspector); ok {
		return f.Explain(ctx, realRel, mode)
	}
	return nil, syncpkg.ErrUnsupported
}

func (q *quotaLocalFS) TraceTree(ctx context.Context, rel string, depth int, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	if f, ok := any(q.inner).(syncpkg.TreeInspector); ok {
		return f.TraceTree(ctx, rel, depth, mode)
	}
	return nil, syncpkg.ErrUnsupported
}

// CleanupStaleDirMeta 转发目录 meta 残留清理（2026-11-12 能力下沉 pkg/sync 后必须转发）。
//
// 与审查能力同口径：不转发 ⇒ 上层 `fs.(syncpkg.DirMetaCleaner)` 断言恒 false ⇒ 静默降级。
func (q *quotaLocalFS) CleanupStaleDirMeta(ctx context.Context, container string) (int, error) {
	if c, ok := any(q.inner).(syncpkg.DirMetaCleaner); ok {
		return c.CleanupStaleDirMeta(ctx, container)
	}
	return 0, syncpkg.ErrUnsupported
}

// InvalidateCachedObject 转发缓存失效（R21 透明装饰器契约）：卷层在检测到解密/校验失败时
// 调用它让缓存失效并回源重取；本层不判定内容（只看密文窗口，不知道边界）。
func (q *quotaLocalFS) InvalidateCachedObject(ctx context.Context, rel string) error {
	ci, ok := any(q.inner).(syncpkg.CacheInvalidator)
	if !ok {
		return nil // 底层无缓存能力 ⇒ no-op（无缓存时无需失效）
	}
	return ci.InvalidateCachedObject(ctx, rel)
}

var (
	_ syncpkg.StorageInspector = (*quotaLocalFS)(nil)
	_ syncpkg.TreeInspector    = (*quotaLocalFS)(nil)
	_ syncpkg.DirMetaCleaner   = (*quotaLocalFS)(nil)
	_ syncpkg.MetaRegistrar    = (*quotaLocalFS)(nil)
)

// 编译期契约：本装饰器必须支持 `DecoratorCapabilities` 的**全部**共同可选能力
// ⇒ 新增可选能力（加入该聚合接口）会**在此处编译失败**，强制补齐转发。
var (
	_ syncpkg.DecoratorCapabilities = (*quotaLocalFS)(nil)
	_ syncpkg.SourceStatter         = (*quotaLocalFS)(nil)
)

// 编译期断言：本装饰器必须转发「缓存条目失效」（R21/R24：聚合接口强制，漏转发编译期失败）。
var (
	_ syncpkg.CacheInvalidator = (*quotaLocalFS)(nil)
)
