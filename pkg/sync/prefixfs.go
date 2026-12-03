// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// prefixfs.go 是**桶前缀视图**装饰器：把「调用方键空间」（用户相对路径 rel）映射到
// 目标 FS 的**桶键空间**（`<prefix>/rel`），并在 ListDir/Stat 结果里剥回前缀，使调用方
// 看到的键空间与源一致。
//
// 用途（统一前缀入口——HTTP 上传/转存/备份/同步引擎同形）：
//   - 外部卷（共享卷）：底层键空间恒 `<owner>/<bucket>/...`（`volume.Location.FSPath`），
//     前缀 = `<owner>/user/`；
//   - 本地卷：底层 root 是租户根（`<storage_root>/<owner>`），前缀 = `user/`；
//   - 备份 manifest 功能桶：前缀 = `<owner>/backup/` / `backup/`。
//
// 若把用户相对路径（无 owner/bucket 段）直接喂给 Guard/Wrap：
//  1. `Guard` 的 `BucketOf` 会把 `docs/meta/x` 的第二段 meta 误判为 meta 桶 → 合法文件失败；
//  2. `meta.MetaPath` 无桶段 → sidecar 落用户可见目录（不被 `IsMetaPath` 过滤、与用户真实
//     `*.meta` 同路径互毁）；
//  3. 无 owner 前缀 → 不同 owner 同名相对路径互相覆盖（跨租户破坏）。
//
// 前缀化后三者同时消除（`Wrap` 在 `<owner>/user/rel` 上把 sidecar 写到 `<owner>/meta/rel.meta`）。
//
// **透明装饰器契约（R21）**：无条件转发全部可选能力接口（能力探测/`Innermost` 下探不得
// 因本层而恒 false——否则 RangeReader/meta.Provider/WriteIfAbsent/移动复制等静默降级）。
// 唯一有意豁免：`BlockAccessor`（直接转发会让引擎对无该能力的底层走块级路径，
// `ErrUnsupported` 无法表达「未实现」，需 Capability 探测语义——与其余装饰器同口径）。
type PrefixFS struct {
	FS
	// Prefix 是桶键空间前缀（恒以 "/" 结尾，除根映射外）。
	Prefix string
}

// NewPrefixFS 构造桶前缀视图（prefix 建议以 "/" 结尾，如 `alice/user/`）。
func NewPrefixFS(fs FS, prefix string) *PrefixFS {
	return &PrefixFS{FS: fs, Prefix: prefix}
}

// Inner 透明暴露被包装 FS（使 `Innermost` / `ApplyStagingQuota` 能下探到原始卷能力）。
func (p *PrefixFS) Inner() FS { return p.FS }

// Key 把调用方键映射到桶键空间。空键（根）必须映射为前缀**去尾斜杠**：否则
// `prefix+""` = `alice/user/` → Guard 拆到空段而被拒。
func (p *PrefixFS) Key(k string) string {
	t := trimSlashes(k)
	if t == "" {
		return trimSuffixSlash(p.Prefix)
	}
	return p.Prefix + t
}

// strip 把桶键空间路径剥回调用方键空间。
// strip 把底层 FS 键还原为视图相对键。
//
// **视图根必须互逆**（独立审核 P1，2026-10-18）：`Key("")` 返回 `trimSuffixSlash(Prefix)`
// （如 `"user"`，**去掉尾斜杠**），若只按 `Prefix`（`"user/"`）去前缀则 `strip("user") == "user"`
// ✗（应为 `""`）⇒ 根条目的 `Path` 泄漏内层桶键 ⇒ 下游把它当**用户路径**用：备份空子树时
// `WalkEntries` 原样返回根条目 ⇒ 目标 `PrefixFS("user/")` 上 `MakeDir("user")` ⇒ **幽灵目录
// `user/user`**；同步/删除传播也会按错路径 `Stat`/`Delete`。⇒ 显式映射回视图根 `""`。
func (p *PrefixFS) strip(k string) string {
	if k == trimSuffixSlash(p.Prefix) {
		return ""
	}
	return trimPrefix(k, p.Prefix)
}

