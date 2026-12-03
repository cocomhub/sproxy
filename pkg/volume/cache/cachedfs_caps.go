// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 可选能力转发（ReserveSpace/Move/Copy/Link/DirectURL/VerifyMany/…）（cachedfs.go 拆分，2026-12，纯搬移）。
package cache

import (
	"context"
	"fmt"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// WriteIfAbsent 与 WriteFromStagedPath 是**写穿**实现（非纯转发），见 cachedfs_write.go。
//
// ReserveSpace 转发卷容量预检；底层未实现 ⇒ ErrUnsupported（调用方跳过卷配额检查）。
func (c *CachedFS) ReserveSpace(ctx context.Context, relPath string, size int64) error {
	rs, ok := c.inner.(syncpkg.ReserveSpace)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 ReserveSpace: %w", syncpkg.ErrUnsupported)
	}
	return rs.ReserveSpace(ctx, relPath, size)
}

// IsLocalVolume 转发本地性自述（未实现 = 外部卷，全仓「未实现默认外部」）。
func (c *CachedFS) IsLocalVolume() bool {
	lv, ok := c.inner.(syncpkg.LocalVolume)
	return ok && lv.IsLocalVolume()
}

// Move 转发同卷移动；目标前缀前置 + 后置双失效（TOCTOU 与 Rename 同因），成功后再做一次
// **对象精确**失效清掉被替换的旧 awaiting_upload，源前缀成功后只清 clean（保留待补传副本）；
// 底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) Move(ctx context.Context, from, to string) error {
	m, ok := c.inner.(syncpkg.Mover)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 Move: %w", syncpkg.ErrUnsupported)
	}
	c.invalidateClean(to)
	if err := m.Move(ctx, from, to); err != nil {
		return err
	}
	c.invalidateClean(to)   // 后置：清掉移动完成前被并发回填的 to 缓存
	c.invalidateObject(to)  // 对象精确：旧 awaiting_upload 描述的是被替换掉的远端内容
	c.invalidateClean(from) // 保留源路径的 awaiting_upload
	return nil
}

// Copy 转发同卷复制；目标前缀为写入目标，故与 Rename/Move 同口径做**前置 + 后置双失效**
// （成功路径不再残留「复制完成前被并发回填的 to 旧内容」），成功后追加对象精确失效清掉
// 被替换的旧 awaiting_upload；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) Copy(ctx context.Context, from, to string) error {
	cp, ok := c.inner.(syncpkg.Copier)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 Copy: %w", syncpkg.ErrUnsupported)
	}
	c.invalidateClean(to)
	if err := cp.Copy(ctx, from, to); err != nil {
		return err
	}
	c.invalidateClean(to)
	c.invalidateObject(to)
	return nil
}

// Link 转发硬链接；目标前缀同 Copy 做**前置 + 后置双失效**，成功后追加对象精确失效；
// 底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) Link(ctx context.Context, from, to string) error {
	l, ok := c.inner.(syncpkg.Linker)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 Link: %w", syncpkg.ErrUnsupported)
	}
	c.invalidateClean(to)
	if err := l.Link(ctx, from, to); err != nil {
		return err
	}
	c.invalidateClean(to)
	c.invalidateObject(to)
	return nil
}

// WriteFromStagedPath 是 staging 路径复用的**写穿**实现（复制进缓存 + inner），见 cachedfs_write.go。

// ListDirNames 转发轻量列举（底层未实现时回落 ListDir）。
func (c *CachedFS) ListDirNames(ctx context.Context, relPath string) ([]syncpkg.Entry, error) {
	if nl, ok := syncpkg.AssertNameLister(c.inner); ok {
		return nl.ListDirNames(ctx, relPath)
	}
	return c.inner.ListDir(ctx, relPath)
}

// ListDirWithMD5 转发带摘要列举（未实现时回落 ListDir）：与 ListDirNames 同理，
// 装饰器漏转发 ⇒ 消费方退回昂贵路径（baidupcs 逐文件 meta，实测 41.8s vs 0.44s）。
func (c *CachedFS) ListDirWithMD5(ctx context.Context, path string) ([]syncpkg.Entry, error) {
	if ml, ok := syncpkg.AssertMD5Lister(c.inner); ok {
		return ml.ListDirWithMD5(ctx, path)
	}
	return c.ListDir(ctx, path)
}

