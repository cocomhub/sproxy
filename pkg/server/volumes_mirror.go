// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volumes_mirror.go 实现 P0 跨卷复制/镜像（roadmap §3.3）：
//   - POST /api/volumes/copy?from_volume&to_volume&filename：跨卷复制（保留源，与 move 相对）。
//   - volumes[].mirror_to 定时镜像策略：把源卷 user 桶内容周期复制到目标卷（源保留，
//     幂等覆盖一致副本），由 mirror_interval 周期 goroutine 驱动（与 versionGCLoop 同构）。
//
// copy 语义（对齐 move 的原子语义，仅「删源」改为「保留源」）：
//   - from/to 都须在 owner 卷视图内（否则 403）；源在 from 卷（否则 404）；目标唯一性——
//     视图内其它卷已有同 rel → 409；目标卷同 rel 已存在且 checksum 一致 → 200 幂等成功
//     （不重复占配额）；不一致 → 409（copy 不覆盖用户已有内容——镜像 pass 例外，见下）；
//   - from==to → no-op 成功（幂等）；
//   - 跨卷 = to 侧双 reserve（owner 全局 + 目标卷池）→ 流式复制（crossVolumeCopy，
//     O_EXCL 临时 + fsync + 原子 rename）→ 双 commit（to）→ **源保留**（不删源、from 侧
//     账本不动）——与 move 唯一差异；
//   - 并发/幂等：同 rel 复制与上传/move 共用 uploadingFiles 锁（同文件并发 copy 恰一
//     成功，其余 409）。
//
// 镜像 pass（volumeMirrorPass / mirrorVolume）语义：
//   - 仅本地卷→本地卷（外部卷经 MirrorTarget() 过滤）；
//   - 逐 owner（listTenantIDs 扫描默认卷根）逐文件（listVolumeUserFiles 递归源卷 user 桶）：
//     owner 在目标卷视图（ACL）内才镜像；目标同 rel 已存在且 checksum 一致 → 跳过
//     （幂等）；不一致 → 覆盖为目标内容（镜像收敛语义——与 copy API 的 409 不同，镜像的
//     目标是「目标卷是源卷的副本」，差异即收敛）；配额不足 → 跳过该文件（尽力而为）；
//   - 每文件持 uploadingFiles 锁（与 move 同键），失败不阻断其它文件；
//   - 审计 volume_mirror（每轮一次汇总）与 volume_copy（每文件一次）。
//
// 周期调度：mirrorVolumeLoop 按 cfg.MirrorInterval tick（>0 时 RegisterRoutes 启动；
// Close() 关 mirrorStop），与 credentialRotationLoop / versionGCLoop 同构。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/externalsource"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"
)

// mirrorCopyResponse 是 POST /api/volumes/copy 的响应体。
type mirrorCopyResponse struct {
	Success    bool   `json:"success"`
	Message    string `json:"message"`
	Checksum   string `json:"checksum,omitempty"`
	Size       int64  `json:"size,omitempty"`
	Idempotent bool   `json:"idempotent,omitempty"`
}