// entry 剥回条目的 Path（nil 安全）。
func (p *PrefixFS) entry(e *Entry) *Entry {
	if e != nil {
		e.Path = p.strip(e.Path)
	}
	return e
}

// ListDir 列目录（剥回前缀）。
func (p *PrefixFS) ListDir(ctx context.Context, path string) ([]Entry, error) {
	es, err := p.FS.ListDir(ctx, p.Key(path))
	for i := range es {
		es[i].Path = p.strip(es[i].Path)
	}
	return es, err
}

// ListDirNames 转发轻量列举能力（未实现时回落 ListDir）：装配期只分类名字的场景
// 可跳过外部卷逐条补齐精确 size 的高成本路径（见 NameLister）。
func (p *PrefixFS) ListDirNames(ctx context.Context, path string) ([]Entry, error) {
	nl, ok := AssertNameLister(p.FS)
	if !ok {
		return p.ListDir(ctx, path)
	}
	es, err := nl.ListDirNames(ctx, p.Key(path))
	for i := range es {
		es[i].Path = p.strip(es[i].Path)
	}
	return es, err
}

// ListDirWithMD5 转发带摘要列举（未实现时回落 ListDir）：与 ListDirNames 同理——
// 装饰器漏转发 ⇒ 消费方退回昂贵路径（baidupcs 逐文件 meta，实测慢 95 倍）。
func (p *PrefixFS) ListDirWithMD5(ctx context.Context, path string) ([]Entry, error) {
	ml, ok := AssertMD5Lister(p.FS)
	if !ok {
		return p.ListDir(ctx, path)
	}
	es, err := ml.ListDirWithMD5(ctx, p.Key(path))
	for i := range es {
		es[i].Path = p.strip(es[i].Path)
	}
	return es, err
}

// Stat 返回条目（剥回前缀）。
//
// **视图根**（path==""）恒视为存在的目录：底层 `<prefix>` 可能尚未创建（首次 pull、
// 空用户桶），而调用方（sync 引擎枚举源根）需要「空目录」语义——与 `StorageFS.Stat("")`
// 返回合成根目录的既有约定一致；否则首次 pull 会报「源路径不存在」。真实错误
// （网络/权限等）不吞。
func (p *PrefixFS) Stat(ctx context.Context, path string) (*Entry, error) {
	e, err := p.FS.Stat(ctx, p.Key(path))
	if path == "" && e == nil && (err == nil || errors.Is(err, os.ErrNotExist)) {
		return &Entry{Path: "", IsDir: true}, nil
	}
	return p.entry(e), err
}

// SourceStat 转发「非合成 Stat」能力（R21/R24）：键映射后委托内层。
//
// 语义与 Stat 的差别只在**本层不改写**——PrefixFS 本就不改写 Stat 的值，这里保持同等映射
// （空路径的「区域根」特例与 Stat 一致），使 trusted 的写后校验拿到同一视图上的底层事实。
func (p *PrefixFS) SourceStat(ctx context.Context, path string) (*Entry, error) {
	ss, ok := p.FS.(SourceStatter)
	if !ok {
		return p.Stat(ctx, path)
	}
	e, err := ss.SourceStat(ctx, p.Key(path))
	if path == "" && e == nil && (err == nil || errors.Is(err, os.ErrNotExist)) {
		return &Entry{Path: "", IsDir: true}, nil
	}
	return p.entry(e), err
}

// OpenRead 读文件（加前缀）。
func (p *PrefixFS) OpenRead(ctx context.Context, path string) (io.ReadCloser, error) {
	return p.FS.OpenRead(ctx, p.Key(path))
}

// WriteFile 写文件（加前缀）。
func (p *PrefixFS) WriteFile(ctx context.Context, key LogicalKey, path string, r io.Reader, size, mtime int64) error {
	return p.FS.WriteFile(ctx, key, p.Key(path), r, size, mtime)
}

