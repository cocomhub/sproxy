// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dav

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path"
	"strings"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/files"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// davMetaFS 是 WebDAV 挂载面的 **sidecar 联动**装饰器（P1 对抗评审修复）。
//
// webdavcore 直接用裸 LocalFS 写 user 桶，覆盖写既不重建也不失效 sidecar：主文件换新
// 内容而 meta 仍描述旧内容 → filesMetaPolicy.VerifyDownload 首次读即失配 → 该文件经
// /download 永久 fail-closed，且幂等重传不自愈。本装饰器在写/删/改名后联动
// filesMetaPolicy 的 sidecar（正确落在 <owner>/meta/ 桶，与上传/转存同一位置）。
type davMetaFS struct {
	syncpkg.FS
	deps    Deps
	owner   string
	root    *storage.Root
	volName string
}

// bucketRel 把 WebDAV 相对路径（相对 user 桶）归一为桶相对键 `user/<rel>`。
func (d *davMetaFS) bucketRel(p string) string {
	clean := strings.TrimPrefix(path.Clean("/"+p), "/")
	if clean == "" || clean == "." {
		return ""
	}
	return "user/" + clean
}

func (d *davMetaFS) logger() *slog.Logger {
	return slogutil.Default(d.deps.Logger)
}

// SourceStat 转发「非合成 Stat」（R21/R24）：本层不改写 Stat，等价转发。
func (d *davMetaFS) SourceStat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	if ss, ok := d.FS.(syncpkg.SourceStatter); ok {
		return ss.SourceStat(ctx, p)
	}
	return d.Stat(ctx, p)
}

// Stat 在内层结果上补**内容校验和**（有 sidecar 时），让 `getetag` 成为强 ETag。
//
// 为什么必须覆盖（2026-12-04 真机 E2E 抓到，2026-12-28 补写：DAV 覆盖写已改为刷新 mtime）：
// 上游 `findETag` 回退到 `mtime+size`，mtime 时间粒度/同刻写入仍可能碰撞；强 ETag 用内容
// 校验和（来自 sidecar，每次写入都会重建），与内容严格同源。
func (d *davMetaFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	e, err := d.FS.Stat(ctx, p)
	if err != nil || e == nil || e.IsDir || d.deps.MetaChecksum == nil {
		return e, err
	}
	sum, cerr := d.deps.MetaChecksum(ctx, d.root, d.bucketRel(p))
	if cerr != nil || sum == "" {
		return e, nil // 无 sidecar/读失败 ⇒ 沿用上游启发式（不猜、不阻断）
	}
	cp := *e // 不原地改（内层可能返回共享条目）
	cp.Checksum = sum
	return &cp, nil
}

// Inner 透明暴露（使 Innermost/ApplyStagingQuota 能下探到最内层原始卷能力）。
func (d *davMetaFS) Inner() syncpkg.FS { return d.FS }

// WithStagingQuota 转发到内层（P1：外层不转发会让 ApplyStagingQuota 静默不包 gate）。
func (d *davMetaFS) WithStagingQuota(q syncpkg.StagingQuotaTracker) {
	if sc, ok := d.FS.(syncpkg.StagingQuotaCapable); ok {
		sc.WithStagingQuota(q)
	}
}

// writeMeta 为已落盘文件重建 sidecar（best-effort；失败仅告警——读侧退化为不校验/流式）。
func (d *davMetaFS) writeMeta(ctx context.Context, p string) {
	rel := d.bucketRel(p)
	if rel == "" {
		return
	}
	if fi, err := d.Stat(ctx, p); err != nil || fi == nil || fi.IsDir {
		return
	}
	if d.deps.Meta == nil {
		return
	}
	if err := d.deps.Meta.WriteMeta(ctx, d.owner, d.root, rel, nil); err != nil {
		d.logger().Warn("dav: 写 meta sidecar 失败（读侧退化为不校验/流式）", "path", rel, "error", err)
	}
}