// copyVolumeHandler 处理 POST /api/volumes/copy?from_volume&to_volume&filename[&to&force]。
//
// 两种形态：
//   - **经典跨卷同 rel**（无 `to`、无 force、两侧都是本地卷）：走既有本地跨卷核心
//     `copyFileBetweenVolumes`（双预留 + 流式 + 原子 rename，行为零改动）；
//   - **通用复制**（CLI `cp`：目标路径可不同 / force / 任一侧为外部卷）：交 `files.Service.CopyFile`
//     或直调卷的 blob 直拷能力（同卷 + 外部卷 + 卷支持时**不重新加解密**）。
func (h *Handlers) copyVolumeHandler(w http.ResponseWriter, r *http.Request) {
	filename := r.URL.Query().Get("filename")
	fromVol := r.URL.Query().Get("from_volume")
	toVol := r.URL.Query().Get("to_volume")
	to := r.URL.Query().Get("to")
	if to == "" {
		to = filename
	}
	force := r.URL.Query().Get("force") == "true"
	if filename == "" {
		sendJSONResponse(w, UploadResponse{Success: false, Message: "from_volume、to_volume、filename 均不能为空"}, http.StatusBadRequest)
		return
	}
	remotePath, err := pathguard.ValidateFilePath(filename)
	if err != nil {
		sendJSONResponse(w, UploadResponse{Success: false, Message: errMsgInvalidFilename}, http.StatusBadRequest)
		return
	}
	if h.volSet == nil {
		sendJSONResponse(w, UploadResponse{Success: false, Message: "卷功能未装配，无法跨卷复制"}, http.StatusBadRequest)
		return
	}
	owner := normalizeOwner(ownerFromRequest(r))

	// 卷可省略（CLI `cp a.txt b.txt` 的契约）：源卷 = 文件实际所在卷，由**单一实现**
	// volume.Router.Locate 解析；目标卷默认同源卷。此前强制两端必填 ⇒ 默认上下文
	// （未 cd 到卷）下同卷复制必然失败「源卷与源路径不能为空」。
	if fromVol == "" {
		loc, ok := h.locateOwnerFile(owner, "user/"+remotePath)
		if !ok {
			sendJSONResponse(w, UploadResponse{Success: false, Message: "文件不存在"}, http.StatusNotFound)
			return
		}
		fromVol = loc.VolumeName
	}
	if toVol == "" {
		toVol = fromVol
	}
	if fromVol == "" || toVol == "" {
		// 无卷语义的旧装配（locateOwnerFile 不携带卷名）：保持原有 400，不静默猜。
		sendJSONResponse(w, UploadResponse{Success: false, Message: "from_volume、to_volume、filename 均不能为空"}, http.StatusBadRequest)
		return
	}

	// ACL 视图（AD-6/§8）：from/to 都必须在 owner 视图内，否则 403（不泄卷存在性）。
	if !h.volumeAllowedFor(owner, fromVol) || !h.volumeAllowedFor(owner, toVol) {
		sendJSONResponse(w, UploadResponse{Success: false, Message: msgVolumeNotAllowed}, http.StatusForbidden)
		return
	}

	// 通用形态（目标路径不同 / force / 任一侧外部卷）→ 域侧统一复制。
	if to != filename || force || h.isExternalVolumeName(owner, fromVol) || h.isExternalVolumeName(owner, toVol) {
		h.copyViaService(w, r, owner, remotePath, to, fromVol, toVol, force)
		return
	}
	status, resp := h.copyFileBetweenVolumes(r.Context(), owner, remotePath, fromVol, toVol, false)
	sendJSONResponse(w, resp, status)
}