// DirectURL 转发直链；`awaiting_upload` 时拒绝直链（远端还没有该对象，签发的直链会 404）
// 并回落本地服务（ok=false）。
func (c *CachedFS) DirectURL(ctx context.Context, relPath string) (string, bool, error) {
	d, ok := c.inner.(syncpkg.DirectURLProvider)
	if !ok {
		return "", false, fmt.Errorf("CachedFS: 底层未实现 DirectURL: %w", syncpkg.ErrUnsupported)
	}
	if _, local := c.localOnlyEntry(relPath); local {
		return "", false, nil
	}
	return d.DirectURL(ctx, relPath)
}

// UpdateMetaExtra 转发 sidecar Extra 更新（不改变内容，无需失效缓存）。
func (c *CachedFS) UpdateMetaExtra(ctx context.Context, rel string, extra map[string]any) error {
	u, ok := c.inner.(syncpkg.MetaExtraUpdater)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 UpdateMetaExtra: %w", syncpkg.ErrUnsupported)
	}
	return u.UpdateMetaExtra(ctx, rel, extra)
}

// RegisterMeta 转发 presign 直传的 meta 登记；成功后失效该路径缓存（直传内容已替换
// 旧副本，缓存必须让位）。
//
// **awaiting_upload 语义（Critical-1）**：登记失败时不动任何条目；成功后先清该路径前缀的
// clean/unverified（前置失效不区分成败的旧行为已废弃），再用**对象精确**失效清掉旧
// awaiting_upload——直传已把远端该对象替换成新内容，旧 awaiting_upload 正是被替换掉的那份。
// 对象精确语义不会误伤 `a/b` 这类同前缀的其它对象。
func (c *CachedFS) RegisterMeta(ctx context.Context, rel string, size int64, sha256 string, mtime int64, extra map[string]any) error {
	r, ok := c.inner.(syncpkg.MetaRegistrar)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 RegisterMeta: %w", syncpkg.ErrUnsupported)
	}
	if err := r.RegisterMeta(ctx, rel, size, sha256, mtime, extra); err != nil {
		return err
	}
	c.invalidateClean(rel)
	c.invalidateObject(rel)
	return nil
}

// VerifyMany 转发批量校验；底层未实现 ⇒ nil（调用方按「无法判定」跳过，不得伪装成全 mismatch）。
func (c *CachedFS) VerifyMany(ctx context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	bv, ok := c.inner.(syncpkg.BatchVerifier)
	if !ok {
		return nil
	}
	return bv.VerifyMany(ctx, items)
}

// RapidRefresh 转发秒传刷新；底层未实现 ⇒ ErrUnsupported（调用方回落重传）。
func (c *CachedFS) RapidRefresh(ctx context.Context, item syncpkg.VerifyItem) (bool, error) {
	rr, ok := c.inner.(syncpkg.RapidRefresher)
	if !ok {
		return false, fmt.Errorf("CachedFS: 底层未实现 RapidRefresh: %w", syncpkg.ErrUnsupported)
	}
	return rr.RapidRefresh(ctx, item)
}

// FileMeta 转发 sidecar 读取；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	pv, ok := c.inner.(meta.Provider)
	if !ok {
		return nil, fmt.Errorf("CachedFS: 底层未实现 FileMeta: %w", syncpkg.ErrUnsupported)
	}
	return pv.FileMeta(ctx, rel)
}

// ChecksumAndSize 转发轻量校验路径；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) ChecksumAndSize(ctx context.Context, rel string) (string, int64, error) {
	cp, ok := c.inner.(meta.ChecksumProvider)
	if !ok {
		return "", 0, fmt.Errorf("CachedFS: 底层未实现 ChecksumAndSize: %w", syncpkg.ErrUnsupported)
	}
	return cp.ChecksumAndSize(ctx, rel)
}

// LookupByChecksum 转发「按内容反查」（只读）；底层未实现 ⇒ nil。
func (c *CachedFS) LookupByChecksum(checksum string) []string {
	cl, ok := c.inner.(syncpkg.ContentLocator)
	if !ok {
		return nil
	}
	return cl.LookupByChecksum(checksum)
}

// Trace 转发存储审查（只读）；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) Trace(ctx context.Context, rel string, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	if f, ok := any(c.inner).(syncpkg.StorageInspector); ok {
		return f.Trace(ctx, rel, mode)
	}
	return nil, fmt.Errorf("CachedFS: 底层未实现存储审查: %w", syncpkg.ErrUnsupported)
}

// Explain 转发真实路径解释（只读）；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) Explain(ctx context.Context, realRel string, mode syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	if f, ok := any(c.inner).(syncpkg.StorageInspector); ok {
		return f.Explain(ctx, realRel, mode)
	}
	return nil, fmt.Errorf("CachedFS: 底层未实现存储审查: %w", syncpkg.ErrUnsupported)
}