// WriteIfAbsent 转发原子唯一写（加前缀）；底层未实现 → ErrUnsupported（调用方回落）。
func (p *PrefixFS) WriteIfAbsent(ctx context.Context, path string, r io.Reader, size, mtime int64) (bool, error) {
	w, ok := p.FS.(WriteIfAbsent)
	if !ok {
		// 不得返回 (false,nil)：「未实现」会被调用方读成「目标已存在」（转存幂等分支）→ 静默丢写。
		return false, fmt.Errorf("PrefixFS: 底层未实现 WriteIfAbsent: %w", ErrUnsupported)
	}
	return w.WriteIfAbsent(ctx, p.Key(path), r, size, mtime)
}

// Rename 改名（两端都加前缀）。
func (p *PrefixFS) Rename(ctx context.Context, from, to string) error {
	return p.FS.Rename(ctx, p.Key(from), p.Key(to))
}

// Delete 删除（加前缀）。
func (p *PrefixFS) Delete(ctx context.Context, path string) error {
	return p.FS.Delete(ctx, p.Key(path))
}

// MakeDir 建目录（加前缀）。
func (p *PrefixFS) MakeDir(ctx context.Context, path string) error {
	return p.FS.MakeDir(ctx, p.Key(path))
}

// WriteFromStagedPath 转发 staging 路径复用（relPath 走本层键映射；stagedPath 原样透传）。
func (p *PrefixFS) WriteFromStagedPath(ctx context.Context, relPath, stagedPath string, size, mtime int64) error {
	sp, ok := p.FS.(StagedPathReuse)
	if !ok {
		return fmt.Errorf("PrefixFS: 底层未实现 WriteFromStagedPath: %w", ErrUnsupported)
	}
	return sp.WriteFromStagedPath(ctx, p.Key(relPath), stagedPath, size, mtime)
}

// Move 转发同卷移动（两端加前缀）；底层未实现 → ErrUnsupported。
func (p *PrefixFS) Move(ctx context.Context, from, to string) error {
	m, ok := p.FS.(Mover)
	if !ok {
		return fmt.Errorf("PrefixFS: 底层未实现 Move: %w", ErrUnsupported)
	}
	return m.Move(ctx, p.Key(from), p.Key(to))
}

// Copy 转发同卷复制（两端加前缀）；底层未实现 → ErrUnsupported。
func (p *PrefixFS) Copy(ctx context.Context, from, to string) error {
	c, ok := p.FS.(Copier)
	if !ok {
		return fmt.Errorf("PrefixFS: 底层未实现 Copy: %w", ErrUnsupported)
	}
	return c.Copy(ctx, p.Key(from), p.Key(to))
}

// Link 转发硬链接（两端加前缀）；底层未实现 → ErrUnsupported。
func (p *PrefixFS) Link(ctx context.Context, from, to string) error {
	l, ok := p.FS.(Linker)
	if !ok {
		return fmt.Errorf("PrefixFS: 底层未实现 Link: %w", ErrUnsupported)
	}
	return l.Link(ctx, p.Key(from), p.Key(to))
}

// ReserveSpace 转发卷容量预检（加前缀）；底层未实现 → ErrUnsupported（调用方跳过卷配额）。
func (p *PrefixFS) ReserveSpace(ctx context.Context, relPath string, size int64) error {
	rs, ok := p.FS.(ReserveSpace)
	if !ok {
		return fmt.Errorf("PrefixFS: 底层未实现 ReserveSpace: %w", ErrUnsupported)
	}
	return rs.ReserveSpace(ctx, p.Key(relPath), size)
}