// copyFileBetweenVolumes 是跨卷单文件复制的原子核心（copy API 与镜像 pass 共用）。
// 与 moveFileBetweenVolumes 对齐：锁 + 源校验 + 目标查重 + 双预留 + 流式复制 + fsync +
// 原子 rename + 双 commit；**不删源**（与 move 唯一差异）。targetOverwrite 控制目标同 rel
// 已存在且内容不一致时的行为：false（copy API）→ 409；true（镜像收敛）→ 覆盖为目标内容。
//
// ctx 是审计/日志上下文（copy API 传请求 ctx；镜像 pass 传 context.Background()）。
// 返回 (HTTP 状态码, 响应体)。
func (h *Handlers) copyFileBetweenVolumes(ctx context.Context, owner, remotePath, fromVol, toVol string, targetOverwrite bool) (int, mirrorCopyResponse) {
	okResp := func(msg string) (int, mirrorCopyResponse) {
		return http.StatusOK, mirrorCopyResponse{Success: true, Message: msg}
	}
	errResp := func(status int, msg string) (int, mirrorCopyResponse) {
		return status, mirrorCopyResponse{Success: false, Message: msg}
	}

	tnt := h.tenantFor(owner)
	if tnt == nil || tnt.Root() == nil {
		return errResp(http.StatusBadRequest, errMsgInvalidPath)
	}
	rel, ok := tnt.UserRel(remotePath)
	if !ok {
		return errResp(http.StatusBadRequest, errMsgInvalidPath)
	}

	// 并发同文件防护：同 owner+rel 复制/移动/上传共用 uploadingFiles 锁池（与 move 同键），
	// 串行化并发 copy / copy×move / copy×upload；后到者 409。
	upKey := owner + "\x00" + rel
	if _, loaded := h.uploadingFiles.LoadOrStore(upKey, uploadingLockMove); loaded {
		return errResp(http.StatusConflict, "文件正在移动/上传中")
	}
	defer h.uploadingFiles.Delete(upKey)

	// 源存在性（锁内判定）。fromTnt 取 from 卷上 owner 租户（写盘 root）。
	fromTnt := h.volumeTenant(fromVol, owner)
	if fromTnt == nil || fromTnt.Root() == nil {
		return errResp(http.StatusBadRequest, errMsgInvalidPath)
	}
	fromRoot := fromTnt.Root()
	srcInfo, status, resp, ok := statCopySource(ctx, h, remotePath, fromVol, fromRoot, rel)
	if !ok {
		return status, resp
	}

	// 同卷 copy：源已在目标卷（rel 不变即目标位置就是源自身）→ 无操作成功（幂等）。
	if fromVol == toVol {
		h.RecordAudit(ctx, AuditEvent{
			Action: "volume_copy", ObjectType: "file", Object: remotePath,
			Result: AuditResultSuccess, Detail: "已在目标卷（同卷 no-op）",
		})
		return okResp("文件已在目标卷，无需复制")
	}

	// 目标卷租户与容量池（写盘 root）。
	toTnt := h.volumeTenant(toVol, owner)
	if toTnt == nil || toTnt.Root() == nil {
		return errResp(http.StatusBadRequest, errMsgInvalidPath)
	}
	toPool := h.volSet.PoolFor(owner, toVol)

	cvc := &copyVolumeCtx{
		ctx: ctx, owner: owner, remotePath: remotePath, rel: rel,
		fromRoot: fromRoot, fromVol: fromVol, toVol: toVol, toTnt: toTnt,
	}

	// 目标同 rel 已存在：checksum 一致 → 幂等成功；不一致 → targetOverwrite → 覆盖；否则 409。
	if st, respBody, handled := h.checkCopyTarget(cvc, targetOverwrite); handled {
		return st, respBody
	}

	// AD-7 双账本 to 侧先 reserve（owner 全局 → 目标卷池，防中间超限）；失败回滚已预留。
	size := copySourceSize(fromRoot, rel, srcInfo)
	scope := h.quotaScopeFor(owner, rel)
	scopeRes, poolRes, status, msg, ok := reserveCopyQuota(ctx, scope, toPool, size, h.quotaWaitTimeout)
	if !ok {
		return errResp(status, msg)
	}

	// 覆盖写（镜像收敛）用 Adjust 差分：复制前 stat 目标旧大小 prev，复制后 Commit(prev,written)。
	// 必须在复制前取值——复制后目标已存在且尺寸=written，stat 会误判 prev==written 使差分恒为 0。
	prev := statCopyPrev(toTnt, rel)

	// 流式复制到 to 卷（临时 + fsync + 原子 rename）；失败回滚双预留，源不动。
	written, copyErr := crossVolumeCopy(ctx, fromRoot, toTnt.Root(), rel, rel)
	if copyErr != nil {
		releaseCopyReserve(scopeRes, poolRes)
		h.RecordAudit(ctx, AuditEvent{
			Action: "volume_copy", ObjectType: "file", Object: remotePath,
			Result: AuditResultError, Detail: "复制到目标卷失败",
		})
		h.logger.Error("copy: 复制到目标卷失败", "file_name", remotePath, "from", fromVol, "to", toVol, "error", copyErr)
		return errResp(http.StatusInternalServerError, "复制文件失败")
	}
	// 纵深防御（TOCTOU 闭合）：复制字节数须与 stat 源尺寸一致——不一致即源被并发改写。
	// fail-closed：删目标 + 双 Release 回滚，源不动。
	if written != size {
		_ = toTnt.Root().Remove(rel)
		releaseCopyReserve(scopeRes, poolRes)
		h.RecordAudit(ctx, AuditEvent{
			Action: "volume_copy", ObjectType: "file", Object: remotePath,
			Result: AuditResultError, Detail: "复制字节与源尺寸不一致（源被并发改写），已回滚",
		})
		h.logger.Error("copy: 复制字节与源尺寸不一致，已回滚", "file_name", remotePath,
			"from", fromVol, "to", toVol, "size", size, "written", written)
		return errResp(http.StatusInternalServerError, "复制文件失败")
	}

	// 双 commit（to 侧预留对账为实际占用 written）+ checksum 台账 + 审计 + 响应。
	return h.commitCopyResult(cvc, scope, toPool, scopeRes, poolRes, prev, written)
}