// removeMeta 删除对应 sidecar 并**释放 meta 桶配额**（P2：原实现只 root.Remove 不释放，
// 而 WriteMeta 已 Commit → 每次 DAV DELETE/MOVE 永久泄漏 sidecar 字节，磁盘空闲也回 507；
// 与 s3DeleteMetaAfter / write_ops 删除路径对称）。
func (d *davMetaFS) removeMeta(p string) {
	rel := d.bucketRel(p)
	if rel == "" {
		return
	}
	mrel := meta.MetaPath(rel)
	metaSize := int64(0)
	if d.root != nil {
		if e, serr := d.root.Stat(mrel); serr == nil && e != nil {
			metaSize = e.Size()
		}
		if d.deps.Meta != nil {
			d.deps.Meta.SweepMetaTmp(d.root, mrel)
		}
		if rerr := d.root.Remove(mrel); rerr != nil && !os.IsNotExist(rerr) {
			d.logger().Warn("dav: 删除 meta sidecar 失败（配额保留）", "path", mrel, "error", rerr)
			return
		}
	}
	if metaSize > 0 && d.deps.QuotaScopeFor != nil {
		if scope := d.deps.QuotaScopeFor(d.owner, mrel); scope != nil {
			scope.ReleaseUsage(metaSize)
		}
	}
}

func (d *davMetaFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, size, mtime int64) error {
	// **统一写内核**（WriteTarget）：锁（同键空间，防同 rel 并发写错位）+ 显式卷（DAV
	// 的 ?volume= 已解析为 d.volName，默认卷空）+ 原子写 + 双账本 + sidecar 内置 + 台账，
	// 不再自建 davMetaFS 的直写/锁/sidecar 样板。
	// 显式卷（DAV 的 ?volume= 已解析为 d.volName）；空 = 自动路由（默认卷/单卷形态）。
	// 统一写内核（WriteTarget）为主路径；测试/未装配（h.tenants nil，fileService 不可用）
	// 回落内层直写 + sidecar 联动（行为兼容旧 davMetaFS 测试环境）。
	if d.deps.FileService != nil {
		if svc := d.deps.FileService(); svc != nil {
			_, werr := svc.WriteTarget(ctx, files.WriteTargetInput{
				Owner: d.owner, RemotePath: strings.TrimPrefix(d.bucketRel(p), "user/"),
				Volume: d.volName, Verify: false, ClientSize: size, Mtime: mtime,
			}, r)
			if werr != nil {
				return werr
			}
			return nil
		}
	}
	if err := d.FS.WriteFile(ctx, key, p, r, size, mtime); err != nil {
		return err
	}
	d.writeMeta(ctx, p)
	return nil
}

func (d *davMetaFS) Delete(ctx context.Context, p string) error {
	if handled, err := d.deleteViaFileService(ctx, p); handled {
		return err
	}
	if err := d.FS.Delete(ctx, p); err != nil {
		return err
	}
	d.removeMeta(p)
	return nil
}

// deleteViaFileService 对普通文件走统一删除内核（files.Service.DeleteFile）、对目录走
// files.Service.RemoveDir：释放配额/卷池/目录足迹、清理 checksum 台账/标签/事件与 sidecar。
// 旧的裸 FS.Delete 只清 sidecar（主文件与目录配额永不释放）。未装配 FileService/路径空走原路径。
func (d *davMetaFS) deleteViaFileService(ctx context.Context, p string) (bool, error) {
	if d.deps.FileService == nil || d.owner == "" {
		return false, nil
	}
	svc := d.deps.FileService()
	if svc == nil {
		return false, nil
	}
	entry, serr := d.FS.Stat(ctx, p)
	if serr != nil || entry == nil {
		return false, nil
	}
	rel := strings.TrimPrefix(d.bucketRel(p), "user/")
	if rel == "" {
		return false, nil
	}
	if entry.IsDir {
		_, derr := svc.RemoveDir(ctx, d.owner, rel, d.volName, true)
		return true, derr
	}
	if _, derr := svc.DeleteFile(ctx, files.DeleteFileInput{
		Owner: d.owner, RemotePath: rel, ExplicitVol: d.volName,
		SkipChecksumVerify: true, AllowMissing: true,
	}); derr != nil {
		return true, derr
	}
	// DeleteFile 已按 filesMetaPolicy 清理 sidecar（并释放配额）；此处兜底清理
	// （目标已不存在时 removeMeta 为 no-op，不会双放配额）。
	d.removeMeta(p)
	return true, nil
}

