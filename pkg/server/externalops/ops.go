// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// Service 是**外部卷对象操作**面（Delete/Probe/Stat/Copy/Mkdir/RemoveDir/Rename/Meta*）。
//
// 为什么独立成包：这些操作统一走 `VolSet.VolumeView(ViewUser)`（Guard+Wrap 装饰链）+
// owner 授权 + 键空间换算（`<owner>/user/<rel>`），是一套自洽的**远端对象语义**（约 550 行）；
// 与「本地文件读写编排」只在装配处汇合。只需 5 个能力。
type Service struct{ d Deps }

// ExternalDelete 经装配层**同一可信链**删除外部卷对象：
// `Guard(Wrap(CapacityFS(raw)))` 的 Delete 完成「删主文件 + 联动删 sidecar + 释放卷级计数」。
//
// 不经回收站、不做 quarantine（远端后端无原子 rename）；`expectedChecksum` 非空时与 sidecar
// **记录**的整文件 SHA-256 交叉比对（不重算——远端整文件回读不可接受）。
func (o Service) ExternalDelete(ctx context.Context, owner, volName, remotePath, expectedChecksum string) (bool, error) {
	if o.set() == nil {
		return false, nil
	}
	fsys, ok := o.externalFS(owner, volName) // Guard(Wrap(be.FS()))；be.FS() 已含 CapacityFS
	if !ok {
		return false, nil
	}
	v, ok := o.set().ByNameFor(owner, volName)
	if !ok || !v.Authorize(owner) {
		return false, nil // 未授权 → 不命中（404，不泄卷存在性）
	}
	key, ok := VolumeKey(v, owner, remotePath)
	if !ok {
		return false, nil
	}
	e, serr := fsys.Stat(ctx, key)
	if serr != nil || e == nil || e.IsDir {
		return false, nil // 不存在/不可 stat → 未命中
	}
	if cerr := CrossCheckChecksum(ctx, fsys, key, expectedChecksum); cerr != nil {
		return false, cerr
	}
	if derr := fsys.Delete(ctx, key); derr != nil {
		if errors.Is(derr, storage.ErrSealed) {
			return false, &files.HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接删除"}
		}
		o.log().ErrorContext(ctx, "外部卷删除失败", "volume", volName, "path", remotePath, "error", derr.Error())
		return false, &files.HTTPError{Status: http.StatusInternalServerError, Message: "删除失败"}
	}
	// **用户显式删除的收口**（任务 13 第 2 轮 I2）：本接缝只服务用户可见删除（delete 链路 +
	// 跨卷 move 的删源），与「调用方写失败自清」（pkg/transfer / pkg/cloud 的 `dest.Delete`）
	// 是两种不同的意图——后者必须保留 `awaiting_upload`（补传的唯一本地副本），前者必须把它一并
	// 清掉：否则删除成功后 `Stat` 仍合成出该文件、`OpenRead` 命中本地副本（用户以为删了却仍
	// 可读），补传还会把它回写远端（删除后复活）。`CachedFS.Delete` 本身只清 clean/unverified，
	// 这里按用户意图对同一坐标做 **force purge**（含 awaiting_upload），与 presign 直传后的失效同法。
	o.invalidateObjectFor(owner, volName, key)
	// 配额释放（owner 全局账本 + 委托卷容量池）**不在本层**：域侧 `deleteExternalVolume` 在
	// `ExternalDelete` 成功返回后统一调 `releaseExternalDeleteQuota`（删除前实测记账字节，
	// 与写入侧 `settleSize` 同口径）——这是委派池的**唯一**域层释放点。此前本层另有一次
	// `releaseWrapperPoolAfterDelete`，与域侧对同一委托子 Scope 重复归还（F3：底座池少计 ⇒
	// 过度准入），已移除：一次删除只允许一处释放。
	return true, nil
}

// externalVolumeKey 计算外部卷对象操作（Delete/Stat/List/Rename 等）的 FS 键：
// **全部外部卷统一经 `ResolveUserLocation` + `FSPath()` 解析**（恒 `<owner>/user/<rel>`，
// owner 维度隔离）。调用方（上传 / 删除 / 列举 / 转存 / 跨卷 move / 镜像 / du）共用同一
// 映射口径，不存在卷类型分支。
//
// 返回 (key, false) = 路径非法（ResolveUserLocation 失败），调用方按未命中处理。
func VolumeKey(v volume.Volume, owner, remotePath string) (string, bool) {
	loc, kerr := v.ResolveUserLocation(owner, remotePath)
	if kerr != nil {
		return "", false
	}
	return loc.FSPath(), true
}