// statCopySource 在锁内校验源文件：存在性 / 非目录 / stat 错误映射为响应。
// 返回 (srcInfo, status, resp, ok)；ok=false 时已命中最终响应（调用方直接返回）。
func statCopySource(ctx context.Context, h *Handlers, remotePath, fromVol string, fromRoot *storage.Root, rel string) (os.FileInfo, int, mirrorCopyResponse, bool) {
	srcInfo, statErr := fromRoot.Stat(rel)
	if os.IsNotExist(statErr) {
		h.RecordAudit(ctx, AuditEvent{
			Action: "volume_copy", ObjectType: "file", Object: remotePath,
			Result: AuditResultError, Detail: "源文件不存在",
		})
		return nil, http.StatusNotFound, mirrorCopyResponse{Success: false, Message: "文件不存在"}, false
	} else if statErr != nil {
		h.logger.Error("copy: stat 源文件失败", "file_name", remotePath, "volume", fromVol, "error", statErr)
		return nil, http.StatusInternalServerError, mirrorCopyResponse{Success: false, Message: "访问源文件失败"}, false
	}
	if srcInfo.IsDir() {
		return nil, http.StatusBadRequest, mirrorCopyResponse{Success: false, Message: "不能复制目录（仅支持文件）"}, false
	}
	return srcInfo, 0, mirrorCopyResponse{}, true
}

// srcInfoCapacity 返回源文件大小（复制配额与 TOCTOU 校验用）。
func srcInfoCapacity(srcInfo os.FileInfo) int64 { return srcInfo.Size() }

// copySourceSize 返回复制用**源尺寸**：加密源卷的 Stat 是密文长度，而 `crossVolumeCopy` 经解密
// 流复制、返回明文字节数 ⇒ 以**用户可见长度**为准（无 root 或读取失败时回落 Stat 尺寸）。
func copySourceSize(fromRoot *storage.Root, rel string, srcInfo os.FileInfo) int64 {
	if fromRoot != nil {
		if ls, lerr := rootfs.UserVisibleSize(fromRoot, rel); lerr == nil {
			return ls
		}
	}
	return srcInfoCapacity(srcInfo)
}

// copyVolumeCtx 是跨卷复制（copy API / 镜像 pass）内部步骤共享的上下文：源卷根 + 目标卷租户 +
// 相对路径 + 请求端点（审计/日志），供 checkCopyTarget / commitCopyResult 复用。
type copyVolumeCtx struct {
	//nolint:containedctx // S8242 已评估：单次跨卷复制作用域共享 ctx（复制 API/镜像 pass），非请求侧驻留——与下行 NOSONAR 双抑制
	ctx        context.Context // NOSONAR: S8242 — 单次跨卷复制的作用域共享 ctx（复制 API / 镜像 pass），非请求侧驻留
	owner      string
	remotePath string
	rel        string
	fromRoot   *storage.Root
	fromVol    string
	toVol      string
	toTnt      *storage.Tenant
}

// checkCopyTarget 处理目标同 rel 已存在的情形：checksum 一致 → 幂等成功（不重复占配额）；
// 不一致 → targetOverwrite（镜像收敛）→ 继续走流式复制覆盖；否则 409（copy API 不覆盖
// 用户内容）。返回 handled=true 表示已产出最终响应（调用方直接返回）。
func (h *Handlers) checkCopyTarget(cvc *copyVolumeCtx, targetOverwrite bool) (int, mirrorCopyResponse, bool) {
	if exists, eerr := h.localVolumeFileExists(cvc.toVol, cvc.owner, cvc.rel); eerr != nil {
		h.logger.Error("copy: 探测目标卷失败", "file_name", cvc.remotePath, "to", cvc.toVol, "error", eerr)
		return http.StatusInternalServerError, mirrorCopyResponse{Success: false, Message: "探测目标卷失败"}, true
	} else if exists {
		srcCS, cerr := FileChecksumRoot(cvc.fromRoot, cvc.rel)
		if cerr != nil {
			h.logger.Error("copy: 计算源 checksum 失败", "file_name", cvc.remotePath, "error", cerr)
			return http.StatusInternalServerError, mirrorCopyResponse{Success: false, Message: "计算源文件校验和失败"}, true
		}
		dstCS, derr := FileChecksumRoot(cvc.toTnt.Root(), cvc.rel)
		if derr != nil {
			h.logger.Error("copy: 计算目标 checksum 失败", "file_name", cvc.remotePath, "error", derr)
			return http.StatusInternalServerError, mirrorCopyResponse{Success: false, Message: "计算目标文件校验和失败"}, true
		}
		if srcCS == dstCS {
			h.RecordAudit(cvc.ctx, AuditEvent{
				Action: "volume_copy", ObjectType: "file", Object: cvc.remotePath,
				Result: AuditResultSuccess, Detail: "目标已存在且 checksum 一致（幂等）",
			})
			// P1-8 修复：幂等命中时也确保目标有 meta（存量副本可能缺 sidecar）。
			h.writeCopyMeta(cvc)
			return http.StatusOK, mirrorCopyResponse{Success: true, Message: "目标已存在且内容一致，无需复制", Checksum: srcCS, Idempotent: true}, true
		}
		if !targetOverwrite {
			h.RecordAudit(cvc.ctx, AuditEvent{
				Action: "volume_copy", ObjectType: "file", Object: cvc.remotePath,
				Result: AuditResultDenied, Detail: "目标已存在且内容不同（copy API 不覆盖）",
			})
			return http.StatusConflict, mirrorCopyResponse{Success: false, Message: "目标卷已存在同名文件且内容不同（如需覆盖请先删除目标或使用镜像策略）"}, true
		}
		// 镜像收敛：目标内容不同 → 覆盖（走下方流式复制，原子替换）。
	}
	return 0, mirrorCopyResponse{}, false
}