// MakeDir 走统一建目录内核（files.Service.MakeDir：目录足迹配额/审计/mkdir 事件）；
// 未装配 FileService（旧测试装配/降级）回落内层 FS.MakeDir。
func (d *davMetaFS) MakeDir(ctx context.Context, p string) error {
	if handled, err := d.makeDirViaFileService(ctx, p); handled {
		return err
	}
	return d.FS.MakeDir(ctx, p)
}

func (d *davMetaFS) makeDirViaFileService(ctx context.Context, p string) (bool, error) {
	if d.deps.FileService == nil || d.owner == "" {
		return false, nil
	}
	svc := d.deps.FileService()
	if svc == nil {
		return false, nil
	}
	rel := strings.TrimPrefix(d.bucketRel(p), "user/")
	if rel == "" {
		return false, nil
	}
	_, err := svc.MakeDir(ctx, d.owner, rel, d.volName)
	return true, err
}

func (d *davMetaFS) Rename(ctx context.Context, from, to string) error {
	if handled, err := d.renameViaFileService(ctx, from, to); handled {
		return err
	}
	if err := d.FS.Rename(ctx, from, to); err != nil {
		return err
	}
	d.relinkAfterMove(ctx, from, to)
	return nil
}

// renameViaFileService 经统一重命名内核（files.Service.RenameFile）：联动 checksum 台账、
// 标签、版本目录、meta sidecar、配额转移与审计/事件（旧实现裸 FS.Rename + 手工搬 sidecar
// 会留下旧路径台账/标签/版本孤儿）。WebDAV MOVE 无 checksum 头 ⇒ SkipChecksumVerify。
func (d *davMetaFS) renameViaFileService(ctx context.Context, from, to string) (bool, error) {
	if d.deps.FileService == nil || d.owner == "" {
		return false, nil
	}
	svc := d.deps.FileService()
	if svc == nil {
		return false, nil
	}
	fromRel := strings.TrimPrefix(d.bucketRel(from), "user/")
	toRel := strings.TrimPrefix(d.bucketRel(to), "user/")
	if fromRel == "" || toRel == "" {
		return false, nil
	}
	_, err := svc.RenameFile(ctx, files.RenameFileInput{
		Owner: d.owner, From: fromRel, To: toRel,
		ExplicitVol: d.volName, SkipChecksumVerify: true,
	})
	return true, err
}

// relinkAfterMove 改名/移动后重链 sidecar：先清目标旧 sidecar（释放其配额 + 防陈旧），
// 再清源并重建目标；目录级操作再整棵迁移子 sidecar 子树（M8：Move 此前未重链 meta）。
func (d *davMetaFS) relinkAfterMove(ctx context.Context, from, to string) {
	d.removeMeta(to)
	d.removeMeta(from)
	d.writeMeta(ctx, to)
	// 目录级 MOVE：子文件 sidecar 在 `meta/<from>/**` 子树，必须整棵迁移——否则新位置
	// 逐分块校验静默失效（读侧退化为不校验）且旧子树成孤儿白占 meta 桶配额。
	d.migrateMetaSubtree(from, to)
}

// relinkTargetAfterCopy 复制/硬链接后只重链**目标** sidecar：源对象仍保留 ⇒ 源 sidecar
// 必须保留（此前 Copy/Link 误用 relinkAfterMove，removeMeta(from) 把源 sidecar 删掉并释放
// 其配额，源文件读侧退化为不校验）。
func (d *davMetaFS) relinkTargetAfterCopy(ctx context.Context, to string) {
	d.removeMeta(to)
	d.writeMeta(ctx, to)
}

