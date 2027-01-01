// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// ownerfs.go 实现 **owner 限定声明的「调用方面」键映射视图**（设计 §4.1「客户端可达区间」）。
//
// **两个视图（必须分离，2026-10-13 用户裁定 A + CI 实测）**：
//   - **wrapper 面**：`NewFS(src, d)` = 区域相对视图（`PrefixFS(特权源, 声明前缀)`）——封装处理器
//     （secretdata 等）把视图当通用 FS，在区域内自建**随机容器名 + blob 名**（区域相对键）；
//   - **调用方面**：本文件的 `ownerFS`，装在 `backend.FS()` 上——调用方（HTTP/DAV/S3/分享/云任务/
//     接缝）恒用 `<owner>/<bucket>/<rel>`。
//
// 二者**共用一个 FS 对象**是不可能的：CI 实证 `secretdata: 写目录 meta <随机容器> 失败: 键首段
// owner "lUFXQHBU8KCp9OFI" 与声明 owner "alice" 不符`（单一映射无法同时满足两种键空间）。
//
// 映射（调用方键 → 源卷键）：
//
//	<owner>/<bucket>/<rel>  →  <declOwner>/<bucket>/<sub>/<rel>
//
// **不变式（逐条都有判据/测试）**：
//  1. **owner 由声明给定（权威）**，键上的 owner 只做**精确相等**校验（不折叠、不通配；
//     不符 ⇒ 不存在语义，不泄漏他人数据存在性）；
//  2. **bucket 白名单 = 保留功能桶（全部 8 个）**，与 `Decl.Footprint()` 的封印足迹**同源**
//     ⇒「能碰到的键集合」与「封住的键集合」结构性相等（否则会出现「映射可写、但没被封」的洞）；
//  3. **严格段校验**：拒绝空段、`.`、`..`、反斜杠、控制字符 ⇒ 绝不使用会归一化的 `path.Join`
//     （否则 `alice/user/../meta/x` 会被静默折叠、越出区域甚至越出 owner）；
//  4. **根/无 owner 键拒绝**（区域是**每桶**的，卷根无对应物 ⇒ 明确规定为不存在，不做猜测）；
//  5. 映射是**定值插入**：单射、无别名（不同调用方键从不落到同一源卷键）；
//  6. **真值报告键翻译**：链上 `TrueUsageReporter` 在区域键空间工作，本层实现该接口并翻译键，
//     使 `capacity.TrueUsageOf(be.FS()).TrueSize(callerKey)` 仍成立（装饰器不冒充真值）。
type ownerFS struct {
	syncpkg.FS
	owner string
	sub   string
	vol   string
}

// errOwnerMismatch 表示键首段与声明 owner 不符（越权访问被拒；对外表现为「不存在」）。
type errOwnerMismatch struct{ got, want string }

func (e *errOwnerMismatch) Error() string {
	return fmt.Sprintf("enclosure: 键首段 owner %q 与声明 owner %q 不符（越权访问被拒）", e.got, e.want)
}

func (e *errOwnerMismatch) Is(target error) bool { return target == fs.ErrNotExist } // sproxy:err-eq-ok Is(target) 实现内部比较

// errBadKey 表示键不满足「调用方面」契约（段非法 / 根键 / 非保留桶）：一律按不存在拒绝。
type errBadKey struct {
	vol    string
	key    string
	reason string
}

func (e *errBadKey) Error() string {
	return fmt.Sprintf("enclosure: 卷 %q 的键 %q 非法（%s）", e.vol, e.key, e.reason)
}

func (e *errBadKey) Is(target error) bool { return target == fs.ErrNotExist } // sproxy:err-eq-ok Is(target) 实现内部比较