// reserveCopyQuota 对 to 侧做双预留（owner 全局 Scope → 目标卷池，防中间超限）；
// 任一失败回滚已预留并返回 (status, msg, false)。
// timeout 是排队等待上限（<=0 ⇒ quota.DefaultWaitTimeout 30s）；调用方透传测试注入的短值，
// 生产恒 0 语义不变（「配额故意打满断言 507/跳过」的用例不白等 30s）。
func reserveCopyQuota(ctx context.Context, scope *quota.Scope, toPool *quota.Pool, size int64, timeout time.Duration) (*quota.Reservation, *quota.Reservation, int, string, bool) {
	if timeout <= 0 {
		timeout = quota.DefaultWaitTimeout
	}
	var scopeRes, poolRes *quota.Reservation
	if scope != nil {
		rr, rerr := scope.WaitReserve(ctx, size, timeout)
		if rerr != nil {
			return nil, nil, http.StatusInsufficientStorage, msgStorageQuotaExceeded, false
		}
		scopeRes = rr
	}
	if toPool != nil {
		rr, rerr := toPool.WaitReserve(ctx, size, timeout)
		if rerr != nil {
			if scopeRes != nil {
				scopeRes.Release()
			}
			return nil, nil, http.StatusInsufficientStorage, msgStorageQuotaExceeded, false
		}
		poolRes = rr
	}
	return scopeRes, poolRes, 0, "", true
}

// releaseCopyReserve 回滚双预留（复制失败 / TOCTOU 不一致时；nil 空操作）。
func releaseCopyReserve(scopeRes, poolRes *quota.Reservation) {
	if scopeRes != nil {
		scopeRes.Release()
	}
	if poolRes != nil {
		poolRes.Release()
	}
}

// statCopyPrev 捕获目标旧大小（覆盖写 Adjust 差分用；目标不存在/是目录 → 0）。
// 必须在复制前调用——复制后目标已存在且尺寸=written，stat 会误判 prev==written
// 使 Adjust 差分恒为 0（副本不入账，双计语义丢失）。
func statCopyPrev(toTnt *storage.Tenant, rel string) int64 {
	prev := int64(0)
	if st, serr := toTnt.Root().Stat(rel); serr == nil && !st.IsDir() {
		prev = st.Size()
	}
	return prev
}