// OpenRangeRead 转发定点读（加前缀）；底层未实现 → ErrUnsupported。
func (p *PrefixFS) OpenRangeRead(ctx context.Context, path string, offset, size int64) (io.ReadCloser, error) {
	rr, ok := p.FS.(RangeReader)
	if !ok {
		return nil, fmt.Errorf("PrefixFS: 底层未实现 OpenRangeRead: %w", ErrUnsupported)
	}
	return rr.OpenRangeRead(ctx, p.Key(path), offset, size)
}

// LookupByChecksum 转发「按内容反查」（R21/R24），并把命中路径**剥回调用方键空间**
// （底层返回桶键空间路径；与 DirectURL 的 `Key()` 正向映射成对）。
// 底层未实现该能力 ⇒ 返回 nil（调用方按"不支持"处理，不得当作无命中）。
func (p *PrefixFS) LookupByChecksum(checksum string) []string {
	cl, ok := p.FS.(ContentLocator)
	if !ok {
		return nil
	}
	paths := cl.LookupByChecksum(checksum)
	out := make([]string, 0, len(paths))
	for _, r := range paths {
		out = append(out, p.strip(r))
	}
	return out
}

// DirectURL 转发直链（加前缀）；底层未实现 → ErrUnsupported（调用方回落服务端转发）。
func (p *PrefixFS) DirectURL(ctx context.Context, relPath string) (string, bool, error) {
	d, ok := p.FS.(DirectURLProvider)
	if !ok {
		return "", false, fmt.Errorf("PrefixFS: 底层未实现 DirectURL: %w", ErrUnsupported)
	}
	return d.DirectURL(ctx, p.Key(relPath))
}

// FileMeta 转发 sidecar 读取（加前缀）；底层未实现 → ErrUnsupported。
func (p *PrefixFS) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	pv, ok := p.FS.(meta.Provider)
	if !ok {
		return nil, fmt.Errorf("PrefixFS: 底层未实现 FileMeta: %w", ErrUnsupported)
	}
	return pv.FileMeta(ctx, p.Key(rel))
}

// ChecksumAndSize 转发**可选能力**（R21：装饰器必须转发全部可选能力，否则调用方静默回落重路径）。
func (p *PrefixFS) ChecksumAndSize(ctx context.Context, rel string) (string, int64, error) {
	cp, ok := p.FS.(meta.ChecksumProvider)
	if !ok {
		return "", 0, fmt.Errorf("PrefixFS: 底层未实现 ChecksumAndSize: %w", ErrUnsupported)
	}
	return cp.ChecksumAndSize(ctx, p.Key(rel))
}

// IsLocalVolume 转发本地性自述（不涉及路径）；底层未实现 = 外部卷（全仓「未实现默认外部」）。
func (p *PrefixFS) IsLocalVolume() bool {
	lv, ok := p.FS.(LocalVolume)
	return ok && lv.IsLocalVolume()
}

// ExemptStagingQuota 转发 staging 豁免自述；底层未实现 = 不豁免（默认强制 gate，fail-safe）。
func (p *PrefixFS) ExemptStagingQuota() bool {
	ex, ok := p.FS.(StagingQuotaExempt)
	return ok && ex.ExemptStagingQuota()
}

// WithStagingQuota 转发到内层（`ApplyStagingQuota` 对「最内层自管但外层不转发」会静默
// 不注入且不包 gate → staging 配额失效；装饰器必须透明转发）。
func (p *PrefixFS) WithStagingQuota(q StagingQuotaTracker) {
	if sc, ok := p.FS.(StagingQuotaCapable); ok {
		sc.WithStagingQuota(q)
	}
}

// trimSlashes 去掉首尾斜杠（空串安全）。
func trimSlashes(s string) string { return trimSuffixSlash(trimPrefixSlash(s)) }

// trimPrefixSlash 去掉**全部**前导斜杠。
func trimPrefixSlash(s string) string {
	for len(s) > 0 && s[0] == '/' {
		s = s[1:]
	}
	return s
}

// trimSuffixSlash 去掉全部尾随斜杠。
func trimSuffixSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}

