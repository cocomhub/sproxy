// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// decorator_forward.go 是**透明装饰器转发可选能力**的唯一实现集合。
//
// 为什么需要（2026-12-05 收敛）：R21/R24 要求每个透明装饰器都转发同一组可选能力，
// 于是 ~10 个装饰器各写了一份「断言 inner 实现某能力 → 委托 → 否则返回哨兵/零值」。
// 这些副本的共同风险是**漏转发即静默降级**（上层 `fs.(能力)` 断言恒 false，功能悄悄
// 不可用），而漏转发通常发生在「新增能力时只改了一部分装饰器」。
//
// 收敛后：每个装饰器的方法退化成一行委托，**不支持时的返回语义集中在这一个文件**——
// 新增能力只需在此加一个函数，所有装饰器同时获得正确行为（仍需各自声明方法以满足编译期
// 聚合断言，故不能用嵌入统一提供）。
//
// 键空间装饰器（`PrefixFS` / `ownerFS`）**例外**：它们必须先做 key 映射再委托
// （门禁 R66），故保留自己的实现，不使用这里的 helper。

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// ErrUnsupported 用于表达「底层未实现该可选能力」。

// VerifyManyVia 转发批量校验；底层未实现 ⇒ **nil**。
//
// 返回 nil（而非「全部 mismatch」）是硬约定：调用方会把 mismatch 读成「需要重传」，
// 而 nil 表示「无法判定 ⇒ 跳过批量校验」（见 BatchVerifier 的文档）。
func VerifyManyVia(ctx context.Context, inner FS, items []VerifyItem) []VerifyResult {
	if bv, ok := inner.(BatchVerifier); ok {
		return bv.VerifyMany(ctx, items)
	}
	return nil
}

// RapidRefreshVia 转发秒传刷新；底层未实现 ⇒ `false, ErrUnsupported`。
func RapidRefreshVia(ctx context.Context, inner FS, item VerifyItem) (bool, error) {
	if rr, ok := inner.(RapidRefresher); ok {
		return rr.RapidRefresh(ctx, item)
	}
	return false, fmt.Errorf("底层未实现 RapidRefresh: %w", ErrUnsupported)
}

// MoveVia 转发同卷移动；底层未实现 ⇒ `ErrUnsupported`（调用方回落「复制 + 删除」）。
func MoveVia(ctx context.Context, inner FS, from, to string) error {
	if m, ok := inner.(Mover); ok {
		return m.Move(ctx, from, to)
	}
	return fmt.Errorf("底层未实现 Move: %w", ErrUnsupported)
}

// CopyVia 转发同卷复制；底层未实现 ⇒ `ErrUnsupported`（调用方回落「读 + 写」）。
func CopyVia(ctx context.Context, inner FS, from, to string) error {
	if c, ok := inner.(Copier); ok {
		return c.Copy(ctx, from, to)
	}
	return fmt.Errorf("底层未实现 Copy: %w", ErrUnsupported)
}

// WriteIfAbsentVia 转发幂等写（目标已存在 ⇒ 不覆盖，`wrote=false`）；
// 底层未实现 ⇒ `(false, ErrUnsupported)`（调用方回落普通写入并自行判重）。
func WriteIfAbsentVia(ctx context.Context, inner FS, p string, r io.Reader, size, mtime int64) (bool, error) {
	if w, ok := inner.(WriteIfAbsent); ok {
		return w.WriteIfAbsent(ctx, p, r, size, mtime)
	}
	return false, fmt.Errorf("底层未实现 WriteIfAbsent: %w", ErrUnsupported)
}

// LinkVia 转发硬链接；底层未实现 ⇒ `ErrUnsupported`。
//
// 需要**成功后追加动作**的装饰器（dav 重建 meta、cache 失效、trusted 复制 meta、
// volumestate 失效）也应调它：helper 只在成功时返回 nil，post-action 写在 helper 之后
// 即天然「仅成功路径执行」，无需各自再写一遍断言。
func LinkVia(ctx context.Context, inner FS, from, to string) error {
	if l, ok := inner.(Linker); ok {
		return l.Link(ctx, from, to)
	}
	return fmt.Errorf("底层未实现 Link: %w", ErrUnsupported)
}

// WriteFromStagedPathVia 转发 staging 路径复用（写入方不再重读一遍源）；
// 底层未实现 ⇒ `ErrUnsupported`（调用方回落普通写入）。
func WriteFromStagedPathVia(ctx context.Context, inner FS, relPath, stagedPath string, size, mtime int64) error {
	if sp, ok := inner.(StagedPathReuse); ok {
		return sp.WriteFromStagedPath(ctx, relPath, stagedPath, size, mtime)
	}
	return fmt.Errorf("底层未实现 WriteFromStagedPath: %w", ErrUnsupported)
}