// commitCopyResult 复制成功后的收尾：双 commit（to 侧预留对账为实际占用 written；
// 覆盖写用 Adjust 差分收敛）+ checksum 台账 + 补算实际写入哈希 + 审计 + 成功响应。
// 源保留：from 侧账本不动（与 move 的差异——move 删源后 from 侧 ReleaseUsage/
// ReleaseCommitted）。
func (h *Handlers) commitCopyResult(cvc *copyVolumeCtx, scope *quota.Scope, toPool *quota.Pool, scopeRes, poolRes *quota.Reservation, prev, written int64) (int, mirrorCopyResponse) {
	if scopeRes != nil {
		if prev > 0 {
			scope.Adjust(prev, written)
			scopeRes.Release()
		} else {
			scopeRes.Commit(written)
		}
	}
	if poolRes != nil {
		if prev > 0 {
			toPool.Adjust(prev, written)
			poolRes.Release()
		} else {
			poolRes.Commit(written)
		}
	}

	// 计算实际写入 checksum（流式复制未计哈希——补算，幂等/校验用）。
	srcCS, cerr := FileChecksumRoot(cvc.fromRoot, cvc.rel)
	if cerr != nil {
		srcCS = ""
	}
	// checksum 台账：目标卷副本也登记（与上传一致，供后续幂等/删除校验复用）。
	// 必须在实测 srcCS 算出**之后**写入——此前用 serverChecksumOf（恒空串）占位，
	// 使 attachChecksum/writeChunkSuccess 命中空 checksum 提前返回、X-File-Checksum 为空
	// （客户端整文件校验降级；P2 对抗评审）。
	if srcCS != "" {
		if cs := h.checksumStoreFor(cvc.owner); cs != nil {
			ledgerSetVolume(cs, cvc.toVol, cvc.rel, srcCS)
		}
	}
	h.RecordAudit(cvc.ctx, AuditEvent{
		Action: "volume_copy", ObjectType: "file", Object: cvc.remotePath,
		Result: AuditResultSuccess, Detail: "from=" + cvc.fromVol + " to=" + cvc.toVol,
	})
	h.logger.Info("跨卷复制成功", "file_name", cvc.remotePath, "from", cvc.fromVol, "to", cvc.toVol)
	// P1-8 修复：跨卷副本在目标卷重建 meta sidecar（与 move 的 moveMetaAfterVolumeMove
	// 对称）——否则镜像/复制产物无完整性证据、下载零校验。失败 Warn 兜底（读侧不校验）。
	h.writeCopyMeta(cvc)
	return http.StatusOK, mirrorCopyResponse{Success: true, Message: fmt.Sprintf("文件已复制: %s (%s → %s)", cvc.remotePath, cvc.fromVol, cvc.toVol), Checksum: srcCS, Size: written}
}

// writeCopyMeta 在跨卷复制目标卷重建 meta sidecar（best-effort：失败仅 Warn——读路径
// 读侧不校验，不阻断复制）。目标为本地卷；tenant/rel 由 copyVolumeCtx 提供。
func (h *Handlers) writeCopyMeta(cvc *copyVolumeCtx) {
	if cvc.toTnt == nil || cvc.toTnt.Root() == nil {
		return
	}
	if mErr := (filesMetaPolicy{h: h}).WriteMeta(cvc.ctx, cvc.owner, cvc.toTnt.Root(), cvc.rel, nil); mErr != nil {
		h.logger.Warn("跨卷复制目标 meta 落盘失败（读侧将不校验）",
			"file_name", cvc.remotePath, "to", cvc.toVol, "error", mErr)
	}
}

// mirrorVolumeStats 是单次 mirrorVolume 的统计结果。
type mirrorVolumeStats struct {
	copied      int   // 实际复制的文件数（含覆盖）
	skipped     int   // 幂等跳过（目标已一致）的文件数
	bytesCopied int64 // 复制字节合计
}

// mirrorVolume 把 srcVol user 桶内容镜像到 dstVol（源保留）。逐 owner（默认卷根扫描）逐
// 文件：owner 在 dst 卷视图内才镜像；目标一致 → 跳过；不一致 → 覆盖（镜像收敛）；
// 配额不足/复制失败 → 跳过（尽力而为，不阻断其它文件）。返回统计。
func (h *Handlers) mirrorVolume(srcVol, dstVol string) (mirrorVolumeStats, error) {
	var stats mirrorVolumeStats
	if h.volSet == nil || srcVol == dstVol {
		return stats, nil
	}
	srcTnt := h.volumeTenant(srcVol, anonymousOwner)
	if srcTnt == nil {
		return stats, nil
	}
	for _, owner := range mirrorOwnerSet(h) {
		// owner 在 dst 卷视图内才镜像（ACL 过滤，AD-6：无权卷不泄不写）。
		if !h.volumeAllowedFor(owner, dstVol) {
			continue
		}
		files, lerr := h.listVolumeUserFiles(srcVol, owner)
		if lerr != nil {
			h.logger.Warn("mirror: 列出源卷文件失败", "volume", srcVol, "owner", owner, "error", lerr)
			continue
		}
		h.mirrorOwnerFileSet(srcVol, dstVol, owner, files, &stats)
	}
	return stats, nil
}