// migrateMetaSubtree 目录级 MOVE 时整棵迁移 sidecar 子树：`meta/<from>/**` → `meta/<to>/**`。
// best-effort（单条失败 Warn 并继续——失败只退化为缺/孤 sidecar，读侧不校验）；
// 返回迁移条数（0 = 源无子树，正常）。字节总量不变，无需配额调整。
func (d *davMetaFS) migrateMetaSubtree(from, to string) int {
	if d.root == nil {
		return 0
	}
	srcRel, dstRel := d.bucketRel(from), d.bucketRel(to)
	if srcRel == "" || dstRel == "" {
		return 0
	}
	srcRoot := meta.MetaDirPath(srcRel)
	dstRoot := meta.MetaDirPath(dstRel)
	if srcRoot == dstRoot {
		return 0
	}
	done := 0
	var walk func(dir string)
	walk = func(dir string) {
		entries, err := d.root.ReadDir(dir)
		if err != nil {
			return // 源子树不存在（该目录下无 sidecar）→ 正常跳过
		}
		for _, e := range entries {
			child := dir + "/" + e.Name()
			if e.IsDir() {
				walk(child)
				continue
			}
			if d.migrateMetaEntry(child, srcRoot, dstRoot) {
				done++
			}
		}
	}
	walk(srcRoot)
	return done
}

// migrateMetaEntry 迁移单条 sidecar（目标父目录先建；失败 Warn 并返回 false）。
func (d *davMetaFS) migrateMetaEntry(child, srcRoot, dstRoot string) bool {
	dst := dstRoot + strings.TrimPrefix(child, srcRoot)
	if merr := d.root.MkdirAll(path.Dir(dst), 0o755); merr != nil {
		d.logger().Warn("dav: sidecar 目标目录建立失败（新位置读侧不校验）", "dir", path.Dir(dst), "error", merr)
		return false
	}
	if rerr := d.root.Rename(child, dst); rerr != nil {
		d.logger().Warn("dav: sidecar 子树迁移失败（新位置读侧不校验）", "from", child, "to", dst, "error", rerr)
		return false
	}
	return true
}

// ---- 可选能力转发（M8，第 7 轮 MAJOR）：透明装饰器契约 ----
//
// 此前 davMetaFS 只转发 7 个基础方法 + Inner/WithStagingQuota：消费方对
// `meta.Provider`/`Mover`/`Copier`/`Linker`/`WriteIfAbsent`/`RangeReader`/`DirectURL`
// 的断言虽为真（类型断言命中本层）却语义落空（方法被嵌入 FS 直通 → meta 不重链；
// 或根本未实现 → 断言恒 false 静默降级）。逐一显式实现：写面能力**带 meta 重链**，
// 读/元信息能力透传内层（未实现返回 ErrUnsupported，与其余装饰器同口径）。

// WriteIfAbsent 唯一写（内层未实现 → ErrUnsupported，调用方回落）。
func (d *davMetaFS) WriteIfAbsent(ctx context.Context, p string, r io.Reader, size, mtime int64) (bool, error) {
	written, err := syncpkg.WriteIfAbsentVia(ctx, d.FS, p, r, size, mtime)
	if err != nil || !written {
		return written, err
	}
	d.writeMeta(ctx, p) // 写面同步重链 sidecar（与 http 上传/DAV PUT 一致）
	return true, nil
}

// WriteFromStagedPath 复用调用方暂存路径写入 + 重建 sidecar（写面能力带 meta 重链）。
func (d *davMetaFS) WriteFromStagedPath(ctx context.Context, p, stagedPath string, size, mtime int64) error {
	if err := syncpkg.WriteFromStagedPathVia(ctx, d.FS, p, stagedPath, size, mtime); err != nil {
		return err
	}
	d.writeMeta(ctx, p)
	return nil
}

// Move 同卷移动 + meta 重链（内层未实现 → ErrUnsupported）。
func (d *davMetaFS) Move(ctx context.Context, from, to string) error {
	if handled, err := d.renameViaFileService(ctx, from, to); handled {
		return err
	}
	if err := syncpkg.MoveVia(ctx, d.FS, from, to); err != nil {
		return err
	}
	d.relinkAfterMove(ctx, from, to)
	return nil
}

// Copy 同卷复制 + 目标 meta 重建（内层未实现 → ErrUnsupported）。
func (d *davMetaFS) Copy(ctx context.Context, from, to string) error {
	if err := syncpkg.CopyVia(ctx, d.FS, from, to); err != nil {
		return err
	}
	d.relinkTargetAfterCopy(ctx, to)
	return nil
}