// ReserveSpaceVia 转发卷容量预检；底层未实现 ⇒ `ErrUnsupported`。
//
// 调用方语义（fail-closed）：拿不到预检能力 ⇒ **跳过**卷配额检查（放行），
// 但必须让调用方自己决定是否记录；**不得**把 unsupported 读成「空间充足」。
// 例外只有 `capacity.CapacityFS`：它自己就是配额执行者，会在 unsupported 时
// 回落到自己的账本，故不使用本 helper。
func ReserveSpaceVia(ctx context.Context, inner FS, relPath string, size int64) error {
	if rs, ok := inner.(ReserveSpace); ok {
		return rs.ReserveSpace(ctx, relPath, size)
	}
	return fmt.Errorf("底层未实现 ReserveSpace: %w", ErrUnsupported)
}

// TraceVia 转发存储审查（单路径）；底层未实现 ⇒ `nil, ErrUnsupported`。
func TraceVia(ctx context.Context, inner FS, rel string, mode InspectMode) (*PathTrace, error) {
	if in, ok := inner.(StorageInspector); ok {
		return in.Trace(ctx, rel, mode)
	}
	return nil, ErrUnsupported
}

// ExplainVia 转发存储审查（逻辑→物理解释）；底层未实现 ⇒ `nil, ErrUnsupported`。
func ExplainVia(ctx context.Context, inner FS, realRel string, mode InspectMode) (*RealExplanation, error) {
	if in, ok := inner.(StorageInspector); ok {
		return in.Explain(ctx, realRel, mode)
	}
	return nil, ErrUnsupported
}

// TraceTreeVia 转发存储审查（递归树）；底层未实现 ⇒ `nil, ErrUnsupported`。
func TraceTreeVia(ctx context.Context, inner FS, rel string, depth int, mode InspectMode) (*PathTrace, error) {
	if tr, ok := inner.(TreeInspector); ok {
		return tr.TraceTree(ctx, rel, depth, mode)
	}
	return nil, ErrUnsupported
}

// CleanupStaleDirMetaVia 转发目录 meta 陈旧清理；底层未实现 ⇒ `0, ErrUnsupported`。
func CleanupStaleDirMetaVia(ctx context.Context, inner FS, container string) (int, error) {
	if c, ok := inner.(DirMetaCleaner); ok {
		return c.CleanupStaleDirMeta(ctx, container)
	}
	return 0, ErrUnsupported
}

// InvalidateCachedObjectVia 转发缓存条目失效；底层未实现 ⇒ **nil（no-op）**。
//
// no-op 而非报错：没有缓存层就没有可失效的条目，卷层调用它属于「顺手通知」，
// 不该因此让读取路径失败。
func InvalidateCachedObjectVia(ctx context.Context, inner FS, rel string) error {
	if ci, ok := inner.(CacheInvalidator); ok {
		return ci.InvalidateCachedObject(ctx, rel)
	}
	return nil
}

// LookupByChecksumVia 转发「按内容反查路径」；底层未实现 ⇒ **nil**（= 不支持反查）。
func LookupByChecksumVia(inner FS, checksum string) []string {
	if cl, ok := inner.(ContentLocator); ok {
		return cl.LookupByChecksum(checksum)
	}
	return nil
}

// OrphanChunksVia 转发孤儿块审计；底层未实现 ⇒ `零报告, ErrUnsupported`。
func OrphanChunksVia(ctx context.Context, inner FS) (OrphanReport, error) {
	if a, ok := inner.(OrphanAuditor); ok {
		return a.OrphanChunks(ctx)
	}
	return OrphanReport{}, fmt.Errorf("底层未实现孤儿审计: %w", ErrUnsupported)
}

// AuditMetaVia 转发元数据只读审计；底层未实现 ⇒ `零报告, ErrUnsupported`。
func AuditMetaVia(ctx context.Context, inner FS) (MetaAuditReport, error) {
	if a, ok := inner.(MetaAuditor); ok {
		return a.AuditMeta(ctx)
	}
	return MetaAuditReport{}, fmt.Errorf("底层未实现元数据审计: %w", ErrUnsupported)
}

// IsLocalVolumeVia 转发「是否本地卷」；底层未实现 ⇒ **false**（按外部卷对待，fail-safe）。
func IsLocalVolumeVia(inner FS) bool {
	if lv, ok := inner.(LocalVolume); ok {
		return lv.IsLocalVolume()
	}
	return false
}

// OpenRangeReadVia 转发区间随机读；底层未实现 ⇒ `nil, ErrUnsupported`
// （**不得**静默整文件下载——那是数量级错误的退化）。
func OpenRangeReadVia(ctx context.Context, inner FS, p string, offset, size int64) (io.ReadCloser, error) {
	if rr, ok := inner.(RangeReader); ok {
		return rr.OpenRangeRead(ctx, p, offset, size)
	}
	return nil, fmt.Errorf("底层未实现 OpenRangeRead: %w", ErrUnsupported)
}

// DirectURLVia 转发直传 URL；底层未实现 ⇒ `"", false, ErrUnsupported`。
func DirectURLVia(ctx context.Context, inner FS, relPath string) (string, bool, error) {
	if d, ok := inner.(DirectURLProvider); ok {
		return d.DirectURL(ctx, relPath)
	}
	return "", false, fmt.Errorf("底层未实现 DirectURL: %w", ErrUnsupported)
}