// ExternalProbe 报告外部卷上 owner 的 remotePath 是否存在（**只探存在性**）。
//
// 为什么不能复用 `ExternalStat`：那个方法的契约是「尽力给元信息」，探测失败也被吞成
// `(-1, "", nil)`（= 不存在）。用它做 AD-4 唯一性查重会把「卷 IO/权限失败」当成
// 「文件不存在」⇒ **放行覆盖写**（fail-open，实测 nightly s3 场景正是如此）。
//
// 本方法语义（fail-closed）：
//   - 卷/后端未装配、未授权、非法路径 ⇒ (false, nil)（不误报冲突，后续路径自会报错）；
//   - 明确不存在 ⇒ (false, nil)；
//   - 探测过程中真出错 ⇒ (false, err)，调用方按 500 处理。
func (o Service) ExternalProbe(ctx context.Context, owner, volName, remotePath string) (bool, error) {
	if o.set() == nil {
		return false, nil
	}
	fsys, ok := o.externalFS(owner, volName)
	if !ok {
		return false, nil
	}
	v, ok := o.set().ByNameFor(owner, volName)
	if !ok || !v.Authorize(owner) {
		return false, nil
	}
	key, ok := VolumeKey(v, owner, remotePath)
	if !ok {
		return false, nil // 非法路径：交由写入路径报 400，此处不误报冲突
	}
	e, serr := fsys.Stat(ctx, key)
	if serr != nil {
		if errors.Is(serr, fs.ErrNotExist) {
			return false, nil
		}
		return false, serr // **真错误**：向上抛，调用方 fail-closed
	}
	if e == nil || e.IsDir {
		return false, nil
	}
	return true, nil
}

// ExternalStat 实现 files.ExternalVolumeOps：外部卷对象元信息（明文 checksum 经 meta.Provider）。
func (o Service) ExternalStat(ctx context.Context, owner, volName, remotePath string) (int64, string, error) {
	if o.set() == nil {
		return -1, "", nil
	}
	fsys, ok := o.externalFS(owner, volName)
	if !ok {
		return -1, "", nil
	}
	v, ok := o.set().ByNameFor(owner, volName)
	if !ok || !v.Authorize(owner) {
		return -1, "", nil
	}
	key, ok := VolumeKey(v, owner, remotePath)
	if !ok {
		return -1, "", &files.HTTPError{Status: http.StatusBadRequest, Message: msgInvalidPath}
	}
	e, serr := fsys.Stat(ctx, key)
	if serr != nil || e == nil || e.IsDir {
		return -1, "", nil
	}
	// P5（2026-11-13）：优先**轻量路径**（只取 checksum）—— 本函数是外部卷 **stat 热路径**，
	// 而完整 `meta` 常驻实测可达 78 MB、解密+解析 ≈584 ms；不可用则 helper 内回退 `FileMeta`。
	cs, _ := ChecksumAndSize(ctx, fsys, key)
	return e.Size, cs, nil
}

// ExternalCopy 实现 files.ExternalVolumeOps：同卷内复制。卷实现 blob 直拷能力（`CopyFile`，
// 见 pkg/volume/secretdata）⇒ 底层 blob 直拷 + 新 meta（**不重新加解密**）；否则
// Supported=false（调用方回落统一写内核）。
func (o Service) ExternalCopy(ctx context.Context, owner, volName, fromRemote, fromRel, toRemote, toRel string, force bool) (files.ExternalCopyResult, error) {
	srcKey, dstKey, fsys, ok := o.ExternalCopyKeys(owner, volName, fromRemote, toRemote)
	if !ok {
		return files.ExternalCopyResult{}, nil // 未装配/非外部卷/未授权/不支持 → 回落写内核
	}
	if err := o.PrepareExternalCopyDest(ctx, fsys, dstKey, force); err != nil {
		return files.ExternalCopyResult{Supported: true}, err
	}
	res := files.ExternalCopyResult{Supported: true}
	// P5（2026-11-13）：同样优先轻量路径（只需 checksum/size，不问分块）。
	res.Checksum, res.Size = ChecksumAndSize(ctx, fsys, srcKey)
	if cerr := o.CopyWithinVolumeFS(ctx, volName, fromRemote, toRemote, fsys, srcKey, dstKey); cerr != nil {
		return res, cerr
	}
	_ = fromRel
	_ = toRel
	return res, nil
}