// Link 硬链接 + 目标 meta 重建（内层未实现 → ErrUnsupported）。
func (d *davMetaFS) Link(ctx context.Context, from, to string) error {
	if err := syncpkg.LinkVia(ctx, d.FS, from, to); err != nil {
		return err
	}
	d.relinkTargetAfterCopy(ctx, to)
	return nil
}

// ReserveSpace 透传卷容量预检（内层未实现 → ErrUnsupported，调用方跳过卷配额）。
func (d *davMetaFS) ReserveSpace(ctx context.Context, relPath string, size int64) error {
	return syncpkg.ReserveSpaceVia(ctx, d.FS, relPath, size)
}

// IsLocalVolume 转发本地性自述（未实现 = 外部卷，与全仓「未实现默认外部」一致）。

func (d *davMetaFS) IsLocalVolume() bool {
	return syncpkg.IsLocalVolumeVia(d.FS)
}

// ExemptStagingQuota 转发 staging 豁免自述（未实现 = 不豁免，默认强制 gate）。
func (d *davMetaFS) ExemptStagingQuota() bool {
	ex, ok := d.FS.(syncpkg.StagingQuotaExempt)
	return ok && ex.ExemptStagingQuota()
}

// OpenRangeRead 透传定点读（内层未实现 → ErrUnsupported，调用方整块回退）。

func (d *davMetaFS) OpenRangeRead(ctx context.Context, p string, offset, size int64) (io.ReadCloser, error) {
	return syncpkg.OpenRangeReadVia(ctx, d.FS, p, offset, size)
}

// DirectURL 透传直链（内层未实现 → ErrUnsupported，调用方回落服务端转发）。
//
// 封印优先：目标路径落在封装卷占用的源区间时**必须抑制直链**——302 直链意味着客户端
// 直连源存储，与「封装后源目录禁止直连」冲突（会读到密文/原始存储形态）。此处按封印规则
// 显式拒绝（返回 ok=false，不报错：抑制是正常策略非故障）。

func (d *davMetaFS) DirectURL(ctx context.Context, relPath string) (string, bool, error) {
	// **封印路径必须抑制直链**（绕过本层会让调用方直接读底层明文/密文对象）。
	if d.root != nil {
		if rule := d.root.SealAt(d.bucketRel(relPath)); rule != nil {
			return "", false, nil
		}
	}
	return syncpkg.DirectURLVia(ctx, d.FS, relPath)
}

// UpdateMetaExtra 转发旁路 Extra 更新能力（R21 透明装饰器契约）。
// RegisterMeta 转发 presign 直传 meta 登记（DAV 包装层不改变内容坐标）。

func (d *davMetaFS) RegisterMeta(ctx context.Context, rel string, size int64, sha256 string, mtime int64, extra map[string]any) error {
	// 内层通常是 PrefixFS("user/")：rel 是用户相对键，PrefixFS 会映射到桶键
	// user/<rel>。此前先 bucketRel 再委托 ⇒ user/user/<rel> 双前缀。
	return syncpkg.RegisterMetaVia(ctx, d.FS, rel, size, sha256, mtime, extra)
}

func (d *davMetaFS) UpdateMetaExtra(ctx context.Context, rel string, extra map[string]any) error {
	return syncpkg.UpdateMetaExtraVia(ctx, d.FS, rel, extra)
}

// 编译期能力断言（R21；须位于 var 块内——门禁按行首 `_ <Cap> = (*Type)(nil)` 匹配）。
var (
	_ syncpkg.MetaExtraUpdater = (*davMetaFS)(nil)
	_ syncpkg.MetaRegistrar    = (*davMetaFS)(nil)
)

// FileMeta 透传 sidecar 读取（内层未实现 → ErrUnsupported；本装饰器只做**写面重链**，
// 读面证据由底层可信卷提供）。

func (d *davMetaFS) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	return syncpkg.FileMetaVia(ctx, d.FS, rel)
}