// TraceTree 转发递归树审查（只读）；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) TraceTree(ctx context.Context, rel string, depth int, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	if f, ok := any(c.inner).(syncpkg.TreeInspector); ok {
		return f.TraceTree(ctx, rel, depth, mode)
	}
	return nil, fmt.Errorf("CachedFS: 底层未实现树审查: %w", syncpkg.ErrUnsupported)
}

// CleanupStaleDirMeta 转发目录 meta 清理；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) CleanupStaleDirMeta(ctx context.Context, container string) (int, error) {
	if d, ok := any(c.inner).(syncpkg.DirMetaCleaner); ok {
		return d.CleanupStaleDirMeta(ctx, container)
	}
	return 0, fmt.Errorf("CachedFS: 底层未实现目录 meta 清理: %w", syncpkg.ErrUnsupported)
}

// OrphanChunks 转发孤儿审计（只读）；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) OrphanChunks(ctx context.Context) (syncpkg.OrphanReport, error) {
	if a, ok := c.inner.(syncpkg.OrphanAuditor); ok {
		return a.OrphanChunks(ctx)
	}
	return syncpkg.OrphanReport{}, fmt.Errorf("CachedFS: 底层未实现孤儿审计: %w", syncpkg.ErrUnsupported)
}

// AuditMeta 转发元数据审计（只读）；底层未实现 ⇒ ErrUnsupported。
func (c *CachedFS) AuditMeta(ctx context.Context) (syncpkg.MetaAuditReport, error) {
	if a, ok := c.inner.(syncpkg.MetaAuditor); ok {
		return a.AuditMeta(ctx)
	}
	return syncpkg.MetaAuditReport{}, fmt.Errorf("CachedFS: 底层未实现元数据审计: %w", syncpkg.ErrUnsupported)
}

// WithStagingQuota 转发 staging 配额句柄（最内层自管卷需要它）。
func (c *CachedFS) WithStagingQuota(q syncpkg.StagingQuotaTracker) {
	if sc, ok := c.inner.(syncpkg.StagingQuotaCapable); ok {
		sc.WithStagingQuota(q)
	}
}

// ExemptStagingQuota 转发 staging 豁免自述（未实现 = 不豁免，默认强制 gate）。
func (c *CachedFS) ExemptStagingQuota() bool {
	ex, ok := c.inner.(syncpkg.StagingQuotaExempt)
	return ok && ex.ExemptStagingQuota()
}

// ---- 编译期能力断言（R21/R24）----

var (
	_ syncpkg.FS                    = (*CachedFS)(nil)
	_ syncpkg.DecoratorCapabilities = (*CachedFS)(nil)
	_ syncpkg.WriteIfAbsent         = (*CachedFS)(nil)
	_ syncpkg.ReserveSpace          = (*CachedFS)(nil)
	_ syncpkg.LocalVolume           = (*CachedFS)(nil)
	_ syncpkg.RangeReader           = (*CachedFS)(nil)
	_ syncpkg.MetaExtraUpdater      = (*CachedFS)(nil)
	_ syncpkg.MetaRegistrar         = (*CachedFS)(nil)
	_ syncpkg.NameLister            = (*CachedFS)(nil)
	_ syncpkg.MD5Lister             = (*CachedFS)(nil)
	_ syncpkg.DirectURLProvider     = (*CachedFS)(nil)
	_ syncpkg.BatchVerifier         = (*CachedFS)(nil)
	_ syncpkg.RapidRefresher        = (*CachedFS)(nil)
	_ syncpkg.DirMetaCleaner        = (*CachedFS)(nil)
	_ syncpkg.StorageInspector      = (*CachedFS)(nil)
	_ syncpkg.TreeInspector         = (*CachedFS)(nil)
	_ syncpkg.StagedPathReuse       = (*CachedFS)(nil)
	_ syncpkg.Mover                 = (*CachedFS)(nil)
	_ syncpkg.Copier                = (*CachedFS)(nil)
	_ syncpkg.Linker                = (*CachedFS)(nil)
	_ syncpkg.StagingQuotaCapable   = (*CachedFS)(nil)
	_ syncpkg.StagingQuotaExempt    = (*CachedFS)(nil)
	_ syncpkg.ContentLocator        = (*CachedFS)(nil)
	_ syncpkg.OrphanAuditor         = (*CachedFS)(nil)
	_ syncpkg.MetaAuditor           = (*CachedFS)(nil)
	_ meta.Provider                 = (*CachedFS)(nil)
	_ syncpkg.SourceStatter         = (*CachedFS)(nil)
	_ meta.ChecksumProvider         = (*CachedFS)(nil)
)