// externalCopyKeys 解析同卷复制的源/目标键并做能力断言。ok=false 表示「非本接缝可处理」
// （未装配 / 非外部卷 / 未授权 / 该卷类型不支持 blob 直拷）⇒ 调用方回落写内核。
func (o Service) ExternalCopyKeys(owner, volName, fromRemote, toRemote string) (string, string, syncpkg.FS, bool) {
	if o.set() == nil {
		return "", "", nil, false
	}
	be := o.set().ExternalFor(owner, volName)
	if be == nil {
		return "", "", nil, false
	}
	raw := be.FS()
	if raw == nil {
		return "", "", nil, false
	}
	// 能力断言必须**穿透装饰器**（装配层会包 CapacityFS/trusted 等）——否则「卷支持 blob 直拷」
	// 会被判为不支持，静默回落到写内核（重新加密）。
	if _, ok := syncpkg.Innermost(raw).(interface {
		CopyFile(ctx context.Context, from, to string) error
	}); !ok {
		return "", "", nil, false
	}
	v, ok := o.set().ByNameFor(owner, volName)
	if !ok || !v.Authorize(owner) {
		return "", "", nil, false
	}
	srcKey, srcOK := VolumeKey(v, owner, fromRemote)
	dstKey, dstOK := VolumeKey(v, owner, toRemote)
	if !srcOK || !dstOK {
		return "", "", nil, true // 已裁决（路径非法）→ 由调用方映射 400
	}
	fsys, ok := o.externalFS(owner, volName)
	if !ok {
		return "", "", nil, false
	}
	return srcKey, dstKey, fsys, true
}

// prepareExternalCopyDest 目标已存在处理：默认 409（不静默覆盖）；force 时先删（幂等）。
func (o Service) PrepareExternalCopyDest(ctx context.Context, fsys syncpkg.FS, dstKey string, force bool) error {
	if !force {
		if e, derr := fsys.Stat(ctx, dstKey); derr == nil && e != nil {
			return &files.HTTPError{Status: http.StatusConflict, Message: "目标路径已存在"}
		}
		return nil
	}
	if derr := fsys.Delete(ctx, dstKey); derr != nil && !os.IsNotExist(derr) {
		return &files.HTTPError{Status: http.StatusInternalServerError, Message: "删除已存在目标失败"}
	}
	return nil
}

// copyWithinVolumeFS 调（最内层）卷的 CopyFile，并把底层错误映射为领域错误。
func (o Service) CopyWithinVolumeFS(ctx context.Context, volName, fromRemote, toRemote string, fsys syncpkg.FS, srcKey, dstKey string) error {
	// 优先走**装饰后的**视图（CacheFS 已转发 CopyFile 并在成功后失效）⇒ 复制结果对下一次
	// list 立即可见；只有装饰器链未转发该能力时才回落到最内层（行为与既有实现一致）。
	copier, ok := fsys.(interface {
		CopyFile(ctx context.Context, from, to string) error
	})
	if !ok {
		copier, ok = syncpkg.Innermost(fsys).(interface {
			CopyFile(ctx context.Context, from, to string) error
		})
	}
	if !ok {
		return &files.HTTPError{Status: http.StatusNotImplemented, Message: "该卷类型不支持复制"}
	}
	if cerr := copier.CopyFile(ctx, srcKey, dstKey); cerr != nil {
		if errors.Is(cerr, storage.ErrSealed) {
			return &files.HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接复制"}
		}
		o.log().ErrorContext(ctx, "外部卷复制失败", "volume", volName, "from", fromRemote, "to", toRemote, "error", cerr.Error())
		return &files.HTTPError{Status: http.StatusInternalServerError, Message: "复制失败"}
	}
	return nil
}

// ExternalMkdir 实现 files.ExternalVolumeOps：经**同一可信链**在外部卷内创建目录
// （用户可见相对路径 → 卷内键经 ResolveUserLocation 翻译）。幂等：目录已存在由该卷
// `MakeDir` 语义决定（secretdata 的 ensureContainer 幂等）；封印 → 409。
func (o Service) ExternalMkdir(ctx context.Context, owner, volName, dir string) (bool, error) {
	if o.set() == nil {
		return false, nil
	}
	fsys, ok := o.externalFS(owner, volName)
	if !ok {
		return false, nil
	}
	v, ok := o.set().ByNameFor(owner, volName)
	if !ok || !v.Authorize(owner) {
		return false, nil
	}
	loc, kerr := v.ResolveUserLocation(owner, dir)
	if kerr != nil {
		return true, &files.HTTPError{Status: http.StatusBadRequest, Message: msgInvalidPath}
	}
	if e, serr := fsys.Stat(ctx, loc.FSPath()); serr == nil && e != nil && !e.IsDir {
		return true, &files.HTTPError{Status: http.StatusConflict, Message: "目标路径已被同名文件占用"}
	}
	if merr := fsys.MakeDir(ctx, loc.FSPath()); merr != nil {
		if errors.Is(merr, storage.ErrSealed) {
			return true, &files.HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接创建目录"}
		}
		o.log().ErrorContext(ctx, "外部卷创建目录失败", "volume", volName, "dir", dir, "error", merr.Error())
		if files.IsBackendUnreachable(merr) {
			return true, &files.HTTPError{Status: http.StatusBadGateway,
				Message: "外部存储不可达（卷 " + volName + " 连接失败或超时）"}
		}
		return true, &files.HTTPError{Status: http.StatusInternalServerError, Message: "创建目录失败"}
	}
	return true, nil
}