// validSegments 把键切成段并做**严格校验**（不变式 3）：空段/`.`/`..`/反斜杠/控制字符一律拒绝。
// 刻意不使用 `path.Join`（它会静默折叠 `..` ⇒ 越界）。
func validSegments(key string) ([]string, error) {
	if strings.Contains(key, `\`) {
		return nil, errors.New("含反斜杠")
	}
	t := strings.Trim(key, "/")
	if t == "" {
		return nil, errors.New("空键（卷根无对应区域）")
	}
	segs := strings.Split(t, "/")
	for _, s := range segs {
		if s == "" {
			return nil, errors.New("含空路径段")
		}
		if s == "." || s == ".." {
			return nil, errors.New("含 . / .. 路径段")
		}
		for i := 0; i < len(s); i++ {
			if s[i] < 0x20 || s[i] == 0x7f {
				return nil, errors.New("含控制字符")
			}
		}
	}
	return segs, nil
}

// key 把调用方键映射为源卷键（不变式 1/2/3/4）。
func (o *ownerFS) key(k string) (string, error) {
	segs, err := validSegments(k)
	if err != nil {
		return "", &errBadKey{vol: o.vol, key: k, reason: err.Error()}
	}
	if len(segs) < 2 {
		// 只有 <owner> 一段：无法确定桶（区域是每桶的）⇒ 明确规定为不存在。
		return "", &errBadKey{vol: o.vol, key: k, reason: "缺少 <bucket> 段（区域按桶定义）"}
	}
	if segs[0] != o.owner {
		return "", &errOwnerMismatch{got: segs[0], want: o.owner}
	}
	if !storage.IsReservedBucketName(segs[1]) {
		// 白名单与封印足迹同源（不变式 2）：非保留桶不在足迹内 ⇒ 必须拒绝，否则出现「可写未封」。
		return "", &errBadKey{vol: o.vol, key: k, reason: "非保留功能桶（不在封印足迹内）"}
	}
	parts := make([]string, 0, len(segs)+2)
	parts = append(parts, o.owner, segs[1])
	if o.sub != "" {
		parts = append(parts, strings.Split(o.sub, "/")...)
	}
	parts = append(parts, segs[2:]...)
	return strings.Join(parts, "/"), nil
}

// strip 把源卷键反向剥离回调用方键空间（列举/Stat 回填）；不在足迹内的路径原样返回。
func (o *ownerFS) strip(k string) string {
	t := strings.Trim(strings.Trim(k, "/"), "/")
	segs := strings.Split(t, "/")
	if len(segs) < 2 || segs[0] != o.owner || !storage.IsReservedBucketName(segs[1]) {
		return k
	}
	rest := segs[2:]
	if o.sub != "" {
		subSegs := strings.Split(o.sub, "/")
		if len(rest) < len(subSegs) {
			return k
		}
		if strings.Join(rest[:len(subSegs)], "/") != o.sub {
			return k
		}
		rest = rest[len(subSegs):]
	}
	out := append([]string{segs[0], segs[1]}, rest...)
	return strings.Join(out, "/")
}

func (o *ownerFS) entry(e *syncpkg.Entry) *syncpkg.Entry {
	if e == nil {
		return nil
	}
	e.Path = o.strip(e.Path)
	return e
}

// ---- FS 基础方法（全部经 key 映射，失败即 fail-closed） ----

func (o *ownerFS) Inner() syncpkg.FS { return o.FS }

func (o *ownerFS) ListDir(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	src, err := o.key(p)
	if err != nil {
		return nil, err
	}
	entries, lerr := o.FS.ListDir(ctx, src)
	if lerr != nil {
		return nil, lerr
	}
	for i := range entries {
		o.entry(&entries[i])
	}
	return entries, nil
}

// ListDirNames 转发轻量列举（未实现时回落 ListDir）：装配期只按名字分类时，
// 避免外部卷对每个条目批量 `meta` 补精确 size（1.2 万 blob ⇒ 数百次 CLI + 限流）。
func (o *ownerFS) ListDirNames(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	nl, ok := syncpkg.AssertNameLister(o.FS)
	if !ok {
		return o.ListDir(ctx, p)
	}
	src, err := o.key(p)
	if err != nil {
		return nil, err
	}
	entries, lerr := nl.ListDirNames(ctx, src)
	if lerr != nil {
		return nil, lerr
	}
	for i := range entries {
		o.entry(&entries[i])
	}
	return entries, nil
}

// ListDirWithMD5 转发带摘要列举（未实现时回落 ListDir）：与 ListDirNames 同一路径翻译，
// 装饰器漏转发 ⇒ 消费方退回昂贵路径（baidupcs 逐文件 meta，实测 41.8s vs 0.44s）。
func (o *ownerFS) ListDirWithMD5(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	ml, ok := syncpkg.AssertMD5Lister(o.FS)
	if !ok {
		return o.ListDir(ctx, p)
	}
	src, err := o.key(p)
	if err != nil {
		return nil, err
	}
	entries, lerr := ml.ListDirWithMD5(ctx, src)
	if lerr != nil {
		return nil, lerr
	}
	for i := range entries {
		o.entry(&entries[i])
	}
	return entries, nil
}

func (o *ownerFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	src, err := o.key(p)
	if err != nil {
		return nil, err
	}
	e, serr := o.FS.Stat(ctx, src)
	if serr != nil {
		return nil, serr
	}
	return o.entry(e), nil
}

// SourceStat 转发「非合成 Stat」（R21/R24）：**保留 owner 键映射与严格段校验**（映射是安全
// 边界，不得跳过），只跳过下层的合成改写并把结果翻译回调用方键空间。
func (o *ownerFS) SourceStat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	src, err := o.key(p)
	if err != nil {
		return nil, err
	}
	var e *syncpkg.Entry
	var serr error
	if ss, ok := o.FS.(syncpkg.SourceStatter); ok {
		e, serr = ss.SourceStat(ctx, src)
	} else {
		e, serr = o.FS.Stat(ctx, src)
	}
	if serr != nil {
		return nil, serr
	}
	return o.entry(e), nil
}

func (o *ownerFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	src, err := o.key(p)
	if err != nil {
		return nil, err
	}
	return o.FS.OpenRead(ctx, src)
}

func (o *ownerFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, size, mtime int64) error {
	src, err := o.key(p)
	if err != nil {
		return err
	}
	return o.FS.WriteFile(ctx, key, src, r, size, mtime)
}

func (o *ownerFS) MakeDir(ctx context.Context, p string) error {
	src, err := o.key(p)
	if err != nil {
		return err
	}
	return o.FS.MakeDir(ctx, src)
}

func (o *ownerFS) Delete(ctx context.Context, p string) error {
	src, err := o.key(p)
	if err != nil {
		return err
	}
	return o.FS.Delete(ctx, src)
}

func (o *ownerFS) Rename(ctx context.Context, from, to string) error {
	sf, err := o.key(from)
	if err != nil {
		return err
	}
	st, err := o.key(to)
	if err != nil {
		return err
	}
	return o.FS.Rename(ctx, sf, st)
}

// ---- 可选能力（R21：全量转发；键映射后委托；底层未实现 → ErrUnsupported） ----

func (o *ownerFS) OpenRangeRead(ctx context.Context, p string, offset, size int64) (io.ReadCloser, error) {
	src, err := o.key(p)
	if err != nil {
		return nil, err
	}
	rr, ok := o.FS.(syncpkg.RangeReader)
	if !ok {
		return nil, fmt.Errorf("ownerFS: 底层未实现 OpenRangeRead: %w", syncpkg.ErrUnsupported)
	}
	return rr.OpenRangeRead(ctx, src, offset, size)
}

func (o *ownerFS) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	src, err := o.key(rel)
	if err != nil {
		return nil, err
	}
	pv, ok := o.FS.(meta.Provider)
	if !ok {
		return nil, fmt.Errorf("ownerFS: 底层未实现 FileMeta: %w", syncpkg.ErrUnsupported)
	}
	return pv.FileMeta(ctx, src)
}

// ChecksumAndSize 转发可选能力（R21）；同样先做逻辑→物理路径映射。
func (o *ownerFS) ChecksumAndSize(ctx context.Context, rel string) (string, int64, error) {
	src, err := o.key(rel)
	if err != nil {
		return "", 0, err
	}
	cp, ok := o.FS.(meta.ChecksumProvider)
	if !ok {
		return "", 0, fmt.Errorf("ownerFS: 底层未实现 ChecksumAndSize: %w", syncpkg.ErrUnsupported)
	}
	return cp.ChecksumAndSize(ctx, src)
}

func (o *ownerFS) WriteIfAbsent(ctx context.Context, p string, r io.Reader, size, mtime int64) (bool, error) {
	src, err := o.key(p)
	if err != nil {
		return false, err
	}
	return syncpkg.WriteIfAbsentVia(ctx, o.FS, src, r, size, mtime)
}

func (o *ownerFS) Move(ctx context.Context, from, to string) error {
	sf, err := o.key(from)
	if err != nil {
		return err
	}
	st, err := o.key(to)
	if err != nil {
		return err
	}
	return syncpkg.MoveVia(ctx, o.FS, sf, st)
}

func (o *ownerFS) Copy(ctx context.Context, from, to string) error {
	sf, err := o.key(from)
	if err != nil {
		return err
	}
	st, err := o.key(to)
	if err != nil {
		return err
	}
	return syncpkg.CopyVia(ctx, o.FS, sf, st)
}

func (o *ownerFS) Link(ctx context.Context, from, to string) error {
	sf, err := o.key(from)
	if err != nil {
		return err
	}
	st, err := o.key(to)
	if err != nil {
		return err
	}
	return syncpkg.LinkVia(ctx, o.FS, sf, st)
}

func (o *ownerFS) WriteFromStagedPath(ctx context.Context, relPath, stagedPath string, size, mtime int64) error {
	src, err := o.key(relPath)
	if err != nil {
		return err
	}
	return syncpkg.WriteFromStagedPathVia(ctx, o.FS, src, stagedPath, size, mtime)
}

func (o *ownerFS) ReserveSpace(ctx context.Context, relPath string, size int64) error {
	src, err := o.key(relPath)
	if err != nil {
		return err
	}
	return syncpkg.ReserveSpaceVia(ctx, o.FS, src, size)
}

func (o *ownerFS) RegisterMeta(ctx context.Context, rel string, size int64, sha256 string, mtime int64, extra map[string]any) error {
	src, err := o.key(rel)
	if err != nil {
		return err
	}
	r, ok := o.FS.(syncpkg.MetaRegistrar)
	if !ok {
		return fmt.Errorf("ownerFS: 底层未实现 RegisterMeta: %w", syncpkg.ErrUnsupported)
	}
	return r.RegisterMeta(ctx, src, size, sha256, mtime, extra)
}

func (o *ownerFS) UpdateMetaExtra(ctx context.Context, rel string, extra map[string]any) error {
	src, err := o.key(rel)
	if err != nil {
		return err
	}
	u, ok := o.FS.(syncpkg.MetaExtraUpdater)
	if !ok {
		return fmt.Errorf("ownerFS: 底层未实现 UpdateMetaExtra: %w", syncpkg.ErrUnsupported)
	}
	return u.UpdateMetaExtra(ctx, src, extra)
}

func (o *ownerFS) DirectURL(ctx context.Context, relPath string) (string, bool, error) {
	src, err := o.key(relPath)
	if err != nil {
		return "", false, err
	}
	d, ok := o.FS.(syncpkg.DirectURLProvider)
	if !ok {
		return "", false, fmt.Errorf("ownerFS: 底层未实现 DirectURL: %w", syncpkg.ErrUnsupported)
	}
	return d.DirectURL(ctx, src)
}

// TrueUsage 真值报告：键翻译后委托（不变式 6）。
// 只翻译 **TrueSize 的键**（TrueUsage 是卷级合计，无键）。
func (o *ownerFS) TrueUsage() (int64, bool) {
	r, ok := capacity.TrueUsageOf(o.FS)
	if !ok {
		return 0, false
	}
	return r.TrueUsage()
}

// TrueSize 键翻译后取真值（调用方键 → 区域键 ⇒ 处理器层按自己的键空间回答）。
func (o *ownerFS) TrueSize(rel string) (int64, bool) {
	r, ok := capacity.TrueUsageOf(o.FS)
	if !ok {
		return 0, false
	}
	src, err := o.key(rel)
	if err != nil {
		return 0, false
	}
	return r.TrueSize(src)
}

func (o *ownerFS) IsLocalVolume() bool {
	lv, ok := o.FS.(syncpkg.LocalVolume)
	return ok && lv.IsLocalVolume()
}

func (o *ownerFS) WithStagingQuota(q syncpkg.StagingQuotaTracker) {
	if c, ok := o.FS.(syncpkg.StagingQuotaCapable); ok {
		c.WithStagingQuota(q)
	}
}

func (o *ownerFS) ExemptStagingQuota() bool {
	ex, ok := o.FS.(syncpkg.StagingQuotaExempt)
	return ok && ex.ExemptStagingQuota()
}

// ownerFacingBackend 把「调用方面」视图装在 `FS()` 上；区域/特权视图经 `UnsealedSource` 可取回。
type ownerFacingBackend struct {
	registry.ExternalBackend
	fs syncpkg.FS
}

// FS 返回调用方面视图（owner 映射；装配后只读）。
func (b *ownerFacingBackend) FS() syncpkg.FS { return b.fs }

// UnsealedSource 返回**区域相对视图**（封装处理器键空间）——装配层需要「同后端原始视图」时用它
// （与封印解包同名语义：不返回**调用方**映射视图）。
func (b *ownerFacingBackend) UnsealedSource() syncpkg.FS { return b.ExternalBackend.FS() }

// Ping 转发 HealthProbe 到内层后端（owner 映射视图不改变健康探测语义）。
func (b *ownerFacingBackend) Ping(ctx context.Context) error {
	if hp, ok := b.ExternalBackend.(registry.HealthProbe); ok {
		return hp.Ping(ctx)
	}
	return fmt.Errorf("enclosure: 内层后端未实现 Ping: %w", syncpkg.ErrUnsupported)
}

var _ registry.HealthProbe = (*ownerFacingBackend)(nil)

// WrapOwnerFacing 为 owner 限定声明把后端包成「调用方面 owner 映射视图」。
// 非 owner 限定（卷根专有区间）原样返回（零回归）。
func WrapOwnerFacing(be registry.ExternalBackend, d Decl) registry.ExternalBackend {
	if be == nil || !d.OwnerQualified() {
		return be
	}
	return &ownerFacingBackend{ExternalBackend: be, fs: &ownerFS{
		FS: be.FS(), owner: d.Owner, sub: strings.Trim(d.Sub, "/"), vol: d.Vol,
	}}
}

// 编译期能力断言（R21：装饰器必须声明全部可选能力；BlockAccessor 与其余装饰器同口径豁免）。
var (
	_ syncpkg.FS                  = (*ownerFS)(nil)
	_ syncpkg.RangeReader         = (*ownerFS)(nil)
	_ syncpkg.DirectURLProvider   = (*ownerFS)(nil)
	_ syncpkg.WriteIfAbsent       = (*ownerFS)(nil)
	_ syncpkg.ReserveSpace        = (*ownerFS)(nil)
	_ syncpkg.LocalVolume         = (*ownerFS)(nil)
	_ syncpkg.Mover               = (*ownerFS)(nil)
	_ syncpkg.Copier              = (*ownerFS)(nil)
	_ syncpkg.Linker              = (*ownerFS)(nil)
	_ syncpkg.StagingQuotaCapable = (*ownerFS)(nil)
	_ syncpkg.StagingQuotaExempt  = (*ownerFS)(nil)
	_ syncpkg.MetaExtraUpdater    = (*ownerFS)(nil)
	_ syncpkg.StagedPathReuse     = (*ownerFS)(nil)
	_ meta.Provider               = (*ownerFS)(nil)
	_ syncpkg.MetaRegistrar       = (*ownerFS)(nil)
	_ capacity.TrueUsageReporter  = (*ownerFS)(nil)
)

var (
	_ syncpkg.NameLister = (*ownerFS)(nil)

	_ syncpkg.MD5Lister = (*ownerFS)(nil)
)

// 编译期能力断言（门禁 R21）：透明装饰器必须声明全部 `pkg/sync` 可选能力，否则上层
// `fs.(能力)` 断言恒 false ⇒ **静默降级**（批量校验 / 秒传刷新被悄悄跳过）。
var (
	_ syncpkg.BatchVerifier  = (*ownerFS)(nil)
	_ syncpkg.RapidRefresher = (*ownerFS)(nil)
)

// VerifyMany 转发批量校验（透明装饰器必须转发，否则上层 `AssertBatchVerifier` 恒 false）。
//
// **必须做键空间映射**（2026-12-02，与 PrefixFS 同型缺陷）：本层的键语义是调用方视图
// `<owner>/<bucket>/<rel>`，底层是 `<declOwner>/<bucket>/<sub>/<rel>`。裸透传会让底层按
// **缺 sub/owner 映射的 key** 去查 ⇒ 全部 not found ⇒ 上层读成「对象不可见」⇒ 只退避不计
// 失败 ⇒ **永不收敛**。映射失败（键非法/owner 不符/非保留桶）的项按 **Invisible + Reason**
// 逐项标记（fail-closed，不静默成功）。结果里的 `Item.Key` 必须还原成调用方键。
//
// 底层未实现该能力 ⇒ 返回 **nil**：调用方已有「结果长度与请求不符 ⇒ 无法判定 ⇒ 跳过批量校验」
// 的防御分支。**不得**返回「全部 mismatch」——那会被读成需要重传而触发无谓重传。
func (o *ownerFS) VerifyMany(ctx context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	bv, ok := o.FS.(syncpkg.BatchVerifier)
	if !ok {
		return nil
	}
	if len(items) == 0 {
		return bv.VerifyMany(ctx, items)
	}
	mapped := make([]syncpkg.VerifyItem, 0, len(items))
	idx := make([]int, 0, len(items))
	out := make([]syncpkg.VerifyResult, len(items))
	for i, it := range items {
		k, kerr := o.key(it.Key)
		if kerr != nil {
			// 键不可映射（非法/越权）⇒ 该项判不可见，带上原因（不静默、不伪造 mismatch）。
			out[i] = syncpkg.VerifyResult{Item: it, State: syncpkg.VerifyInvisible, Reason: kerr.Error()}
			continue
		}
		it.Key = k
		mapped = append(mapped, it)
		idx = append(idx, i)
	}
	if len(mapped) == 0 {
		return out
	}
	res := bv.VerifyMany(ctx, mapped)
	if len(res) != len(mapped) {
		return nil // 长度不符 ⇒ 调用方按「无法判定」处置
	}
	for j := range res {
		i := idx[j]
		res[j].Item.Key = items[i].Key
		out[i] = res[j]
	}
	return out
}

// RapidRefresh 转发秒传刷新（零传输刷新远端 meta）；底层未实现 ⇒ ErrUnsupported（调用方回落重传）。
//
// 同样必须映射键空间（见 VerifyMany 注释）：裸透传会把刷新打到**不存在**的路径 ⇒ 恒失败。
func (o *ownerFS) RapidRefresh(ctx context.Context, item syncpkg.VerifyItem) (bool, error) {
	rr, ok := o.FS.(syncpkg.RapidRefresher)
	if !ok {
		return false, fmt.Errorf("ownerFS: 底层未实现 RapidRefresh: %w", syncpkg.ErrUnsupported)
	}
	k, kerr := o.key(item.Key)
	if kerr != nil {
		return false, kerr
	}
	item.Key = k
	return rr.RapidRefresh(ctx, item)
}

// ---- 存储审查能力转发（2026-11-11 能力下沉 pkg/sync 后必须转发）----
//
// 为什么必须转发：装饰器不实现这两个接口时，上层 `fs.(StorageInspector)` 断言恒 false ⇒
// **静默降级**（把"底层支持审查"误判为"不支持"）。底层未实现 ⇒ 返回 ErrUnsupported，
// 由调用方按"未实现"处置，而**不是**让断言失败。
// **键空间映射**（与 PrefixFS 同口径）：入参是调用方键（`<owner>/<bucket>/<rel>`）⇒ 进
// `o.key`；返回结构的路径字段是源卷区域键（含 `<sub>`）⇒ 出 `o.strip`。裸透传会让底层按缺
// `<sub>` 的键定位 ⇒ trace 找不到真实容器链（或显示错的路径），把排查引向错方向。
func (o *ownerFS) Trace(ctx context.Context, rel string, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	f, ok := any(o.FS).(syncpkg.StorageInspector)
	if !ok {
		return nil, syncpkg.ErrUnsupported
	}
	src, kerr := o.key(rel)
	if kerr != nil {
		return nil, kerr // fail-closed（越权/非法键按不存在）
	}
	out, err := f.Trace(ctx, src, mode)
	if err != nil {
		return nil, err
	}
	return o.stripTrace(out), nil
}

func (o *ownerFS) Explain(ctx context.Context, realRel string, mode syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	f, ok := any(o.FS).(syncpkg.StorageInspector)
	if !ok {
		return nil, syncpkg.ErrUnsupported
	}
	src, kerr := o.key(realRel)
	if kerr != nil {
		return nil, kerr
	}
	out, err := f.Explain(ctx, src, mode)
	if err != nil {
		return nil, err
	}
	if out != nil {
		out.RealPath = o.strip(out.RealPath)
	}
	return out, nil
}

func (o *ownerFS) TraceTree(ctx context.Context, rel string, depth int, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	f, ok := any(o.FS).(syncpkg.TreeInspector)
	if !ok {
		return nil, syncpkg.ErrUnsupported
	}
	src, kerr := o.key(rel)
	if kerr != nil {
		return nil, kerr
	}
	out, err := f.TraceTree(ctx, src, depth, mode)
	if err != nil {
		return nil, err
	}
	return o.stripTrace(out), nil
}

// stripTrace 把 trace 结果里的区域键字段剥回调用方键空间（递归处理子树）。
func (o *ownerFS) stripTrace(t *syncpkg.PathTrace) *syncpkg.PathTrace {
	if t == nil {
		return nil
	}
	t.Rel = o.strip(t.Rel)
	for i := range t.Containers {
		t.Containers[i].RealPath = o.strip(t.Containers[i].RealPath)
	}
	for i := range t.Children {
		t.Children[i] = *o.stripTrace(&t.Children[i])
	}
	return t
}

// CleanupStaleDirMeta 转发目录 meta 残留清理（2026-11-12 能力下沉 pkg/sync 后必须转发）。
//
// 与审查能力同口径：不转发 ⇒ 上层 `fs.(syncpkg.DirMetaCleaner)` 断言恒 false ⇒ 静默降级。
func (o *ownerFS) CleanupStaleDirMeta(ctx context.Context, container string) (int, error) {
	if c, ok := any(o.FS).(syncpkg.DirMetaCleaner); ok {
		return c.CleanupStaleDirMeta(ctx, container)
	}
	return 0, syncpkg.ErrUnsupported
}

// InvalidateCachedObject 转发缓存失效（R21 透明装饰器契约）：卷层在检测到解密/校验失败时
// 调用它让缓存失效并回源重取；本层不判定内容（只看密文窗口，不知道边界）。
//
// **必须映射键空间**（与 OpenRead/Delete 同源用 `o.key`）：本层键是调用方视图
// `<owner>/<bucket>/<rel>`，缓存条目按源卷键索引 ⇒ 裸透传清不到真实条目。
func (o *ownerFS) InvalidateCachedObject(ctx context.Context, rel string) error {
	ci, ok := any(o.FS).(syncpkg.CacheInvalidator)
	if !ok {
		return nil // 底层无缓存能力 ⇒ no-op（无缓存时无需失效）
	}
	src, kerr := o.key(rel)
	if kerr != nil {
		return kerr // 键不可映射（越权/非法）⇒ fail-closed（不得裸透传到别人区域）
	}
	return ci.InvalidateCachedObject(ctx, src)
}

var (
	_ syncpkg.StorageInspector = (*ownerFS)(nil)
	_ syncpkg.TreeInspector    = (*ownerFS)(nil)
	_ syncpkg.DirMetaCleaner   = (*ownerFS)(nil)
)

// 编译期契约：本装饰器必须支持 `DecoratorCapabilities` 的**全部**共同可选能力
// ⇒ 新增可选能力（加入该聚合接口）会**在此处编译失败**，强制补齐转发。
var (
	_ syncpkg.DecoratorCapabilities = (*ownerFS)(nil)
	_ syncpkg.SourceStatter         = (*ownerFS)(nil)
)

// LookupByChecksum 转发「按内容反查」可选能力（R21/R24）。
// 命中路径由底层按**源卷键空间**返回（含区域前缀 `<owner>/<bucket>/<sub>/...`）⇒ 必须
// `strip` 回调用方键空间（与 `DirectURL` 的 `key` 正向映射成对），否则调用方拿到的路径在
// 自己视图里不存在（按内容反查结果不可用）。底层未实现 ⇒ nil（按「不支持」处理）。
func (f *ownerFS) LookupByChecksum(checksum string) []string {
	cl, ok := f.FS.(syncpkg.ContentLocator)
	if !ok {
		return nil
	}
	paths := cl.LookupByChecksum(checksum)
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, f.strip(p))
	}
	return out
}

// 编译期断言：ownerFS 必须转发「按内容反查」（R21/R24）。
var (
	_ syncpkg.ContentLocator = (*ownerFS)(nil)
)

// OrphanChunks 转发「孤儿审计」可选能力（R21/R24：聚合接口强制，漏转发编译期失败）。
// 只读、无副作用 ⇒ 直接委托；底层未实现 ⇒ ErrUnsupported（调用方按"不支持"处理）。
func (f *ownerFS) OrphanChunks(ctx context.Context) (syncpkg.OrphanReport, error) {
	if a, ok := f.FS.(syncpkg.OrphanAuditor); ok {
		return a.OrphanChunks(ctx)
	}
	return syncpkg.OrphanReport{}, fmt.Errorf("ownerFS: 底层未实现孤儿审计: %w", syncpkg.ErrUnsupported)
}

// 编译期断言：必须转发「孤儿审计」能力（R21/R24）。
var (
	_ syncpkg.OrphanAuditor = (*ownerFS)(nil)
)

// AuditMeta 转发「元数据审计」可选能力（R21/R24：聚合接口强制）。
func (f *ownerFS) AuditMeta(ctx context.Context) (syncpkg.MetaAuditReport, error) {
	if a, ok := f.FS.(syncpkg.MetaAuditor); ok {
		return a.AuditMeta(ctx)
	}
	return syncpkg.MetaAuditReport{}, fmt.Errorf("ownerFS: 底层未实现元数据审计: %w", syncpkg.ErrUnsupported)
}

// 编译期断言：必须转发「元数据审计」能力（R21/R24）。
var (
	_ syncpkg.MetaAuditor = (*ownerFS)(nil)
)

// 编译期断言：本装饰器必须转发「缓存条目失效」（R21/R24：聚合接口强制，漏转发编译期失败）。
var (
	_ syncpkg.CacheInvalidator = (*ownerFS)(nil)
)