// ListDirNamesVia 转发轻量列举（只取名字）；底层未实现 ⇒ **回落 `inner.ListDir`**
// （调用方拿到完整条目，只是更贵——绝不能返回「空目录」）。
//
// fallback 为 nil 时回落 `inner.ListDir`；**有过滤/合成语义的装饰器必须传入自己的
// ListDir**（如 trusted 会隐藏 meta 桶条目 —— 用 inner.ListDir 会把 sidecar 暴露给
// 只想要名字的调用方）。
func ListDirNamesVia(ctx context.Context, inner FS, p string,
	fallback func(context.Context, string) ([]Entry, error)) ([]Entry, error) {
	if nl, ok := AssertNameLister(inner); ok {
		return nl.ListDirNames(ctx, p)
	}
	if fallback != nil {
		return fallback(ctx, p)
	}
	return inner.ListDir(ctx, p)
}

// ListDirWithMD5Via 转发带摘要列举；底层未实现 ⇒ **回落 `inner.ListDir`**
// （摘要变空 ⇒ 调用方走精确路径，而不是退化成「全部不一致」）。
//
// fallback 语义同 ListDirNamesVia（有过滤的装饰器必须传自己的 ListDir）。
func ListDirWithMD5Via(ctx context.Context, inner FS, path string,
	fallback func(context.Context, string) ([]Entry, error)) ([]Entry, error) {
	if ml, ok := AssertMD5Lister(inner); ok {
		return ml.ListDirWithMD5(ctx, path)
	}
	if fallback != nil {
		return fallback(ctx, path)
	}
	return inner.ListDir(ctx, path)
}

// SourceStatVia 转发「源文件 stat」（取装饰链最外层能力）；底层未实现 ⇒ **回落 stat**。
//
// fallback 为 nil 时用 `inner.Stat`；需要保留本层 stat 语义的装饰器（如 dav 的
// `Stat` 会补算 checksum）传入自己的 stat 函数——**单一实现**与**语义保真**兼顾。
func SourceStatVia(ctx context.Context, inner FS, p string,
	fallback func(context.Context, string) (*Entry, error)) (*Entry, error) {
	if ss, ok := AssertSourceStatter(inner); ok {
		return ss.SourceStat(ctx, p)
	}
	if fallback != nil {
		return fallback(ctx, p)
	}
	return inner.Stat(ctx, p)
}

// FileMetaVia 转发「读文件 meta」可选能力；底层未实现 ⇒ `nil, ErrUnsupported`。
//
// **不做回落**：meta 缺失与「底层不支持读 meta」是两种语义，回落读内容再合成 meta
// 会掩盖「该卷没有 meta 证据」这一事实（需要区分时由调用方自行决定）。
func FileMetaVia(ctx context.Context, inner FS, rel string) (*meta.FileMeta, error) {
	if pv, ok := inner.(meta.Provider); ok {
		return pv.FileMeta(ctx, rel)
	}
	return nil, fmt.Errorf("底层未实现 FileMeta: %w", ErrUnsupported)
}

// ChecksumAndSizeVia 转发「轻量摘要+大小」；底层未实现 ⇒ `("",0,ErrUnsupported)`。
//
// 不回落到 FileMeta：本能力存在的意义就是**避开冷结构 meta**，回落会让热路径
// 重新加载整份 meta（性能收益消失）。
func ChecksumAndSizeVia(ctx context.Context, inner FS, rel string) (string, int64, error) {
	if cp, ok := inner.(meta.ChecksumProvider); ok {
		return cp.ChecksumAndSize(ctx, rel)
	}
	return "", 0, fmt.Errorf("底层未实现 ChecksumAndSize: %w", ErrUnsupported)
}

// RegisterMetaVia 转发「presign 直传 meta 登记」；底层未实现 ⇒ ErrUnsupported。
func RegisterMetaVia(ctx context.Context, inner FS, rel string, size int64, sha256 string,
	mtime int64, extra map[string]any) error {
	r, ok := inner.(MetaRegistrar)
	if !ok {
		return fmt.Errorf("底层未实现 RegisterMeta: %w", ErrUnsupported)
	}
	return r.RegisterMeta(ctx, rel, size, sha256, mtime, extra)
}

// UpdateMetaExtraVia 转发「旁路 Extra 更新」；底层未实现 ⇒ ErrUnsupported。
func UpdateMetaExtraVia(ctx context.Context, inner FS, rel string, extra map[string]any) error {
	ue, ok := inner.(MetaExtraUpdater)
	if !ok {
		return fmt.Errorf("底层未实现 UpdateMetaExtra: %w", ErrUnsupported)
	}
	return ue.UpdateMetaExtra(ctx, rel, extra)
}

// IsUnsupported 报告错误是否表示「底层未实现该可选能力」。
//
// 供调用方区分「不支持」与「执行失败」（两者都可能是错误返回值，处置完全不同）。
func IsUnsupported(err error) bool { return errors.Is(err, ErrUnsupported) }