// ExternalRemoveDir 实现 files.ExternalVolumeOps：删除外部卷上的目录（`force=true` 时递归）。
//
// 语义：非外部卷/未授权/未装配 → (false, nil)（调用方零回归）；否则 (true, err)，err 为
// `*files.HTTPError`（400 非法路径/不是目录/未确认、404 不存在、409 封印、500 IO）。
// 递归删先子后父（目录自身最后删）；深度上限防异常后端把键空间挂成环。
func (o Service) ExternalRemoveDir(ctx context.Context, owner, volName, dir string, force bool) (bool, error) {
	if o.set() == nil {
		return false, nil
	}
	fsys, ok := o.externalFS(owner, volName)
	if !ok {
		return false, nil
	}
	v, ok := o.set().ByNameFor(owner, volName)
	if !ok || !v.Authorize(owner) {
		return false, nil
	}
	loc, kerr := v.ResolveUserLocation(owner, dir)
	if kerr != nil {
		return true, &files.HTTPError{Status: http.StatusBadRequest, Message: "无效的目录路径"}
	}
	key := loc.FSPath()
	e, serr := fsys.Stat(ctx, key)
	if serr != nil || e == nil {
		return true, &files.HTTPError{Status: http.StatusNotFound, Message: "目录不存在"}
	}
	if !e.IsDir {
		return true, &files.HTTPError{Status: http.StatusBadRequest, Message: "指定路径不是目录"}
	}
	// 与本地 rmdir 同语义：必须显式 force=true 才删（绝不静默递归删用户内容）。
	if !force {
		return true, &files.HTTPError{Status: http.StatusBadRequest, Message: "请使用 ?force=true 确认删除"}
	}
	if derr := o.DeleteExternalTree(ctx, fsys, key, 0); derr != nil {
		return true, derr
	}
	// **用户显式删目录的收口**（任务 13 第 3 轮）：整棵子树在用户视图已不存在 ⇒ 该**前缀**下
	// 的全部缓存条目（含 `awaiting_upload`）必须强清，否则残留条目仍可被 Stat 合成/OpenRead 命中，
	// 补传还会把已删除的内容回写（删除后复活）。这里用**前缀**语义是正确的：目录子树就是
	// 「同前缀的一组对象」，与单文件删除的对象精确语义互补。
	o.invalidatePathFor(owner, volName, key)
	return true, nil
}

// MaxExternalTreeDepth 是外部卷目录树递归删除的深度上限（防异常后端 / 键空间环）。
const MaxExternalTreeDepth = 64

// deleteExternalTree 递归删除外部卷目录树（先子目录、后文件、最后目录自身）。
// 错误映射与 ExternalDelete 同口径（封印 → 409；其它 IO → 500 + 服务端日志）。
func (o Service) DeleteExternalTree(ctx context.Context, fsys syncpkg.FS, key string, depth int) error {
	if depth > MaxExternalTreeDepth {
		return &files.HTTPError{Status: http.StatusInternalServerError, Message: "目录层级过深，拒绝递归删除"}
	}
	entries, err := fsys.ListDir(ctx, key)
	if err != nil {
		o.log().ErrorContext(ctx, "外部卷列目录失败（递归删）", "path", key, "error", err.Error())
		return &files.HTTPError{Status: http.StatusInternalServerError, Message: "读取目录失败"}
	}
	for _, e := range entries {
		child := path.Join(key, e.Name)
		if e.IsDir {
			if derr := o.DeleteExternalTree(ctx, fsys, child, depth+1); derr != nil {
				return derr
			}
			continue
		}
		if derr := fsys.Delete(ctx, child); derr != nil {
			return o.MapExternalDeleteErr(ctx, child, derr)
		}
	}
	if derr := fsys.Delete(ctx, key); derr != nil {
		return o.MapExternalDeleteErr(ctx, key, derr)
	}
	// secretdata 等「目录不进文件索引」的卷：Delete 对目录键是 no-op ⇒ 需可选能力显式删容器。
	// 能力断言必须**穿透装饰器**（Guard/Wrap/CapacityFS），且 Delete 已先行 ⇒ 封印（ErrSealed）
	// 与容量联动语义不因走最内层而绕过（封印在 Delete 一步已 fail-closed）。
	if rd, ok := syncpkg.Innermost(fsys).(interface {
		RemoveDir(ctx context.Context, path string) error
	}); ok {
		if derr := rd.RemoveDir(ctx, key); derr != nil {
			return o.MapExternalDeleteErr(ctx, key, derr)
		}
	}
	return nil
}