// trimPrefix 去前缀（对齐 strings.TrimPrefix，但仅在命中时拷贝）。
func trimPrefix(s, prefix string) string {
	if len(prefix) > 0 && len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):]
	}
	return s
}

// ---- 能力平权断言（R21：新增可选能力接口必须在此补断言或显式豁免）----

var (
	_ FS                  = (*PrefixFS)(nil)
	_ innerFS             = (*PrefixFS)(nil)
	_ WriteIfAbsent       = (*PrefixFS)(nil)
	_ ReserveSpace        = (*PrefixFS)(nil)
	_ LocalVolume         = (*PrefixFS)(nil)
	_ Mover               = (*PrefixFS)(nil)
	_ Copier              = (*PrefixFS)(nil)
	_ Linker              = (*PrefixFS)(nil)
	_ RangeReader         = (*PrefixFS)(nil)
	_ DirectURLProvider   = (*PrefixFS)(nil)
	_ StagingQuotaCapable = (*PrefixFS)(nil)
	_ StagingQuotaExempt  = (*PrefixFS)(nil)
	_ meta.Provider       = (*PrefixFS)(nil)
	_ StagedPathReuse     = (*PrefixFS)(nil)
	// BlockAccessor 有意豁免（见文件头注释）。
)

// _ 能力断言：PrefixFS 必须转发 NameLister（装配期装配在带前缀的卷上）。
var (
	_ NameLister = (*PrefixFS)(nil)

	_ MD5Lister = (*PrefixFS)(nil)
)

// 编译期能力断言（门禁 R21）：透明装饰器必须声明全部 `pkg/sync` 可选能力，否则上层
// `fs.(能力)` 断言恒 false ⇒ **静默降级**（批量校验 / 秒传刷新被悄悄跳过）。
var (
	_ BatchVerifier    = (*PrefixFS)(nil)
	_ RapidRefresher   = (*PrefixFS)(nil)
	_ CacheInvalidator = (*PrefixFS)(nil)
)

// VerifyMany 转发批量校验（透明装饰器必须转发，否则上层 `AssertBatchVerifier` 恒 false）。
//
// **必须做键空间映射**（2026-12-02 现网缺陷修复）：本类型的键语义是「相对 Prefix 的视图键」，
// 底层看到的是桶键 `<Prefix><视图键>`。裸透传会让底层按**缺 prefix 的 key** 去查 ⇒ 全部 not found
// ⇒ 上层读成「对象不可见」⇒ 只退避不计失败 ⇒ **永不收敛**（实测 254 条 `blob_pending_verify`
// 停在 attempts=2 一个多月，`secretdata` 的 inner 正是 `enclosure.FS`（内嵌本类型，prefix="s/")）。
//
// 映射成对：进 `Key()`、出 `strip()`（`Item.Key` 必须还原成视图键，否则调用方的 items 与
// 结果对不上号——调用方按 **index** 关联）。
//
// 底层未实现该能力 ⇒ 返回 **nil**：调用方（secretdata.verifyBatchAndRepair）已有「结果长度
// 与请求不符 ⇒ 无法判定 ⇒ 跳过批量校验」的防御分支，且 Put 内部本就逐块即时复核 ⇒ 零回归。
// **不得**返回「全部 mismatch」——那会被读成需要重传而触发无谓重传。
func (p *PrefixFS) VerifyMany(ctx context.Context, items []VerifyItem) []VerifyResult {
	bv, ok := p.FS.(BatchVerifier)
	if !ok {
		return nil
	}
	if len(items) == 0 {
		return bv.VerifyMany(ctx, items)
	}
	mapped := make([]VerifyItem, len(items))
	for i, it := range items {
		mapped[i] = it
		mapped[i].Key = p.Key(it.Key)
	}
	out := bv.VerifyMany(ctx, mapped)
	if len(out) != len(items) {
		return out // 长度不符由调用方按「无法判定」处置，不在此伪造
	}
	for i := range out {
		out[i].Item.Key = items[i].Key
	}
	return out
}