// mirrorOwnerSet 返回需要镜像的 owner 集合（默认卷根扫描 + 至少含 anonymous）。
func mirrorOwnerSet(h *Handlers) []string {
	// 逐 owner（磁盘扫描默认卷根——与云任务恢复同源；镜像以默认卷可见租户为准）。
	owners := h.listTenantIDs()
	if len(owners) == 0 {
		// 至少处理 anonymous（未认证默认租户，可能未出现在磁盘扫描——直接补一次）。
		owners = []string{anonymousOwner}
	}
	if !slices.Contains(owners, anonymousOwner) {
		owners = append(owners, anonymousOwner)
	}
	return owners
}

// mirrorOwnerFileSet 把单个 owner 在 srcVol 卷的全部文件复制到 dstVol（逐文件调用
// copyFileBetweenVolumes，targetOverwrite=true 镜像收敛），并把结果记入 stats。
func (h *Handlers) mirrorOwnerFileSet(srcVol, dstVol, owner string, files []rebalanceFileEntry, stats *mirrorVolumeStats) {
	for _, f := range files {
		status, resp := h.copyFileBetweenVolumes(context.Background(), owner, f.relName, srcVol, dstVol, true)
		switch {
		case status == http.StatusOK && resp.Idempotent:
			stats.skipped++
		case status == http.StatusOK:
			stats.copied++
			stats.bytesCopied += resp.Size
		default:
			// 尽力而为：目标冲突（已处理为覆盖）、配额不足 507、并发 409、源被并发删 404
			// 均跳过该文件继续。
			h.logger.Info("mirror: 跳过单文件", "file", f.relName, "owner", owner, "status", status, "message", resp.Message)
			stats.skipped++
		}
	}
}

// volumeMirrorPass 执行一轮全部镜像策略（volumes[].mirror_to 非空且本地卷）。每源卷调
// mirrorVolume 一次，失败/空策略跳过；返回总复制文件数与错误（最后一个错误，尽力而为）。
func (h *Handlers) volumeMirrorPass() (mirrorVolumeStats, error) {
	if h.volSet == nil {
		return mirrorVolumeStats{}, nil
	}
	var total mirrorVolumeStats
	var lastErr error
	for _, v := range h.volSet.All() {
		for _, dst := range v.MirrorTargets() {
			if dst == "" {
				continue
			}
			// 目标卷必须存在且本地（目标为外部卷不支持——装配/校验已保证目标存在，
			// 外部目标在 mirrorVolume 内经 volumeTenant 返回 nil → 跳过）。
			st, err := h.mirrorVolume(v.Name, dst)
			total.copied += st.copied
			total.skipped += st.skipped
			total.bytesCopied += st.bytesCopied
			if err != nil {
				lastErr = err
			}
		}
	}
	h.RecordAudit(context.Background(), AuditEvent{
		Action: "volume_mirror", ObjectType: "volume", Object: "mirror pass",
		Result: AuditResultSuccess, Detail: fmt.Sprintf("copied=%d bytes=%d", total.copied, total.bytesCopied),
	})
	return total, lastErr
}

// hasMirrorStrategy 判断是否任一装配卷配置了镜像目标（volumes[].mirror_to 非空且本地卷）。
// RegisterRoutes 用它决定是否启动 mirror goroutine（与 mirror_interval > 0 双条件）。
func (h *Handlers) hasMirrorStrategy() bool {
	if h.volSet == nil {
		return false
	}
	for _, v := range h.volSet.All() {
		if len(v.MirrorTargets()) > 0 {
			return true
		}
	}
	return false
}

// mirrorVolumeLoop 按 cfg.MirrorInterval 周期执行卷镜像 pass（mirror_interval > 0 时由
// RegisterRoutes 启动；Close() 关 mirrorStop）。与 credentialRotationLoop / versionGCLoop
// 同构（ticker + stop channel + WaitGroup）。
func (h *Handlers) mirrorVolumeLoop(stop <-chan struct{}) {
	ticker := time.NewTicker(h.cfgPtr.Load().MirrorInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			stats, err := h.volumeMirrorPass()
			if err != nil {
				h.logger.Error("镜像 pass 失败", "error", err)
				continue
			}
			if stats.copied > 0 {
				h.logger.Info("镜像 pass 完成", "copied", stats.copied, "bytes", stats.bytesCopied, "skipped", stats.skipped)
			}
		}
	}
}