// mapExternalDeleteErr 把外部卷删除错误映射为领域错误（封印 409；其它 500）。
func (o Service) MapExternalDeleteErr(ctx context.Context, key string, err error) error {
	if errors.Is(err, storage.ErrSealed) {
		return &files.HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接删除"}
	}
	o.log().ErrorContext(ctx, "外部卷删除失败", "path", key, "error", err.Error())
	return &files.HTTPError{Status: http.StatusInternalServerError, Message: "删除失败"}
}

// ExternalRename 实现 files.ExternalVolumeOps：经**同一可信链**在外部卷内重命名
// （用户可见相对路径 → 卷内键经 ResolveUserLocation 翻译）。fail-closed：源不存在 → 未命中
// （调用方回落 404）；目标已存在 → 409（不静默覆盖）；checksum 不一致 → 409；封印 → 409。
func (o Service) ExternalRename(ctx context.Context, owner, volName, fromRemote, toRemote, expectedChecksum string) (bool, error) {
	return o.externalRename(ctx, owner, volName, fromRemote, toRemote, expectedChecksum, false)
}

// ExternalRenameForce 是 ExternalRename 的可选 force 版本（force=true 覆盖已存在文件目标）。
func (o Service) ExternalRenameForce(ctx context.Context, owner, volName, fromRemote, toRemote, expectedChecksum string, force bool) (bool, error) {
	return o.externalRename(ctx, owner, volName, fromRemote, toRemote, expectedChecksum, force)
}

func (o Service) externalRename(ctx context.Context, owner, volName, fromRemote, toRemote, expectedChecksum string, force bool) (bool, error) {
	if o.set() == nil {
		return false, nil
	}
	fsys, ok := o.externalFS(owner, volName)
	if !ok {
		return false, nil
	}
	v, ok := o.set().ByNameFor(owner, volName)
	if !ok || !v.Authorize(owner) {
		return false, nil
	}
	srcLoc, srcErr := v.ResolveUserLocation(owner, fromRemote)
	dstLoc, dstErr := v.ResolveUserLocation(owner, toRemote)
	if srcErr != nil || dstErr != nil {
		return false, &files.HTTPError{Status: http.StatusBadRequest, Message: msgInvalidPath}
	}
	srcKey, dstKey := srcLoc.FSPath(), dstLoc.FSPath()
	if e, serr := fsys.Stat(ctx, srcKey); serr != nil || e == nil || e.IsDir {
		return false, nil // 源不存在/不可 stat → 未命中（404 由调用方裁决）
	}
	if perr := o.prepareExternalRenameTarget(ctx, fsys, volName, fromRemote, toRemote, srcKey, dstKey, expectedChecksum, force); perr != nil {
		return true, perr
	}
	return renameExternalChecked(ctx, o, fsys, volName, fromRemote, toRemote, srcKey, dstKey)
}

// prepareExternalRenameTarget 校验目标/checksum；force 时删旧目标，并确保嵌套父目录存在。
func (o Service) prepareExternalRenameTarget(ctx context.Context, fsys syncpkg.FS, volName, fromRemote, toRemote, srcKey, dstKey, expectedChecksum string, force bool) error {
	var dstEntry *syncpkg.Entry
	if e, derr := fsys.Stat(ctx, dstKey); derr == nil && e != nil {
		if !force || e.IsDir {
			return &files.HTTPError{Status: http.StatusConflict, Message: "目标路径已存在"}
		}
		dstEntry = e
	}
	if cerr := CrossCheckChecksum(ctx, fsys, srcKey, expectedChecksum); cerr != nil {
		return cerr
	}
	if dstEntry != nil {
		if derr := fsys.Delete(ctx, dstKey); derr != nil {
			o.log().ErrorContext(ctx, "外部卷 force 重命名删除旧目标失败", "volume", volName,
				"to", toRemote, "error", derr.Error())
			return &files.HTTPError{Status: http.StatusInternalServerError, Message: "重命名失败"}
		}
	}
	if perr := o.ensureExternalDirParent(ctx, fsys, dstKey); perr != nil {
		return o.mapExternalRenameDirErr(ctx, volName, fromRemote, toRemote, perr)
	}
	return nil
}