// RapidRefresh 转发秒传刷新（零传输刷新远端 meta）；底层未实现 ⇒ ErrUnsupported（调用方回落重传）。
//
// 同样必须映射键空间（见 VerifyMany 注释）：裸透传会把刷新打到**不存在**的路径 ⇒ 恒失败 ⇒
// 调用方无谓回落整文件重传（性能白损）。
func (p *PrefixFS) RapidRefresh(ctx context.Context, item VerifyItem) (bool, error) {
	rr, ok := p.FS.(RapidRefresher)
	if !ok {
		return false, fmt.Errorf("PrefixFS: 底层未实现 RapidRefresh: %w", ErrUnsupported)
	}
	item.Key = p.Key(item.Key)
	return rr.RapidRefresh(ctx, item)
}

// ---- 存储审查能力转发（2026-11-11 能力下沉 pkg/sync 后必须转发）----
//
// 为什么必须转发：装饰器不实现这两个接口时，上层 `fs.(StorageInspector)` 断言恒 false ⇒
// **静默降级**（把"底层支持审查"误判为"不支持"）。底层未实现 ⇒ 返回 ErrUnsupported，
// 由调用方按"未实现"处置，而**不是**让断言失败。
//
// **键空间映射**（2026-12-02）：`rel` 是视图键 ⇒ 进 `Key()`，返回结构里的 `Rel` /
// `RealPath` 是视图侧展示值 ⇒ 出 `strip()`。裸透传会让 trace 显示**错的容器链**
// （实测：真实 8 层容器只显示 2 层，把排查引向「索引与云端不一致」的错方向）。
func (p *PrefixFS) Trace(ctx context.Context, rel string, mode InspectMode) (*PathTrace, error) {
	f, ok := any(p.FS).(StorageInspector)
	if !ok {
		return nil, ErrUnsupported
	}
	out, err := f.Trace(ctx, p.Key(rel), mode)
	if err != nil {
		return nil, err
	}
	return p.stripTrace(out), nil
}

func (p *PrefixFS) Explain(ctx context.Context, realRel string, mode InspectMode) (*RealExplanation, error) {
	f, ok := any(p.FS).(StorageInspector)
	if !ok {
		return nil, ErrUnsupported
	}
	out, err := f.Explain(ctx, p.Key(realRel), mode)
	if err != nil {
		return nil, err
	}
	if out != nil {
		out.RealPath = p.strip(out.RealPath)
	}
	return out, nil
}

func (p *PrefixFS) TraceTree(ctx context.Context, rel string, depth int, mode InspectMode) (*PathTrace, error) {
	f, ok := any(p.FS).(TreeInspector)
	if !ok {
		return nil, ErrUnsupported
	}
	out, err := f.TraceTree(ctx, p.Key(rel), depth, mode)
	if err != nil {
		return nil, err
	}
	return p.stripTrace(out), nil
}

// stripTrace 把 trace 结果里的视图键字段剥回视图命名空间（递归处理子树）。
func (p *PrefixFS) stripTrace(t *PathTrace) *PathTrace {
	if t == nil {
		return nil
	}
	t.Rel = p.strip(t.Rel)
	for i := range t.Containers {
		t.Containers[i].RealPath = p.strip(t.Containers[i].RealPath)
	}
	for i := range t.Children {
		t.Children[i] = *p.stripTrace(&t.Children[i])
	}
	return t
}