// ChecksumAndSize 转发可选能力（R21）。

func (d *davMetaFS) ChecksumAndSize(ctx context.Context, rel string) (string, int64, error) {
	return syncpkg.ChecksumAndSizeVia(ctx, d.FS, rel)
}

// ---- 能力平权断言（R21）----
var (
	_ syncpkg.FS                  = (*davMetaFS)(nil)
	_ syncpkg.WriteIfAbsent       = (*davMetaFS)(nil)
	_ syncpkg.ReserveSpace        = (*davMetaFS)(nil)
	_ syncpkg.LocalVolume         = (*davMetaFS)(nil)
	_ syncpkg.Mover               = (*davMetaFS)(nil)
	_ syncpkg.Copier              = (*davMetaFS)(nil)
	_ syncpkg.Linker              = (*davMetaFS)(nil)
	_ syncpkg.RangeReader         = (*davMetaFS)(nil)
	_ syncpkg.DirectURLProvider   = (*davMetaFS)(nil)
	_ syncpkg.StagingQuotaCapable = (*davMetaFS)(nil)
	_ syncpkg.StagingQuotaExempt  = (*davMetaFS)(nil)
	_ syncpkg.StagedPathReuse     = (*davMetaFS)(nil)
	_ meta.Provider               = (*davMetaFS)(nil)
	// BlockAccessor 有意豁免（与其余装饰器同口径：需 Capability 探测语义）。
)

// ListDirNames 转发轻量列举（未实现时回落 ListDir）：装配期只按名字分类时避免外部卷
// 逐条补精确 size（见 sync.NameLister）。

func (d *davMetaFS) ListDirNames(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return syncpkg.ListDirNamesVia(ctx, d.FS, p, nil)
}

// ListDirWithMD5 转发带摘要列举（未实现时回落 ListDir）：与 ListDirNames 同理，
// 装饰器漏转发 ⇒ 消费方退回昂贵路径（baidupcs 逐文件 meta，实测 41.8s vs 0.44s）。

func (d *davMetaFS) ListDirWithMD5(ctx context.Context, path string) ([]syncpkg.Entry, error) {
	return syncpkg.ListDirWithMD5Via(ctx, d.FS, path, nil)
}

// _ 能力断言：漏转发会让上层静默降级。
var (
	_ syncpkg.NameLister = (*davMetaFS)(nil)

	_ syncpkg.MD5Lister = (*davMetaFS)(nil)
)

// 编译期能力断言（门禁 R21）：透明装饰器必须声明全部 `pkg/sync` 可选能力，否则上层
// `fs.(能力)` 断言恒 false ⇒ **静默降级**（批量校验 / 秒传刷新被悄悄跳过）。
var (
	_ syncpkg.BatchVerifier  = (*davMetaFS)(nil)
	_ syncpkg.RapidRefresher = (*davMetaFS)(nil)
)

// VerifyMany 转发批量校验（透明装饰器必须转发，否则上层 `AssertBatchVerifier` 恒 false）。
//
// 底层未实现该能力 ⇒ 返回 **nil**：调用方（secretdata.verifyBatchAndRepair）已有「结果长度
// 与请求不符 ⇒ 无法判定 ⇒ 跳过批量校验」的防御分支，且 Put 内部本就逐块即时复核 ⇒ 零回归。
// **不得**返回「全部 mismatch」——那会被读成需要重传而触发无谓重传。

func (d *davMetaFS) VerifyMany(ctx context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	return syncpkg.VerifyManyVia(ctx, d.FS, items)
}

// RapidRefresh 转发秒传刷新（零传输刷新远端 meta）；底层未实现 ⇒ ErrUnsupported（调用方回落重传）。

func (d *davMetaFS) RapidRefresh(ctx context.Context, item syncpkg.VerifyItem) (bool, error) {
	return syncpkg.RapidRefreshVia(ctx, d.FS, item)
}

// ---- 存储审查能力转发（2026-11-11 能力下沉 pkg/sync 后必须转发）----
//
// 为什么必须转发：装饰器不实现这两个接口时，上层 `fs.(StorageInspector)` 断言恒 false ⇒
// **静默降级**（把"底层支持审查"误判为"不支持"）。底层未实现 ⇒ 返回 ErrUnsupported，
// 由调用方按"未实现"处置，而**不是**让断言失败。