// ExternalRenameDir 是外部卷**目录**改名的可选接缝（调用方经可选接口断言调用）：
// 源不是目录/非外部卷/未授权/源不存在 → (false, nil) 回落既有文件/本地流程；
// 源是目录 → (true, err)，拒绝目标已存在/目标父路径不可建/封印/卷不支持。
func (o Service) ExternalRenameDir(ctx context.Context, owner, volName, fromRemote, toRemote string) (bool, error) {
	if o.set() == nil {
		return false, nil
	}
	fsys, ok := o.externalFS(owner, volName)
	if !ok {
		return false, nil
	}
	v, ok := o.set().ByNameFor(owner, volName)
	if !ok || !v.Authorize(owner) {
		return false, nil
	}
	srcLoc, srcErr := v.ResolveUserLocation(owner, fromRemote)
	dstLoc, dstErr := v.ResolveUserLocation(owner, toRemote)
	if srcErr != nil || dstErr != nil {
		return true, &files.HTTPError{Status: http.StatusBadRequest, Message: msgInvalidPath}
	}
	srcKey, dstKey := srcLoc.FSPath(), dstLoc.FSPath()
	e, serr := fsys.Stat(ctx, srcKey)
	if serr != nil || e == nil || !e.IsDir {
		return false, nil
	}
	if externalPathInsideSubtree(fromRemote, toRemote) {
		return true, &files.HTTPError{Status: http.StatusBadRequest, Message: "不能将目录移动到自身子目录"}
	}
	if de, derr := fsys.Stat(ctx, dstKey); derr == nil && de != nil {
		return true, &files.HTTPError{Status: http.StatusConflict, Message: "目标路径已存在"}
	}
	if perr := o.ensureExternalDirParent(ctx, fsys, dstKey); perr != nil {
		return true, o.mapExternalRenameDirErr(ctx, volName, fromRemote, toRemote, perr)
	}
	if rerr := fsys.Rename(ctx, srcKey, dstKey); rerr != nil {
		return true, o.mapExternalRenameDirErr(ctx, volName, fromRemote, toRemote, rerr)
	}
	o.invalidatePathFor(owner, volName, srcKey)
	o.invalidatePathFor(owner, volName, dstKey)
	return true, nil
}

// externalPathInsideSubtree 报告目标是否位于源目录自身子树内（必须在建目标父目录前拒绝）。
func externalPathInsideSubtree(fromRemote, toRemote string) bool {
	from := path.Clean("/" + fromRemote)
	to := path.Clean("/" + toRemote)
	if from == "/" || to == from {
		return false
	}
	return len(to) > len(from) && to[:len(from)] == from && to[len(from)] == '/'
}

func (o Service) ensureExternalDirParent(ctx context.Context, fsys syncpkg.FS, dstKey string) error {
	var firstErr error
	_ = syncpkg.EnsureParentDirs(ctx, dstKey, func(c context.Context, dir string) error {
		if e, err := fsys.Stat(c, dir); err == nil && e != nil {
			if e.IsDir {
				return nil
			}
			err = &files.HTTPError{Status: http.StatusConflict, Message: "目标父路径已被同名文件占用"}
			if firstErr == nil {
				firstErr = err
			}
			return err
		}
		if err := fsys.MakeDir(c, dir); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return err
		}
		return nil
	})
	return firstErr
}

func (o Service) mapExternalRenameDirErr(ctx context.Context, volName, fromRemote, toRemote string, err error) *files.HTTPError {
	switch {
	case errors.Is(err, storage.ErrSealed):
		return &files.HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接重命名"}
	case errors.Is(err, syncpkg.ErrUnsupported):
		return &files.HTTPError{Status: http.StatusNotImplemented, Message: "该卷不支持目录重命名"}
	default:
		o.log().ErrorContext(ctx, "外部卷目录重命名失败", "volume", volName,
			"from", fromRemote, "to", toRemote, "error", err.Error())
		return &files.HTTPError{Status: http.StatusInternalServerError, Message: "重命名失败"}
	}
}