// ---- 目录 meta 清理能力转发（2026-11-12 能力下沉 pkg/sync 后必须转发）----
//
// 与审查能力同口径（见上）：装饰器不实现 ⇒ 上层 `fs.(DirMetaCleaner)` 断言恒 false ⇒
// **静默降级**（把"底层能清理残留"误判为"不支持"）。底层未实现 ⇒ ErrUnsupported。
//
// **容器路径故意不映射（与 VerifyMany/Trace 不同类，勿“顺手改齐”）**：`container` 是
// **存储根坐标系下的物理容器路径**（由领域层从 `metaEntry.dirSeg` 直接给出，它们随后就用这份
// 值去调底层 `Delete`——已在底层坐标系里），**不是**视图相对的对象键。案例（secretdata）：
// `rename_move.go` 把 `dirSeg` 写进事项 `Path`，执行器把它原样交回本方法，而 secretdata 自身
// 已实现该方法并在内部经 `s.inner.Delete` 完成映射 ⇒ 此处再套一层 prefix 会造成**双前缀**。
func (p *PrefixFS) CleanupStaleDirMeta(ctx context.Context, container string) (int, error) {
	c, ok := any(p.FS).(DirMetaCleaner)
	if !ok {
		return 0, ErrUnsupported
	}
	return c.CleanupStaleDirMeta(ctx, container)
}

// InvalidateCachedObject 转发缓存失效（R21 透明装饰器契约）：卷层在检测到解密/校验失败时
// 调用它让缓存失效并回源重取；本层不判定内容（只看密文窗口，不知道边界）。
//
// **必须映射键空间**（2026-12-03 真机实证）：本层键语义是「相对 Prefix 的视图键」，
// 缓存条目按**桶键**（`<prefix><视图键>`）索引 ⇒ 裸透传会清不到真实条目（日志显示「已失效」
// 但回源重试仍读到同一份坏密文）。与 OpenRead/Stat 同源用 `Key()`。
func (p *PrefixFS) InvalidateCachedObject(ctx context.Context, rel string) error {
	ci, ok := any(p.FS).(CacheInvalidator)
	if !ok {
		return nil // 底层无缓存能力 ⇒ no-op（无缓存时无需失效）
	}
	return ci.InvalidateCachedObject(ctx, p.Key(rel))
}

var (
	_ StorageInspector = (*PrefixFS)(nil)
	_ TreeInspector    = (*PrefixFS)(nil)
	_ DirMetaCleaner   = (*PrefixFS)(nil)
	_ SourceStatter    = (*PrefixFS)(nil)
)

// 编译期契约：本装饰器必须支持 `DecoratorCapabilities` 的**全部**共同可选能力
// ⇒ 新增可选能力（加入该聚合接口）会**在此处编译失败**，强制补齐转发。
var (
	_ DecoratorCapabilities = (*PrefixFS)(nil)
)

// 编译期断言：PrefixFS 必须转发「按内容反查」（R21/R24，漏转发会静默降级）。
var (
	_ ContentLocator = (*PrefixFS)(nil)
)

// OrphanChunks 转发「孤儿审计」可选能力（R21/R24：聚合接口强制，漏转发编译期失败）。
// 只读、无副作用 ⇒ 直接委托；底层未实现 ⇒ ErrUnsupported（调用方按"不支持"处理）。
func (p *PrefixFS) OrphanChunks(ctx context.Context) (OrphanReport, error) {
	if a, ok := p.FS.(OrphanAuditor); ok {
		return a.OrphanChunks(ctx)
	}
	return OrphanReport{}, fmt.Errorf("PrefixFS: 底层未实现孤儿审计: %w", ErrUnsupported)
}

// 编译期断言：必须转发「孤儿审计」能力（R21/R24）。
var (
	_ OrphanAuditor = (*PrefixFS)(nil)
)

// AuditMeta 转发「元数据审计」可选能力（R21/R24：聚合接口强制）。
func (p *PrefixFS) AuditMeta(ctx context.Context) (MetaAuditReport, error) {
	if a, ok := p.FS.(MetaAuditor); ok {
		return a.AuditMeta(ctx)
	}
	return MetaAuditReport{}, fmt.Errorf("PrefixFS: 底层未实现元数据审计: %w", ErrUnsupported)
}

// 编译期断言：必须转发「元数据审计」能力（R21/R24）。
var (
	_ MetaAuditor = (*PrefixFS)(nil)
)