// mirrorStats 别名（供测试/未来 API 复用统计类型）。
var _ = errors.Is
var _ = quota.ErrStorageFull
var _ = storage.AnonymousOwner
var _ = volume.AllowedVolumes
var _ = sort.SliceStable
var _ = filepath.Join

// isExternalVolumeName 判定指定 owner 视图内的卷是否外部卷（无本地 *storage.Root）。
func (h *Handlers) isExternalVolumeName(owner, name string) bool {
	if h.volSet == nil || name == "" {
		return false
	}
	if _, ok := h.volSet.ByNameFor(owner, name); !ok {
		return false
	}
	// 无本地根（外部/封装卷）⇒ 不走路径式镜像。
	return !h.volSet.HasLocalRootFor(owner, name)
}

// copyViaService 走 files.Service.CopyFile（通用复制：目标路径可不同 / force / 含外部卷）。
func (h *Handlers) copyViaService(w http.ResponseWriter, r *http.Request, owner, from, to, fromVol, toVol string, force bool) {
	svc := h.fileServiceLocked()
	if svc == nil {
		sendJSONResponse(w, UploadResponse{Success: false, Message: "文件服务未装配"}, http.StatusBadRequest)
		return
	}
	// 策略（同卷 blob 直拷 / 写内核）与**配额双账本预留**都在域侧统一判定，装配层只提供
	// 外部卷只读源与接缝（避免配额口径在装配层分叉）。
	// 情形：域侧读源 → 统一写内核写目标（跨卷必然重加密；源为外部卷时装配层给只读源）。
	var src files.DownloadSource
	if h.isExternalVolumeName(owner, fromVol) {
		src = h.externalReadSource(r.Context(), owner, fromVol, from)
	}
	res, err := svc.CopyFile(r.Context(), files.CopyFileInput{
		Owner: owner, From: from, To: to, FromVol: fromVol, ToVol: toVol, Force: force, Src: src,
	})
	if err != nil {
		if he, ok := errors.AsType[*files.HTTPError](err); ok {
			sendJSONResponse(w, mirrorCopyResponse{Success: false, Message: he.Message}, he.Status)
			return
		}
		sendJSONResponse(w, mirrorCopyResponse{Success: false, Message: err.Error()}, http.StatusInternalServerError)
		return
	}
	sendJSONResponse(w, mirrorCopyResponse{Success: true, Message: fmt.Sprintf("复制完成: %s → %s", res.From, res.To),
		Checksum: res.Checksum, Size: res.Size}, http.StatusOK)
}

// externalReadSource 为一个外部卷对象构造服务端只读源（解密转发 + meta 校验口径）。
// 未授权/未装配/对象不存在 → nil（调用方按 404/回落处理）。
func (h *Handlers) externalReadSource(ctx context.Context, owner, volName, remotePath string) files.DownloadSource {
	if h.volSet == nil {
		return nil
	}
	be := h.volSet.ExternalFor(owner, volName)
	if be == nil {
		return nil
	}
	v, ok := h.volSet.ByNameFor(owner, volName)
	if !ok || !v.Authorize(owner) {
		return nil
	}
	raw := be.FS()
	if raw == nil {
		return nil
	}
	fsys := trusted.Guard(trusted.Wrap(raw, h.trustedWrapOpts()))
	// 键解析**与全仓其它外部卷操作同源**（externalVolumeKey）：统一 `ResolveUserLocation +
	// FSPath`（恒 `<owner>/user/<rel>`），无卷类型分支。此前这里直接用 `ResolveUserLocation`
	// 而部分路径（下载/删除/列举/转存）曾对嵌套封装卷用 owner-less 键 ⇒ 两套口径并存时
	// 只读源 key 错位 → 跨卷 move/copy 从封装卷搬出恒 404「源文件不存在」（F2/§8.1 实测）；
	// 键空间统一（阶段 2 迁移①）后两条链恒等值。
	key, ok := externalVolumeKey(v, owner, remotePath)
	if !ok {
		return nil
	}
	e, serr := fsys.Stat(ctx, key)
	if serr != nil || e == nil || e.IsDir {
		return nil
	}
	return externalsource.NewExternalSource(fsys, key, e, h.verifySkipped())
}