// ExternalMeta 实现 files.ExternalVolumeOps：读外部卷对象的 meta.Extra。
//
// 语义：文件不存在 → (nil,false,nil)（调用方 404）；文件存在但卷无 meta 载体/无 extra →
// (空 map,true,nil)（读侧零校验语义）；读取真错误 → 错误（fail-closed）。
func (o Service) ExternalMeta(ctx context.Context, owner, volName, remotePath string) (map[string]any, bool, error) {
	extra, _, _, ok, err := o.ExternalMetaInfo(ctx, owner, volName, remotePath)
	return extra, ok, err
}

// ExternalMetaInfo 实现 files.ExternalMetaInfoReader：在 ExternalMeta 语义上**额外返回**
// 原始文件 mtime/ctime（卷 FS 支持 meta.Provider 时取自 sidecar/加密卷 meta；否则空）。
func (o Service) ExternalMetaInfo(ctx context.Context, owner, volName, remotePath string) (map[string]any, string, string, bool, error) {
	if o.set() == nil {
		return nil, "", "", false, nil
	}
	fsys, ok := o.externalFS(owner, volName)
	if !ok {
		return nil, "", "", false, nil
	}
	v, ok := o.set().ByNameFor(owner, volName)
	if !ok || !v.Authorize(owner) {
		return nil, "", "", false, nil
	}
	key, kok := VolumeKey(v, owner, remotePath)
	if !kok {
		return nil, "", "", true, &files.HTTPError{Status: http.StatusBadRequest, Message: msgInvalidPath}
	}
	e, serr := fsys.Stat(ctx, key)
	if serr != nil || e == nil || e.IsDir {
		return nil, "", "", false, nil // 不存在/不可 stat → 未命中
	}
	pv, pok := fsys.(meta.Provider)
	if !pok {
		return map[string]any{}, "", "", true, nil // 无 meta 载体（裸卷无 trusted 装饰）→ 无 extra
	}
	fm, ferr := pv.FileMeta(ctx, key)
	if ferr != nil {
		if errors.Is(ferr, os.ErrNotExist) {
			return map[string]any{}, "", "", true, nil // sidecar 缺失 = 无 extra
		}
		return nil, "", "", true, ferr
	}
	out := make(map[string]any, len(fm.Extra))
	maps.Copy(out, fm.Extra)
	return out, fm.MTime, fm.CTime, true, nil
}

// ExternalMetaUpdate 实现 files.ExternalVolumeOps：把 extra 合并进外部卷对象的 meta。
//
// 走**同一可信链**（`Guard(Wrap(be.FS()))`）的 `UpdateMetaExtra`（读-校验-合并-写
// sidecar，不重算内容哈希）。无该能力（裸卷无 trusted 装饰）→ `files.ErrMetaUnavailable`
// （fail-closed，不假成功）。
func (o Service) ExternalMetaUpdate(ctx context.Context, owner, volName, remotePath string, extra map[string]any) (bool, error) {
	if o.set() == nil {
		return false, nil
	}
	fsys, ok := o.externalFS(owner, volName)
	if !ok {
		return false, nil
	}
	v, ok := o.set().ByNameFor(owner, volName)
	if !ok || !v.Authorize(owner) {
		return false, nil
	}
	key, kok := VolumeKey(v, owner, remotePath)
	if !kok {
		return true, &files.HTTPError{Status: http.StatusBadRequest, Message: msgInvalidPath}
	}
	e, serr := fsys.Stat(ctx, key)
	if serr != nil || e == nil || e.IsDir {
		return false, nil // 不存在 → 未命中
	}
	updater, uok := syncpkg.AssertMetaExtraUpdater(fsys)
	if !uok {
		return true, files.ErrMetaUnavailable
	}
	if uerr := updater.UpdateMetaExtra(ctx, key, extra); uerr != nil {
		// 能力存在但 sidecar 缺失（无内容基线）与「无能力」对调用方都是 fail-closed；
		// 统一返回 ErrMetaUnavailable（HTTP 503），避免把 trusted 的 sidecar 不存在
		// 误报成 500。已有 sidecar 的真错误仍如实包装。
		if errors.Is(uerr, os.ErrNotExist) {
			return true, files.ErrMetaUnavailable
		}
		return true, fmt.Errorf("外部卷 meta 更新失败: %w", uerr)
	}
	return true, nil
}