func (d *davMetaFS) Trace(ctx context.Context, rel string, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	return syncpkg.TraceVia(ctx, d.FS, rel, mode)
}

func (d *davMetaFS) Explain(ctx context.Context, realRel string, mode syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	return syncpkg.ExplainVia(ctx, d.FS, realRel, mode)
}

func (d *davMetaFS) TraceTree(ctx context.Context, rel string, depth int, mode syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	return syncpkg.TraceTreeVia(ctx, d.FS, rel, depth, mode)
}

// CleanupStaleDirMeta 转发目录 meta 残留清理（2026-11-12 能力下沉 pkg/sync 后必须转发）。
//
// 与审查能力同口径：不转发 ⇒ 上层 `fs.(syncpkg.DirMetaCleaner)` 断言恒 false ⇒ 静默降级。

func (d *davMetaFS) CleanupStaleDirMeta(ctx context.Context, container string) (int, error) {
	return syncpkg.CleanupStaleDirMetaVia(ctx, d.FS, container)
}

// InvalidateCachedObject 转发缓存失效（R21 透明装饰器契约）：卷层在检测到解密/校验失败时
// 调用它让缓存失效并回源重取；本层不判定内容（只看密文窗口，不知道边界）。

func (d *davMetaFS) InvalidateCachedObject(ctx context.Context, rel string) error {
	return syncpkg.InvalidateCachedObjectVia(ctx, d.FS, rel)
}

var (
	_ syncpkg.StorageInspector = (*davMetaFS)(nil)
	_ syncpkg.TreeInspector    = (*davMetaFS)(nil)
	_ syncpkg.DirMetaCleaner   = (*davMetaFS)(nil)
)

// 编译期契约：本装饰器必须支持 `DecoratorCapabilities` 的**全部**共同可选能力
// ⇒ 新增可选能力（加入该聚合接口）会**在此处编译失败**，强制补齐转发。
var (
	_ syncpkg.DecoratorCapabilities = (*davMetaFS)(nil)
	_ syncpkg.SourceStatter         = (*davMetaFS)(nil)
)

// LookupByChecksum 转发「按内容反查」可选能力（R21/R24：透明装饰器必须转发，否则装配链上断言恒失败 ⇒ 功能静默不可用 ✗）。

func (d *davMetaFS) LookupByChecksum(checksum string) []string {
	return syncpkg.LookupByChecksumVia(d.FS, checksum)
}

// 编译期断言：davMetaFS 必须转发「按内容反查」（R21/R24，漏转发会静默降级）。
var (
	_ syncpkg.ContentLocator = (*davMetaFS)(nil)
)

// OrphanChunks 转发「孤儿审计」可选能力（R21/R24：聚合接口强制，漏转发编译期失败）。
// 只读、无副作用 ⇒ 直接委托；底层未实现 ⇒ ErrUnsupported（调用方按"不支持"处理）。

func (d *davMetaFS) OrphanChunks(ctx context.Context) (syncpkg.OrphanReport, error) {
	return syncpkg.OrphanChunksVia(ctx, d.FS)
}

// 编译期断言：必须转发「孤儿审计」能力（R21/R24）。
var (
	_ syncpkg.OrphanAuditor = (*davMetaFS)(nil)
)

// AuditMeta 转发「元数据审计」可选能力（R21/R24：聚合接口强制）。

func (d *davMetaFS) AuditMeta(ctx context.Context) (syncpkg.MetaAuditReport, error) {
	return syncpkg.AuditMetaVia(ctx, d.FS)
}

// 编译期断言：必须转发「元数据审计」能力（R21/R24）。
var (
	_ syncpkg.MetaAuditor = (*davMetaFS)(nil)
)

// 编译期断言：本装饰器必须转发「缓存条目失效」（R21/R24：聚合接口强制，漏转发编译期失败）。
var (
	_ syncpkg.CacheInvalidator = (*davMetaFS)(nil)
)