// renameExternalChecked 执行一次改名：原地改名优先；底层**明确不支持**（契约哨兵
// `syncpkg.ErrUnsupported`，如 secretdata 文件改 basename）→ 该卷设计口径的等价路径
// 「读源 → 写目标 → 删源」；封印 → 409；其余 → 500（如实失败，不静默半态）。
func renameExternalChecked(ctx context.Context, o Service, fsys syncpkg.FS, volName, fromRemote, toRemote, srcKey, dstKey string) (bool, error) {
	rerr := fsys.Rename(ctx, srcKey, dstKey)
	switch {
	case rerr == nil:
		return true, nil
	case errors.Is(rerr, storage.ErrSealed):
		return true, &files.HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接重命名"}
	case errors.Is(rerr, syncpkg.ErrUnsupported):
		if cerr := CopyThenDelete(ctx, fsys, srcKey, dstKey); cerr != nil {
			o.log().ErrorContext(ctx, "外部卷重命名（拷贝+删源）失败", "volume", volName,
				"from", fromRemote, "to", toRemote, "error", cerr.Error())
			return true, &files.HTTPError{Status: http.StatusInternalServerError, Message: "重命名失败"}
		}
		return true, nil
	default:
		o.log().ErrorContext(ctx, "外部卷重命名失败", "volume", volName,
			"from", fromRemote, "to", toRemote, "error", rerr.Error())
		return true, &files.HTTPError{Status: http.StatusInternalServerError, Message: "重命名失败"}
	}
}

// copyThenDeleteExternal 以「读源 → 写目标 → 删源」实现底层不支持原地改名的外部卷文件改名
// （secretdata 的文件 basename 锚定于加密 meta ⇒ `Rename` 返回 `syncpkg.ErrUnsupported`）。
// 流式拷贝（内存有界，经同一可信链 ⇒ 目标落 sidecar/校验语义与普通写一致）；**写成功后才删源**
// ⇒ 崩溃窗口只会留下双份（fail-safe，不丢数据）。目标已存在由调用方前置 Stat 拒绝（不覆盖）。
func CopyThenDelete(ctx context.Context, fsys syncpkg.FS, srcKey, dstKey string) error {
	e, serr := fsys.Stat(ctx, srcKey)
	if serr != nil {
		return serr
	}
	rc, oerr := fsys.OpenRead(ctx, srcKey)
	if oerr != nil {
		return oerr
	}
	werr := fsys.WriteFile(ctx, syncpkg.LogicalKey{}, dstKey, rc, e.Size, e.MTime)
	_ = rc.Close()
	if werr != nil {
		return werr
	}
	return fsys.Delete(ctx, srcKey)
}

// crossCheckExternalChecksum 用 sidecar **记录**的整文件 SHA-256 交叉比对客户端声明的
// checksum（不重算——远端整文件回读不可接受）。`expectedChecksum` 为空或 sidecar 缺失/不可读
// （无记录值可比）→ 跳过该判据，删除继续；不一致 → `*HTTPError{409}`。
func CrossCheckChecksum(ctx context.Context, fsys syncpkg.FS, key, expectedChecksum string) error {
	if expectedChecksum == "" {
		return nil
	}
	// P5（2026-11-13，第二片）：本判据**只需整文件 checksum** ⇒ 走**轻量路径**
	// （免加载冷结构 meta —— 实测单文件常驻 78 MB、解密+解析 ≈584 ms）。
	// `checksumAndSize` 在「轻量能力不可用/失败/为空」时**回退**完整 `FileMeta`；
	// 若两者皆不可用（无 meta 载体）⇒ 返回空串 ⇒ 与原逻辑一致地**跳过该判据**。
	ck, _ := ChecksumAndSize(ctx, fsys, key)
	if ck == "" || ck == expectedChecksum {
		return nil
	}
	return &files.HTTPError{Status: http.StatusConflict, Message: "文件已变更（校验和不一致），请刷新后重试"}
}

// externalFSFor 返回外部卷的 FS 视图（未装配/无 FS → (nil,false)）。

// checksumAndSize 取「整文件 checksum + 大小」：优先轻量能力（ChecksumProvider），
// 不可用/失败/为空则回退完整 FileMeta（装饰链内层可能未实现该能力 ⇒ 真零回归）。
func ChecksumAndSize(ctx context.Context, fsys syncpkg.FS, key string) (string, int64) {
	if cp, ok := meta.AssertChecksumProvider(fsys); ok {
		if got, sz, cerr := cp.ChecksumAndSize(ctx, key); cerr == nil && got != "" {
			return got, sz
		}
	}
	if pv, ok := fsys.(meta.Provider); ok {
		if fm, ferr := pv.FileMeta(ctx, key); ferr == nil && fm != nil {
			return fm.TotalSHA256, fm.Size
		}
	}
	return "", 0
}

// msgInvalidPath 是「路径不合法」文案（与装配层同值）。
const msgInvalidPath = "路径不合法"
