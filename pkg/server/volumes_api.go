// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volumes_api.go 实现多卷深度 API（任务 6c / 规格 §10、§7 move）：
//   - GET /api/volumes：owner 可见卷列表（ACL per-owner，绝不可全局列卷），usage = 卷容量池 Usage。
//   - POST /api/volumes/move?from_volume&to_volume&filename：跨卷移动同 owner 同 rel。
//   - POST /api/volumes/rebalance?from_volume&to_volume&max_bytes：卷再平衡——把 from 卷
//     user 桶文件（按大小降序）逐文件迁到 to 卷，直到 max_bytes 用尽或无可迁文件。
//
// move 语义（AD-4 唯一 / AD-6 ACL / AD-7 双账本）：
//   - from/to 都须在 owner 卷视图内（否则 403）；源在 from 卷（否则 404）；目标唯一性查重
//     （视图内其它卷（含 to）已有同 rel → 409，防跨卷双份）；from==to 同卷直接无操作成功；
//   - 跨卷 = to 侧双 reserve（owner 全局 + 目标卷池，先 reserve 防中间超限）→ 流式复制到
//     to 卷临时文件 → fsync → 原子 rename → 删源 → 双 commit（to）→ 双 release（from）；
//   - 并发/幂等：同 rel 移动与上传共用 uploadingFiles 锁（同文件并发 move 恰一成功，其余 409）。
//
// rebalance 语义：逐文件复用 move 的原子单文件移动核心（moveFileBetweenVolumes），
//   单文件失败（目标已存在/配额不足/被并发迁走）跳过继续（尽力而为）；同 rel 并发
//   rebalance×move×upload 由 uploadingFiles 锁串行化（恰一成功）。remaining 为迁移后
//   from 卷池 Usage。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/externalsource"

	"github.com/cocomhub/sproxy/internal/iocopy"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/server/asyncjob"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// VolumeStatus 是 GET /api/volumes 中单个卷的描述（仅 owner 允许卷；allowed 恒 true——
// 列表本身只含允许卷，字段保留给客户端/未来扩展）。
type VolumeStatus struct {
	Name     string `json:"name"`
	Type     string `json:"type"`     // 卷类型（"local"/外部类型；前端据 type 派生 category 过滤封装候选）
	Mode     string `json:"mode"`     // 卷 ACL 模式（allow|deny）
	Capacity int64  `json:"capacity"` // 卷容量上限（0 = 不限）
	Usage    int64  `json:"usage"`    // 卷容量池当前已用字节（`usage_known=false` 时是零值占位）
	// UsageKnown 表示 `usage` 是否**有权威来源**（2026-12-04 读面契约）：false ⇒ 没有任何
	// 配额层/容量池/后端 UsageProvider 报出用量 ⇒ UI 必须显示「未知」而不是「已用 0」。
	UsageKnown bool   `json:"usage_known"`
	Allowed    bool   `json:"allowed"` // owner 是否允许使用（列表内恒 true）
	State      string `json:"state"`   // 健康状态：healthy|degraded|unknown（外部卷探针）
}

type volumesListResponse struct {
	Volumes []VolumeStatus `json:"volumes"`
}

// listVolumesHandler 处理 GET /api/volumes。返回 owner 卷视图（AllowedVolumes）内每卷的
// name/mode/capacity/usage/allowed；usage 取该卷容量池 Usage（0 = 池未装配/旧路径）。
// per-owner 安全：以 owner 视图为界，ACL 收紧卷绝不列出（AD-6 可见性）。volSet nil（旧装配
// 路径，无卷语义）返回空列表 200。
func (h *Handlers) listVolumesHandler(w http.ResponseWriter, r *http.Request) {
	owner := normalizeOwner(ownerFromRequest(r))
	if h.volSet == nil {
		sendJSONResponse(w, volumesListResponse{Volumes: []VolumeStatus{}}, http.StatusOK)
		return
	}
	view := externalsource.EgressVisibleView(volume.AllowedVolumes(h.volSet.All(), owner), owner)
	out := make([]VolumeStatus, 0, len(view))
	for _, v := range view {
		usage, usageKnown, state := h.volumeStatusMeta(v, owner)
		out = append(out, VolumeStatus{
			Name:       v.Name,
			Type:       v.Type,
			Mode:       string(v.ACL.Mode),
			Capacity:   volumeDisplayCapacity(h.volSet, v),
			Usage:      usage,
			UsageKnown: usageKnown,
			Allowed:    true,
			State:      state,
		})
	}
	sendJSONResponse(w, volumesListResponse{Volumes: out}, http.StatusOK)
}

// volumeStatusMeta 返回单卷的 usage + 健康状态（列表循环内收敛 gocognit）：
// usage 优先取容量池；外部卷（type != local）优先卷级计数（UsageProvider），状态走探针缓存。
func (h *Handlers) volumeStatusMeta(v volume.Volume, owner string) (int64, bool, string) {
	usage, usageKnown := h.volumeUsage(v) // 单一查询面（配额层 → 容量池 → 后端 UsageProvider；**唯一实现**）
	state := volumeStateHealthy           // 本地卷恒 healthy
	if v.Type != "" && v.Type != volume.TypeLocal {
		if be := h.volSet.External(v.Name); be != nil {
			state = h.externalVolumeState(v.Name, be)
		}
	}
	return usage, usageKnown, state
}

// volumeDisplayCapacity 返回卷的展示容量（B3-I1，2026-10-06）：委托卷 = Pool.MaxBytes()
// （底层池子 Scope 上限，不再恒报「不限」）；本地卷 pool.MaxBytes == v.Capacity 双一致；
// 普通外部卷无独立池（Pool nil）回落 v.Capacity。
func volumeDisplayCapacity(vs *registry.Set, v volume.Volume) int64 {
	if vs == nil {
		return v.Capacity
	}
	if p := vs.Pool(v.Name); p != nil {
		if mb := p.MaxBytes(); mb > 0 {
			return mb
		}
	}
	return v.Capacity
}

// 外部卷健康状态字面量。
const (
	volumeStateHealthy  = "healthy"
	volumeStateDegraded = "degraded"
	volumeStateUnknown  = "unknown"
)

// externalVolumeState 返回外部卷健康状态（探针缓存：30s TTL 内复用上次结果，避免
// 每次列表都拨号探测）。后端未实现 HealthProbe → unknown（不误报 degraded）。
func (h *Handlers) externalVolumeState(name string, be registry.ExternalBackend) string {
	probe, ok := be.(registry.HealthProbe)
	if !ok {
		return volumeStateUnknown
	}
	h.healthMu.Lock()
	e, hit := h.externalHealth[name]
	h.healthMu.Unlock()
	if hit {
		age := time.Since(e.at)
		if age < externalHealthTTL {
			return e.state
		}
		// stale-while-revalidate：过期未超 maxStale ⇒ 立即返回旧状态 + 后台单飞刷新（旧实现持 healthMu 同步探测，慢探针阻塞整个列表）。
		if age < externalHealthStaleTTL {
			h.startHealthProbe(name, probe)
			return e.state
		}
	}
	return h.probeExternalVolume(name, probe)
}

func (h *Handlers) startHealthProbe(name string, probe registry.HealthProbe) {
	h.healthMu.Lock()
	if h.healthRefreshing == nil {
		h.healthRefreshing = make(map[string]bool)
	}
	if h.healthRefreshing[name] {
		h.healthMu.Unlock()
		return
	}
	h.healthRefreshing[name] = true
	h.healthMu.Unlock()
	go func() {
		defer func() {
			h.healthMu.Lock()
			delete(h.healthRefreshing, name)
			h.healthMu.Unlock()
		}()
		_ = h.probeExternalVolume(name, probe)
	}()
}

// probeExternalVolume 执行一次有界探测并写缓存（不在持锁状态下拨号）。
func (h *Handlers) probeExternalVolume(name string, probe registry.HealthProbe) string {
	ctx, cancel := context.WithTimeout(context.Background(), externalProbeTimeout)
	defer cancel()
	state := volumeStateHealthy
	if err := probe.Ping(ctx); err != nil {
		if errors.Is(err, syncpkg.ErrUnsupported) {
			return volumeStateUnknown // 记账包装层转发，内层未实现探针 → 不误报 degraded
		}
		state = volumeStateDegraded
		// 告警引擎挂点（roadmap P1 阈值告警）：卷 degraded 即时告警（nil = 未启用）。
		if h.alertEngine != nil {
			h.alertEngine.OnVolumeDegraded(ctx, name, err.Error())
		}
	} else if h.alertEngine != nil {
		h.alertEngine.OnVolumeRecovered(ctx, name)
	}
	h.healthMu.Lock()
	if h.externalHealth == nil {
		h.externalHealth = make(map[string]externalHealthEntry)
	}
	h.externalHealth[name] = externalHealthEntry{state: state, at: time.Now()}
	h.healthMu.Unlock()
	return state
}

// externalHealthEntry 是外部卷健康状态缓存条目。
// at 是最近探测时刻；state 是结果。
type externalHealthEntry struct {
	state string
	at    time.Time
}

// externalHealthTTL 是健康探测结果缓存有效期（30s，roadmap 3.3 P1 探针周期）。
const externalHealthTTL = 30 * time.Second

// externalProbeTimeout 是单次健康探测超时（拨号/握手有界，防列表挂起）。
const externalProbeTimeout = 5 * time.Second

// externalHealthStaleTTL 是 stale-while-revalidate 的旧值上限（超期同步探测，防无限旧值）。
const externalHealthStaleTTL = 5 * time.Minute

// removeMovedSourceOrDefault 返回 move 删源实现：实例字段（构造时注入）优先，nil → 默认
// storage.Root.Remove。**运行期不可变**——无包级 seam，并发安全（用户裁定 2026-10-07）。
func (h *Handlers) removeMovedSourceOrDefault() func(root *storage.Root, rel string) error {
	if h.removeMovedSource != nil {
		return h.removeMovedSource
	}
	return removeMovedSource
}

// removeMovedSource 是 move 删源的默认实现（storage.Root.Remove）。**非 seam**——
// 测试经 Handlers 实例字段 removeMovedSource（构造时注入）模拟「并发 delete 在 move stat
// 与 Remove 之间已删源」的 IsNotExist 竞态（真实并发时序跨平台不可确定——Windows 上源
// 文件在 move 复制期间被打开，并发 Remove 通常共享冲突失败而非 IsNotExist）。
// 用户裁定 2026-10-07：禁止测试依赖/并发修改包级全局——实例字段运行期不可变。
var removeMovedSource = func(root *storage.Root, rel string) error {
	return root.Remove(rel)
}

// moveVolumeHandler 处理 POST /api/volumes/move（参数与语义见文件头注释）。
func (h *Handlers) moveVolumeHandler(w http.ResponseWriter, r *http.Request) {
	filename := r.URL.Query().Get("filename")
	fromVol := r.URL.Query().Get("from_volume")
	toVol := r.URL.Query().Get("to_volume")
	if filename == "" || fromVol == "" || toVol == "" {
		sendJSONResponse(w, UploadResponse{Success: false, Message: "from_volume、to_volume、filename 均不能为空"}, http.StatusBadRequest)
		return
	}
	remotePath, err := pathguard.ValidateFilePath(filename)
	if err != nil {
		sendJSONResponse(w, UploadResponse{Success: false, Message: errMsgInvalidFilename}, http.StatusBadRequest)
		return
	}
	if h.volSet == nil {
		sendJSONResponse(w, UploadResponse{Success: false, Message: "卷功能未装配，无法跨卷移动"}, http.StatusBadRequest)
		return
	}
	owner := normalizeOwner(ownerFromRequest(r))

	// ACL 视图（AD-6/§8）：from/to 都必须在 owner 视图内，否则 403（不泄卷存在性）。
	if !h.volumeAllowedFor(owner, fromVol) || !h.volumeAllowedFor(owner, toVol) {
		h.auditVolumeMoveIfFailed(r, remotePath, fromVol, toVol, http.StatusForbidden)
		sendJSONResponse(w, UploadResponse{Success: false, Message: msgVolumeNotAllowed}, http.StatusForbidden)
		return
	}

	// 同卷移动 = no-op 成功（幂等）。放在内部分派之前：外部卷也走该判定（不能落到复制路径的
	// 「目标已存在」判据）。语义与本地核心一致。
	if fromVol == toVol {
		h.RecordAudit(r.Context(), AuditEvent{
			Action: "volume_move", ObjectType: "file", Object: remotePath,
			Result: AuditResultSuccess, Detail: "已在目标卷（同卷 no-op）",
		})
		status, resp := moveOKResp("文件已在目标卷，无需移动")
		sendJSONResponse(w, resp, status)
		return
	}

	// **外部/加密卷参与**：本地-root 核心（moveFileBetweenVolumes）依赖写盘 root 与本地原子
	// rename ⇒ 只覆盖本地卷（涉及外部卷的移动此前直接 400 无效的文件路径）。此类组合交域侧：
	// 复制经统一写内核（配额/sidecar/封印与 cp 完全一致）+ 删源经接缝（外部卷硬删）或既有
	// delete 路径（本地卷）。
	if h.moveNeedsDomainPath(fromVol, toVol) {
		status, resp := h.moveFileViaService(r, owner, remotePath, fromVol, toVol)
		h.auditVolumeMoveIfFailed(r, remotePath, fromVol, toVol, status)
		sendJSONResponse(w, resp, status)
		return
	}

	// 单文件移动核心：ACL 校验通过后，由 moveFileBetweenVolumes 完成同 rel 的
	// 锁 + 源校验 + 唯一性查重 + 双预留 + 复制 + 删源 + commit/release。
	// 返回 (状态码, 响应体)。move 与 rebalance 共用同一原子语义（rebalance 逐文件调用）。
	status, resp := h.moveFileBetweenVolumes(r, owner, remotePath, fromVol, toVol)
	h.auditVolumeMoveIfFailed(r, remotePath, fromVol, toVol, status)
	sendJSONResponse(w, resp, status)
}

// auditVolumeMoveIfFailed 为**失败**的跨卷移动补一条审计（成功路径各分派点已各自埋点）。
//
// 设计 §9.1 要求 denied/error 也留痕：此前 ACL 403、源不存在 404、并发 409、容量不足 507
// 等路径**一条审计都没有** ✗ ⇒ 事后无法回答「谁尝试移动过什么」。收敛为**单一补充点**：
// 只在顶层分派后按状态码判定，避免在十几处 early return 各写一次。
func (h *Handlers) auditVolumeMoveIfFailed(r *http.Request, remotePath, fromVol, toVol string, status int) {
	if status == http.StatusOK {
		return // 成功路径由各自分派点埋点（含 detail 里的字节数）
	}
	h.RecordAudit(r.Context(), AuditEvent{
		Action: "volume_move", ObjectType: "file", Object: remotePath, Result: AuditResultError,
		Detail: fmt.Sprintf("%s → %s 失败（HTTP %d）", fromVol, toVol, status),
	})
}

// moveNeedsDomainPath 报告跨卷移动是否必须走域侧组合路径（涉及**非本地卷**）：
// 外部/加密卷没有 `*storage.Root`，本地-root 核心（写盘 root + 本地原子 rename）无法承载。
// 卷名已过 ACL 白名单校验，未知卷不会到达这里。
func (h *Handlers) moveNeedsDomainPath(fromVol, toVol string) bool {
	if h.volSet == nil {
		return false
	}
	// 任一侧为外部/封装卷（无本地根）⇒ 必须走域侧（files.Service）而非路径式实现。
	return !h.volSet.HasLocalRoot(fromVol) || !h.volSet.HasLocalRoot(toVol)
}

// moveFileViaService 经域侧执行跨卷移动（涉及外部/加密卷）。装配层只解析**只读源**：源为
// 外部卷时给 externalReadSource（解密转发 + meta 校验口径），本地卷源交域侧按卷定位。
// 返回 (HTTP 状态码, 响应体)，与 moveFileBetweenVolumes 同形。
func (h *Handlers) moveFileViaService(r *http.Request, owner, remotePath, fromVol, toVol string) (int, UploadResponse) {
	svc := h.fileServiceLocked()
	if svc == nil {
		return moveErrResp(http.StatusBadRequest, "文件服务未装配")
	}
	ctx := r.Context()
	var src files.DownloadSource
	if h.isExternalVolumeName(fromVol) {
		src = h.externalReadSource(ctx, owner, fromVol, remotePath)
	}
	res, err := svc.MoveFile(ctx, files.MoveFileInput{
		Owner: owner, From: remotePath, To: remotePath,
		FromVol: fromVol, ToVol: toVol, Src: src,
	})
	if err != nil {
		if he, ok := errors.AsType[*files.HTTPError](err); ok {
			return moveErrResp(he.Status, he.Message)
		}
		return moveErrResp(http.StatusInternalServerError, err.Error())
	}
	h.RecordAudit(ctx, AuditEvent{
		Action: "volume_move", ObjectType: "file", Object: remotePath, Result: AuditResultSuccess,
		Detail: fmt.Sprintf("%s → %s（%d 字节）", fromVol, toVol, res.Size),
	})
	return moveOKResp(fmt.Sprintf("移动完成: %s → %s", res.From, res.To))
}

// rebalanceVolumeResponse 是 POST /api/volumes/rebalance 的响应体。
type rebalanceVolumeResponse struct {
	Success    bool   `json:"success"`
	Message    string `json:"message"`
	Moved      int    `json:"moved"`
	BytesMoved int64  `json:"bytes_moved"`
	Remaining  int64  `json:"remaining"`
}

// rebalanceVolumeHandler 处理 POST /api/volumes/rebalance?from_volume&to_volume&max_bytes。
// 从 from 卷 user 桶按大小降序列出文件，逐文件复用 move 原子语义迁到 to 卷，直到
// max_bytes 用尽或无可迁文件。单文件失败跳过继续（尽力而为）；同 rel 并发由
// uploadingFiles 锁串行化。from==to → no-op 成功。remaining = 迁移后 from 卷池 Usage。
func (h *Handlers) rebalanceVolumeHandler(w http.ResponseWriter, r *http.Request) {
	fromVol := r.URL.Query().Get("from_volume")
	toVol := r.URL.Query().Get("to_volume")
	if fromVol == "" || toVol == "" {
		sendJSONResponse(w, rebalanceVolumeResponse{Success: false, Message: "from_volume、to_volume 均不能为空"}, http.StatusBadRequest)
		return
	}
	if h.volSet == nil {
		sendJSONResponse(w, rebalanceVolumeResponse{Success: false, Message: "卷功能未装配，无法卷再平衡"}, http.StatusBadRequest)
		return
	}
	owner := normalizeOwner(ownerFromRequest(r))

	// ACL 视图（AD-6/§8）：from/to 都必须在 owner 视图内，否则 403（不泄卷存在性）。
	if !h.volumeAllowedFor(owner, fromVol) || !h.volumeAllowedFor(owner, toVol) {
		sendJSONResponse(w, rebalanceVolumeResponse{Success: false, Message: msgVolumeNotAllowed}, http.StatusForbidden)
		return
	}

	// from==to：无操作成功（幂等）。
	if fromVol == toVol {
		sendJSONResponse(w, rebalanceVolumeResponse{Success: true, Message: "源卷与目标卷相同，无需再平衡"}, http.StatusOK)
		return
	}

	// max_bytes：0/空 = 不限；非法值 → 400 fail-closed。
	maxBytes, ok := rebalanceMaxBytes(r)
	if !ok {
		sendJSONResponse(w, rebalanceVolumeResponse{Success: false, Message: "max_bytes 无效"}, http.StatusBadRequest)
		return
	}

	// 列出 from 卷 user 桶全部文件（递归，含子目录），按大小降序。
	files, lerr := h.listVolumeUserFiles(fromVol, owner)
	if lerr != nil {
		h.logger.Error("rebalance: 列出 from 卷文件失败", "from", fromVol, "error", lerr)
		sendJSONResponse(w, rebalanceVolumeResponse{Success: false, Message: "读取源卷文件失败"}, http.StatusInternalServerError)
		return
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].size > files[j].size })

	// 迁移总字节（用于进度百分比）；无可迁文件时 total=0 → 进度不可算（无任务输出）。
	var totalBytes int64
	for _, f := range files {
		totalBytes += f.size
	}
	h.rebalanceProg.Begin(fromVol, toVol, totalBytes)
	// 完成/失败路径统一清除进度（/metrics 不再输出该序列）。
	defer h.rebalanceProg.End(fromVol, toVol)

	moved, bytesMoved := h.rebalanceMigrateFiles(r, owner, fromVol, toVol, files, maxBytes)

	var remaining int64
	if p := h.volSet.Pool(fromVol); p != nil {
		remaining = p.Usage()
	}
	h.RecordAudit(r.Context(), AuditEvent{
		Action: "volume_rebalance", ObjectType: "file", Object: fromVol + "→" + toVol,
		Result: AuditResultSuccess, Detail: fmt.Sprintf("moved=%d bytes=%d", moved, bytesMoved),
	})
	sendJSONResponse(w, rebalanceVolumeResponse{
		Success:    true,
		Message:    fmt.Sprintf("卷再平衡完成: %d 个文件、%d 字节已迁移", moved, bytesMoved),
		Moved:      moved,
		BytesMoved: bytesMoved,
		Remaining:  remaining,
	}, http.StatusOK)
}

// rebalanceMaxBytes 解析 rebalance 的 max_bytes 查询参数：0/空 = 不限；非法值/负数 → 400
// fail-closed。返回 (限值, 是否合法)。
func rebalanceMaxBytes(r *http.Request) (int64, bool) {
	maxBytes := int64(0)
	if mb := r.URL.Query().Get("max_bytes"); mb != "" {
		v, perr := parseMaxBytes(mb)
		if perr != nil || v < 0 {
			return 0, false
		}
		maxBytes = v
	}
	return maxBytes, true
}

// rebalanceMigrateFiles 逐文件迁移（尽力而为）：max_bytes 用尽即停，单文件失败跳过继续。
// 返回 (成功迁移数, 迁移字节数)。
func (h *Handlers) rebalanceMigrateFiles(r *http.Request, owner, fromVol, toVol string, files []rebalanceFileEntry, maxBytes int64) (int, int64) {
	var moved int
	var bytesMoved int64
	for _, f := range files {
		// max_bytes 用尽即停（剩余配额不足当前文件 → 跳过看更小的，配额够才迁）。
		if maxBytes > 0 && maxBytes-bytesMoved < f.size {
			continue
		}
		status, resp := h.moveFileBetweenVolumes(r, owner, f.relName, fromVol, toVol)
		if status != http.StatusOK {
			// 单文件失败（目标已存在 409 / 配额不足 507 / 被并发迁走 404/409）：尽力而为跳过。
			h.logger.Info("rebalance: 跳过单文件", "file", f.relName, "status", status, "message", resp.Message)
			continue
		}
		moved++
		bytesMoved += f.size
		// 进度：已迁移字节累加（百分比由 /metrics 拉取时派生）。
		h.rebalanceProg.Add(fromVol, toVol, f.size)
		if maxBytes > 0 && bytesMoved >= maxBytes {
			break
		}
	}
	return moved, bytesMoved
}

// volumeAllowedFor 判定 owner 是否被指定卷 ACL 放行（AD-6）。未知卷名 → false（fail-closed）。
func (h *Handlers) volumeAllowedFor(owner, volName string) bool {
	if h.volSet == nil {
		return false // 未装配卷集 → fail-closed（转存 ACL 拒绝）
	}
	v, ok := h.volSet.ByName(volName)
	return ok && v.Authorize(owner)
}

// moveFileBetweenVolumes 是跨卷单文件移动的原子核心（move 与 rebalance 共用）。
// 语义与 moveVolumeHandler 一致（见文件头注释）：锁 + 源校验 + 唯一性查重 + 双预留 +
// 流式复制 + fsync + 原子 rename + 删源三分支 + 双 commit/release。
// remotePath 是用户输入路径（已 ValidateFilePath）；rel 由 tnt.UserRel 派生（user 桶内）。
// 返回 (HTTP 状态码, 响应体)。
func (h *Handlers) moveFileBetweenVolumes(r *http.Request, owner, remotePath, fromVol, toVol string) (int, UploadResponse) {
	tnt := h.tenantFor(owner)
	if tnt == nil || tnt.Root() == nil {
		return moveErrResp(http.StatusBadRequest, errMsgInvalidPath)
	}
	rel, ok := tnt.UserRel(remotePath)
	if !ok {
		return moveErrResp(http.StatusBadRequest, errMsgInvalidPath)
	}

	// 并发同文件防护：同 owner+rel 移动/上传共用 uploadingFiles 锁池（与 upload handler 同键），
	// 串行化并发 move / move×upload / rebalance×move；后到者 409。锁在参数/ACL 校验之后、
	// 源校验之前获取，使「源仍存在」「目标唯一」判定在锁内完成。
	upKey := owner + "\x00" + rel
	if _, loaded := h.uploadingFiles.LoadOrStore(upKey, uploadingLockMove); loaded {
		return moveErrResp(http.StatusConflict, "文件正在移动/上传中")
	}
	defer h.uploadingFiles.Delete(upKey)

	// 源存在性（锁内判定）。fromTnt 取 from 卷上 owner 租户（写盘 root）。
	srcInfo, fromRoot, status, resp, sOk := h.moveSourceCheck(r, owner, remotePath, fromVol, rel)
	if !sOk {
		return status, resp
	}

	// 同卷 move：源已在目标卷（rel 不变即目标位置就是源自身）→ 无操作成功（幂等）。
	if fromVol == toVol {
		h.RecordAudit(r.Context(), AuditEvent{
			Action: "volume_move", ObjectType: "file", Object: remotePath,
			Result: AuditResultSuccess, Detail: "已在目标卷（同卷 no-op）",
		})
		return moveOKResp("文件已在目标卷，无需移动")
	}

	// 目标唯一性（AD-4）：视图内其它卷（含 to）已存在同 rel → 409（防跨卷双份 / 静默覆盖）。
	status, resp, uOk := h.moveCheckUnique(r, owner, remotePath, fromVol, toVol, rel)
	if !uOk {
		return status, resp
	}

	// 目标卷租户与容量池（写盘 root）。目标卷为封装卷/外部卷（无 tenant root）→ **明确报错**
	// （评审 I-④）：不再返回误导性「无效的文件路径」，直接点明「封装卷不可作跨卷 move 目标」。
	toTnt := h.volumeTenant(toVol, owner)
	if toTnt == nil || toTnt.Root() == nil {
		return moveErrResp(http.StatusBadRequest, "目标卷不支持跨卷移动（封装卷/外部卷不能作 move 目标）")
	}
	toRoot := toTnt.Root()
	mc := &moveFileCtx{
		r: r, owner: owner, remotePath: remotePath,
		fromVol: fromVol, toVol: toVol, rel: rel,
		fromRoot: fromRoot, toRoot: toRoot,
	}

	// AD-7 双账本 to 侧先 reserve（owner 全局 → 目标卷池，防中间超限）；任一失败回滚已预留。
	// **用户可见长度**（评审第 2 轮 P1）：`crossVolumeCopy` 现经解密流复制、返回**明文**字节数，
	// 而 `Stat().Size()` 在加密卷上是**密文**长度 ⇒ 直接比较会让加密源卷的 move 恒失败。
	// 以用户可见长度为准（非加密卷等价 Stat；TOCTOU 语义不变）。
	size := srcInfo.Size()
	if ls, lerr := rootfs.UserVisibleSize(fromRoot, rel); lerr == nil {
		size = ls
	}
	scopeRes, poolRes, scope, status, resp, rOk := h.moveReserveTarget(r.Context(), owner, rel, toVol, mc.toRoot, size)
	if !rOk {
		return status, resp
	}
	// M3 修复：迁移前**探测 meta 配额**（owner 全局 → 目标卷池，metaEstimate 探测即释放）——
	// 原设计 move 后 moveMetaAfterVolumeMove 重建目标 meta 仅 Warn，目标 meta 桶配额不足时
	// move 静默成功 → 源 meta 已删、目标无 meta（不可信，读侧永久不校验）。探测在写前
	// fail-closed：meta 配额不足 507 拒绝，不让 move 进入"目标无 meta"状态。
	if pStatus, pResp, pOk := h.moveProbeMetaQuota(owner, rel, toVol, size); !pOk {
		return pStatus, pResp
	}

	// 流式复制到 to 卷（临时 + fsync + 原子 rename）；失败回滚双预留，源不动。
	written, status, resp, cOk := h.moveCopyToTarget(mc, size, scopeRes, poolRes)
	if !cOk {
		return status, resp
	}

	// 删源三分支 + 双 commit/release 结算（语义见 moveDeleteSource）。
	return h.moveDeleteSource(mc, written, scope, scopeRes, poolRes)
}

// moveProbeMetaQuota 探测目标卷 meta 桶配额是否足够容纳 FileMeta sidecar（M3）：
// 用 metaEstimate（上限估算）经 owner 全局 scope 与目标卷池 TryReserve 探测、立即释放
// （探测即释放不落地，与 transferQuotaGate 同语义）——不足 → 507 fail-closed（迁移拒绝，
// 防止"目标无 meta"的静默成功）。估算偏保守（每 1MiB 一块 × 150B JSON + 固定头），
// 不足时提前拒绝；精确记账仍由 moveMetaAfterVolumeMove 的 WriteMeta 内部完成。
func (h *Handlers) moveProbeMetaQuota(owner, rel, toVol string, size int64) (int, UploadResponse, bool) {
	est := metaEstimateForSize(size)
	if est <= 0 {
		return 0, UploadResponse{}, true
	}
	if scope := h.quotaScopeFor(owner, meta.MetaPath(rel)); scope != nil {
		// 校验型探测（收敛为具名 API：预留即释放，不排队）。
		if rerr := scope.ProbeReserve(est); rerr != nil {
			return http.StatusInsufficientStorage, UploadResponse{Success: false, Message: msgStorageQuotaExceeded}, false
		}
	}
	if pool := h.volSet.Pool(toVol); pool != nil {
		if rerr := pool.ProbeReserve(est); rerr != nil {
			return http.StatusInsufficientStorage, UploadResponse{Success: false, Message: msgStorageQuotaExceeded}, false
		}
	}
	return 0, UploadResponse{}, true
}

// metaEstimateForSize 估算 FileMeta sidecar 上限字节（M3 探测用；按 1MiB 分块 ×
// ~150B/块 JSON + 固定头，保守上限——实际 meta 通常更小，探测提前拒绝最坏情况）。
func metaEstimateForSize(size int64) int64 {
	if size <= 0 {
		return 0
	}
	const chunk = int64(1 << 20) // 1MiB 最小分块（minMetaChunkSize）
	blocks := size / chunk
	if size%chunk != 0 {
		blocks++
	}
	const perBlock = int64(150) // 每块 ChunkMeta JSON 上限
	const header = int64(512)   // 固定头（总哈希/Size/ChunkSize/Name）
	return blocks*perBlock + header
}

// moveOKResp 构造跨卷移动成功响应体。
func moveOKResp(msg string) (int, UploadResponse) {
	return http.StatusOK, UploadResponse{Success: true, Message: msg}
}

// moveErrResp 构造跨卷移动失败响应体。
func moveErrResp(status int, msg string) (int, UploadResponse) {
	return status, UploadResponse{Success: false, Message: msg}
}

// moveSourceCheck 在锁内探测源文件（存在性/目录判定）。不存在 → 404 + 审计；其它 stat 错误
// → 500 + 日志；目录 → 400。返回 (源信息, from 卷根, 状态码, 响应体, 是否可继续)。
func (h *Handlers) moveSourceCheck(r *http.Request, owner, remotePath, fromVol, rel string) (os.FileInfo, *storage.Root, int, UploadResponse, bool) {
	fromTnt := h.volumeTenant(fromVol, owner)
	if fromTnt == nil || fromTnt.Root() == nil {
		return nil, nil, http.StatusBadRequest, UploadResponse{Success: false, Message: errMsgInvalidPath}, false
	}
	fromRoot := fromTnt.Root()
	srcInfo, statErr := fromRoot.Stat(rel)
	if os.IsNotExist(statErr) {
		h.RecordAudit(r.Context(), AuditEvent{
			Action: "volume_move", ObjectType: "file", Object: remotePath,
			Result: AuditResultError, Detail: "源文件不存在",
		})
		return nil, nil, http.StatusNotFound, UploadResponse{Success: false, Message: "文件不存在"}, false
	} else if statErr != nil {
		h.logger.Error("move: stat 源文件失败", "file_name", remotePath, "volume", fromVol, "error", statErr)
		return nil, nil, http.StatusInternalServerError, UploadResponse{Success: false, Message: "访问源文件失败"}, false
	}
	if srcInfo.IsDir() {
		return nil, nil, http.StatusBadRequest, UploadResponse{Success: false, Message: "不能移动目录（仅支持文件）"}, false
	}
	return srcInfo, fromRoot, 0, UploadResponse{}, true
}

// moveCheckUnique 目标唯一性查重（AD-4）：冲突 → 409 + 审计；探测失败 → 500 + 日志。
// 返回 (状态码, 响应体, 是否可继续)。
func (h *Handlers) moveCheckUnique(r *http.Request, owner, remotePath, fromVol, toVol, rel string) (int, UploadResponse, bool) {
	conflictVol, cerr := h.checkMoveTargetUnique(owner, rel, fromVol, toVol)
	if cerr != nil {
		h.logger.Error("move: 目标唯一性探测失败", "file_name", remotePath, "error", cerr)
		return http.StatusInternalServerError, UploadResponse{Success: false, Message: "探测目标卷失败"}, false
	}
	if conflictVol != "" {
		h.RecordAudit(r.Context(), AuditEvent{
			Action: "volume_move", ObjectType: "file", Object: remotePath,
			Result: AuditResultDenied, Detail: "目标卷已存在同名: " + conflictVol,
		})
		return http.StatusConflict, UploadResponse{Success: false, Message: "目标卷已存在同名文件"}, false
	}
	return 0, UploadResponse{}, true
}

// moveReserveTarget 目标侧双账本预留（owner 全局 → 目标卷池，防中间超限）；任一失败回滚已预留。
// 返回 (scope 预留, 卷池预留, owner 全局 scope, 状态码, 响应体, 是否可继续)。
// physSizeFor 按**卷口径**折算记账字节（加密卷 ⇒ 密文长度；nil / 非加密卷 ⇒ 恒等）。
//
// 与 `pkg/files` 的 `files.RootPhysSizer` **同源实现**（同一事实源，禁各写一份公式）；
// 用于跨卷 move 的记账（2026-10-16 高风险区审核修复，见 `moveReserveTarget` 注释）。
func physSizeFor(root *storage.Root, n int64) int64 {
	if n <= 0 {
		return n
	}
	if f := files.RootPhysSizer(root); f != nil {
		return f(n)
	}
	return n
}

// toCharge 返回目标卷侧的**记账字节**（物理口径）：目标经 `writeUserVisible` 透明加密落盘
// ⇒ 必须按物理记，否则加密卷上**少记** `(物理 − 逻辑)`（可超真实配额，G1）。
func (mc *moveFileCtx) toCharge(n int64) int64 { return physSizeFor(mc.toRoot, n) }

// fromCharge 返回源卷侧的**记账字节**（物理口径）：源内容在**上传时**已按物理入账
// （`files.settleSize`）⇒ 释放必须同口径，否则按逻辑释放会**少释放** ⇒ 幽灵占用/假 507。
func (mc *moveFileCtx) fromCharge(n int64) int64 { return physSizeFor(mc.fromRoot, n) }

func (h *Handlers) moveReserveTarget(ctx context.Context, owner, rel, toVol string, toRoot *storage.Root, size int64) (*quota.Reservation, *quota.Reservation, *quota.Scope, int, UploadResponse, bool) {
	// 记账口径（2026-10-16 高风险区审核修复）：预留必须按**目标卷物理占用**（与上传路径
	// `files.settleSize` 同源）。`size` 是**用户可见长度**（明文，见调用方注释），而目标经
	// `writeUserVisible` 透明加密落盘 ⇒ 按逻辑预留会在加密卷上**少预留** `(物理 − 逻辑)`。
	size = physSizeFor(toRoot, size)
	toPool := h.volSet.Pool(toVol)
	scope := h.quotaScopeFor(owner, rel)
	var scopeRes, poolRes *quota.Reservation
	if scope != nil {
		rr, rerr := scope.WaitReserve(ctx, size, quota.DefaultWaitTimeout)
		if rerr != nil {
			return nil, nil, nil, http.StatusInsufficientStorage, UploadResponse{Success: false, Message: msgStorageQuotaExceeded}, false
		}
		scopeRes = rr
	}
	if toPool != nil {
		rr, rerr := toPool.WaitReserve(ctx, size, quota.DefaultWaitTimeout)
		if rerr != nil {
			if scopeRes != nil {
				scopeRes.Release()
			}
			return nil, nil, nil, http.StatusInsufficientStorage, UploadResponse{Success: false, Message: msgStorageQuotaExceeded}, false
		}
		poolRes = rr
	}
	return scopeRes, poolRes, scope, 0, UploadResponse{}, true
}

// moveFileCtx 是跨卷移动（move / rebalance）内部步骤共享的上下文：请求端点 + 源/目标卷名 +
// 相对路径与源/目标卷根，供 moveCopyToTarget / moveDeleteSource / moveCommitConcurrentDeleted /
// moveRollbackSourceDelete / moveCommitRelease 复用。
type moveFileCtx struct {
	r          *http.Request
	owner      string
	remotePath string
	fromVol    string
	toVol      string
	rel        string
	fromRoot   *storage.Root
	toRoot     *storage.Root
}

// moveCopyToTarget 流式复制到目标卷临时文件并校验字节数（TOCTOU 闭合）。失败/不一致 → 删目标
// + 双 Release 回滚，源不动。返回 (复制字节数, 状态码, 响应体, 是否可继续)。
func (h *Handlers) moveCopyToTarget(mc *moveFileCtx, size int64, scopeRes, poolRes *quota.Reservation) (int64, int, UploadResponse, bool) {
	written, copyErr := crossVolumeCopy(mc.r.Context(), mc.fromRoot, mc.toRoot, mc.rel, mc.rel)
	if copyErr != nil {
		if scopeRes != nil {
			scopeRes.Release()
		}
		if poolRes != nil {
			poolRes.Release()
		}
		h.RecordAudit(mc.r.Context(), AuditEvent{
			Action: "volume_move", ObjectType: "file", Object: mc.remotePath,
			Result: AuditResultError, Detail: "复制到目标卷失败",
		})
		h.logger.Error("move: 复制到目标卷失败", "file_name", mc.remotePath, "from", mc.fromVol, "to", mc.toVol, "error", copyErr)
		return 0, http.StatusInternalServerError, UploadResponse{Success: false, Message: msgMoveFileFailed}, false
	}
	// 纵深防御（TOCTOU 闭合）：复制字节数须与 stat 源尺寸一致——不一致 = 源在复制中被并发改写/
	// 截断（uploadingFiles 锁已挡住同 rel upload/move，delete/restore 未持锁）。fail-closed：
	// 删目标 + 双 Release 回滚，源不动，不把「不确定内容」当移动成功提交。
	if written != size {
		_ = mc.toRoot.Remove(mc.rel)
		if scopeRes != nil {
			scopeRes.Release()
		}
		if poolRes != nil {
			poolRes.Release()
		}
		h.RecordAudit(mc.r.Context(), AuditEvent{
			Action: "volume_move", ObjectType: "file", Object: mc.remotePath,
			Result: AuditResultError, Detail: "复制字节与源尺寸不一致（源被并发改写），已回滚",
		})
		h.logger.Error("move: 复制字节与源尺寸不一致，已回滚", "file_name", mc.remotePath,
			"from", mc.fromVol, "to", mc.toVol, "size", size, "written", written)
		return 0, http.StatusInternalServerError, UploadResponse{Success: false, Message: msgMoveFileFailed}, false
	}
	return written, 0, UploadResponse{}, true
}

// moveDeleteSource 删源三分支（详见函数内注释）与双 commit/release 结算：
//   - 成功（nil）→ 双 commit（to 侧预留对账为实际占用 written）+ from 侧释放（owner 全局
//   - from 卷池）——正常移动路径；
//   - IsNotExist = 并发 delete（不持 uploadingFiles 锁）已先删源并**已释放 from 侧账本**
//     （目标卷已持数据）→ **只 commit to 侧**、立即 return，绝不 from 侧再释放（否则 owner
//     全局 + from 卷池各欠计 S，PR-D F1）；回包按成功（源消失但数据已落目标卷，移动语义完成）；
//   - 其它错误 → 回滚 to 侧（删目标 + 释放预留），源保留。
func (h *Handlers) moveDeleteSource(mc *moveFileCtx, written int64, scope *quota.Scope, scopeRes, poolRes *quota.Reservation) (int, UploadResponse) {
	rmErr := h.removeMovedSourceOrDefault()(mc.fromRoot, mc.rel)
	if rmErr != nil {
		// IsNotExist = 并发 delete 已先删源 → 只 commit to 侧（语义见 moveCommitConcurrentDeleted）。
		if errors.Is(rmErr, os.ErrNotExist) {
			return h.moveCommitConcurrentDeleted(mc, written, scopeRes, poolRes)
		}
		// 其它错误 → 回滚 to 侧（删目标 + 释放预留），源保留。
		return h.moveRollbackSourceDelete(mc, rmErr, scopeRes, poolRes)
	}
	// 正常移动路径：双 commit + from 侧释放。
	return h.moveCommitRelease(mc, written, scope, scopeRes, poolRes)
}

// moveCommitConcurrentDeleted 删源时发现源已被并发 delete 删除（IsNotExist）：目标卷已持数据，
// **只 commit to 侧**、绝不 from 侧再释放（否则 owner 全局 + from 卷池各欠计 S，PR-D F1）；
// 回包按成功（源消失但数据已落目标卷，移动语义完成）。
func (h *Handlers) moveCommitConcurrentDeleted(mc *moveFileCtx, written int64, scopeRes, poolRes *quota.Reservation) (int, UploadResponse) {
	// 口径：to 侧按**目标卷物理**记账（见 `toCharge`）；from 侧由并发 delete 释放（不在此）。
	toCharge := mc.toCharge(written)
	if scopeRes != nil {
		scopeRes.Commit(toCharge)
	}
	if poolRes != nil {
		poolRes.Commit(toCharge)
	}
	// 评审 I-②（2026-10-07）：move 成功同步搜索索引（源条目移除 + 目标卷条目写入），
	// 否则源卷列表 stale 幽灵文件、目标卷缺失/错位。
	h.fileService().IndexMove(mc.owner, mc.rel, written, "", mc.toVol, mc.toRoot)
	// B-M3 修复：并发删除分支目标卷已持数据但无 meta sidecar（正常路径的
	// moveMetaAfterVolumeMove 不在此分支）——补目标卷 meta 重建；源 meta 已由并发
	// delete 的 removeFileMeta 清理，源清理 stat 不到自然 no-op。
	h.moveMetaAfterVolumeMove(mc)
	h.RecordAudit(mc.r.Context(), AuditEvent{
		Action: "volume_move", ObjectType: "file", Object: mc.remotePath,
		Result: AuditResultSuccess, Detail: "源已被并发删除，目标卷已持数据（from 侧账本由并发 delete 释放）",
	})
	h.logger.Info("跨卷移动完成：源已被并发删除", "file_name", mc.remotePath, "from", mc.fromVol, "to", mc.toVol)
	return moveOKResp(fmt.Sprintf("文件已移动: %s (%s → %s)", mc.remotePath, mc.fromVol, mc.toVol))
}

// moveRollbackSourceDelete 删源失败（非 IsNotExist）→ 回滚 to 侧（删目标 + 释放预留），源保留。
func (h *Handlers) moveRollbackSourceDelete(mc *moveFileCtx, rmErr error, scopeRes, poolRes *quota.Reservation) (int, UploadResponse) {
	_ = mc.toRoot.Remove(mc.rel)
	if scopeRes != nil {
		scopeRes.Release()
	}
	if poolRes != nil {
		poolRes.Release()
	}
	h.RecordAudit(mc.r.Context(), AuditEvent{
		Action: "volume_move", ObjectType: "file", Object: mc.remotePath,
		Result: AuditResultError, Detail: "删除源文件失败（已回滚目标）",
	})
	h.logger.Error("move: 删除源文件失败（已回滚）", "file_name", mc.remotePath, "error", rmErr)
	return moveErrResp(http.StatusInternalServerError, msgMoveFileFailed)
}

// moveCommitRelease 正常移动路径结算：双 commit（to 侧预留对账为实际占用 written）
// + from 侧释放（owner 全局 + from 卷池）。
func (h *Handlers) moveCommitRelease(mc *moveFileCtx, written int64, scope *quota.Scope, scopeRes, poolRes *quota.Reservation) (int, UploadResponse) {
	// 记账口径（2026-10-16 高风险区审核修复）：**两侧各自折算**，不可混用同一个 `written`：
	//   - to 侧（charge）：目标卷**物理**占用（目标经 `writeUserVisible` 加密落盘）；
	//   - from 侧（release）：源卷**记账值**（源内容在上传时已按物理入账）——按逻辑释放会少释放
	//     ⇒ 幽灵占用/假 507（与「to 侧按逻辑记」的方向相反，两侧都会漂移）。
	toCharge := mc.toCharge(written)
	fromCharge := mc.fromCharge(written)
	if scopeRes != nil {
		scopeRes.Commit(toCharge)
	}
	if poolRes != nil {
		poolRes.Commit(toCharge)
	}
	if scope != nil {
		scope.ReleaseUsage(fromCharge)
	}
	if fromPool := h.volSet.Pool(mc.fromVol); fromPool != nil {
		fromPool.ReleaseCommitted(fromCharge)
	}
	// 评审 I-②（2026-10-07）：move 成功同步搜索索引（源条目移除 + 目标卷条目写入），
	// 否则源卷列表 stale 幽灵文件、目标卷缺失/错位。
	h.fileService().IndexMove(mc.owner, mc.rel, written, "", mc.toVol, mc.toRoot)
	// M3 修复：跨卷 move 成功后在目标卷**重建 meta sidecar**、删除源卷 meta 并释放
	// 其配额——否则源卷留孤儿 .meta（磁盘+配额双泄漏）、目标卷文件无 sidecar。
	// 重建复用 filesMetaPolicy.WriteMeta（与上传到达即建同一入口，覆盖差分 + 配额记账）；
	// 源侧删除 + ReleaseUsage 与单文件删除联动同构。软删/并发删除路径不在此（moveCommitConcurrentDeleted）。
	h.moveMetaAfterVolumeMove(mc)

	h.RecordAudit(mc.r.Context(), AuditEvent{
		Action: "volume_move", ObjectType: "file", Object: mc.remotePath,
		Result: AuditResultSuccess, Detail: "from=" + mc.fromVol + " to=" + mc.toVol,
	})
	h.logger.Info("跨卷移动成功", "file_name", mc.remotePath, "from", mc.fromVol, "to", mc.toVol)
	return moveOKResp(fmt.Sprintf("文件已移动: %s (%s → %s)", mc.remotePath, mc.fromVol, mc.toVol))
}

// moveMetaAfterVolumeMove 跨卷移动后 meta sidecar 重建/清理：目标卷重建（复用
// filesMetaPolicy.WriteMeta 覆盖差分 + 配额记账）、源卷删除 meta + 释放 meta 桶配额。
// B-M4 修复：**目标重建闸 disable（disable 不新建），源清理不闸**——disable 只停新建
// 不停清理（C5 语义）：enable 期写入的源 meta 在 disable 后移动仍须清理（防孤儿 +
// 配额泄漏），与单文件删除联动同构。
func (h *Handlers) moveMetaAfterVolumeMove(mc *moveFileCtx) {
	// 目标卷重建（WriteMeta 幂等覆盖：同 rel 目标已有 meta 则 Adjust 差分；无则新
	// 目标卷重建恒执行（meta 恒生成，skip_verify 只关读侧校验）。
	if mErr := h.filesMetaWriteAfterRestore(mc.toRoot, mc.owner, mc.rel); mErr != nil {
		h.logger.Warn("跨卷移动后目标卷 meta 重建失败（读侧将不校验）", "file_name", mc.remotePath, "error", mErr)
	}
	// 源卷删除 meta + 释放 meta 桶配额（与单文件删除联动同构；不闸 disable——
	// 存量 sidecar 在 disable 后移动仍须清理）。
	srcMeta := meta.MetaPath(mc.rel)
	metaSize := int64(0)
	if e, serr := mc.fromRoot.Stat(srcMeta); serr == nil && e != nil {
		metaSize = e.Size()
	}
	_ = mc.fromRoot.Remove(srcMeta)
	if metaSize > 0 {
		if scope := h.quotaScopeFor(mc.owner, srcMeta); scope != nil {
			scope.ReleaseUsage(metaSize)
		}
	}
}

// rebalanceFileEntry 是 rebalance 候选文件（user 桶内，递归收集）。
type rebalanceFileEntry struct {
	relName string // 用户相对路径（不含 user/ 前缀，供 tnt.UserRel 反解 remotePath）
	size    int64
	mtime   time.Time // 修改时间（tier 降级按龄过滤用；rebalance 路径忽略）
}

// listVolumeUserFiles 列出指定卷 user 桶下全部文件（递归含子目录），返回用户相对路径
// （relName 不含 user/ 前缀；moveFileBetweenVolumes 用 tnt.UserRel(relName) 反解回 user 桶 rel）。
// 跳过目录与 in-flight 临时文件；统计错误 fail-closed（递归深度上界防符号链接环——os.Root
// 对中间目录强制 O_NOFOLLOW，符号链接不逃逸）。
func (h *Handlers) listVolumeUserFiles(volName, owner string) ([]rebalanceFileEntry, error) {
	tnt := h.volumeTenant(volName, owner)
	if tnt == nil || tnt.Root() == nil {
		return nil, fmt.Errorf("卷 %q 租户不可用", volName)
	}
	root := tnt.Root()
	userRoot := tnt.UserRoot()
	var out []rebalanceFileEntry
	if err := walkVolumeUserDir(root, userRoot, userRoot, 0, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// walkVolumeUserDir 递归遍历 user 桶目录（深度上界防符号链接环——os.Root 对中间目录强制
// O_NOFOLLOW，符号链接不逃逸），把文件条目收集到 out；rel 为 root 相对路径（初始 = userRoot）。
func walkVolumeUserDir(root *storage.Root, userRoot, rel string, depth int, out *[]rebalanceFileEntry) error {
	if depth > 100 {
		return fmt.Errorf("目录深度超过限制: %s", rel)
	}
	entries, err := root.ReadDir(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		childRel := filepath.ToSlash(filepath.Join(rel, e.Name()))
		if err := appendVolumeUserEntry(root, userRoot, childRel, e, depth, out); err != nil {
			return err
		}
	}
	return nil
}

// appendVolumeUserEntry 处理单个目录条目：目录 → 递归深入；文件 → stat 成功后收集进 out
// （用户相对路径 = rel 去掉 user/ 前缀；stat 失败/前缀不匹配跳过——尽力而为）。
func appendVolumeUserEntry(root *storage.Root, userRoot, childRel string, e os.DirEntry, depth int, out *[]rebalanceFileEntry) error {
	if e.IsDir() {
		if err := walkVolumeUserDir(root, userRoot, childRel, depth+1, out); err != nil {
			return err
		}
		return nil
	}
	info, ierr := e.Info()
	if ierr != nil {
		return nil // 单个条目 stat 失败跳过（尽力而为）
	}
	// 用户相对路径 = rel 去掉 user/ 前缀。
	relName, ok := strings.CutPrefix(childRel, userRoot+"/")
	if !ok {
		return nil
	}
	*out = append(*out, rebalanceFileEntry{relName: relName, size: info.Size(), mtime: info.ModTime()})
	return nil
}

// parseMaxBytes 解析 max_bytes 查询参数（纯数字字节；空/非法 → 错误）。
func parseMaxBytes(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	var v int64
	if _, err := fmt.Sscanf(s, "%d", &v); err != nil {
		return 0, err
	}
	return v, nil
}

// checkMoveTargetUnique 检查把 rel 从 fromVol 迁到 toVol 是否破坏 AD-4 唯一性（owner 视图内
// 除源卷外任何卷已存在同 rel，含目标卷 toVol）。返回冲突所在卷名（空 = 无冲突）与错误
// （stat 探测非「不存在」错误 → 500，fail-closed）。fromVol != toVol 由调用方保证。
func (h *Handlers) checkMoveTargetUnique(owner, rel, fromVol, toVol string) (string, error) {
	view := volume.AllowedVolumes(h.volSet.All(), owner)
	for _, v := range view {
		if v.Name == fromVol {
			continue // 源文件自身所在卷不算冲突
		}
		exists, err := h.volumeFileExists(context.Background(), v.Name, owner, rel)
		if err != nil {
			return "", err
		}
		if exists {
			return v.Name, nil
		}
	}
	return "", nil
}

// crossVolumeCopy 把 srcRoot 上 srcRel 文件流式复制到 dstRoot 上 dstRel（跨卷 move/恢复用）。
// 全程 root 相对：目标目录自动 MkdirAll，先写同目录唯一临时文件（O_EXCL）、fsync、Close 后
// 原子 rename（atomicRenameRoot，Windows 并发退避）。返回复制字节数（供配额 Commit/release）。
// 失败路径幂等清理临时文件；成功路径临时文件已 rename 不存在，defer Remove 为空操作。
func crossVolumeCopy(ctx context.Context, srcRoot, dstRoot *storage.Root, srcRel, dstRel string) (int64, error) {
	// **加密感知**（评审 P0）：跨卷复制（move / 版本恢复 / 镜像 / 冷热迁移共用）必须按两侧卷的
	// at-rest 状态分叉——裸 Open/OpenFile 会在「加密→明文」时把密文原样搬到明文卷（不可逆损坏）、
	// 在「明文→加密」时把明文落到加密卷（at-rest 失效，随后 OpenDecrypted 魔数失配 ⇒ 不可读）。
	src, err := rootfs.OpenUserVisibleRead(srcRoot, srcRel)
	if err != nil {
		return 0, fmt.Errorf("打开源文件失败: %w", err)
	}
	defer src.Close()

	dir := filepath.Dir(dstRel)
	if err = dstRoot.MkdirAll(dir, 0o755); err != nil {
		return 0, fmt.Errorf("创建目标目录失败: %w", err)
	}
	tmpRel := filepath.Join(dir, filepath.Base(dstRel)+fmt.Sprintf(".tmp.%d", time.Now().UnixNano()))
	tmpDst, err := rootfs.WriteUserVisible(dstRoot, tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, fmt.Errorf("创建目标临时文件失败: %w", err)
	}
	dst, ok := tmpDst.(*os.File) // 非加密卷为 *os.File（需 Sync）；加密写入器无 Sync（Close 已冲刷）
	if !ok {
		dst = nil
	}
	defer func() { _ = dstRoot.Remove(tmpRel) }()

	written, err := iocopy.CopyWithContext(ctx, tmpDst, src)
	if err != nil {
		_ = tmpDst.Close()
		return 0, fmt.Errorf("复制文件失败: %w", err)
	}
	if dst != nil {
		if err = dst.Sync(); err != nil {
			_ = tmpDst.Close()
			return 0, fmt.Errorf("同步目标文件失败: %w", err)
		}
	}
	if err = tmpDst.Close(); err != nil {
		return 0, fmt.Errorf("关闭目标文件失败: %w", err)
	}
	if err = atomicRenameRoot(dstRoot, tmpRel, dstRel); err != nil {
		return 0, fmt.Errorf("原子重命名目标文件失败: %w", err)
	}
	return written, nil
}

// slices 导入占位（slices.SortFunc 由 ReadDir 使用——保持本文件与既有实现一致）。

// refreshVolumeResponse 是 POST /api/volumes/refresh 的响应体。
type refreshVolumeResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

// refreshVolumeHandler 处理 POST /api/volumes/refresh[?volume=<v>]（S5 2026-10-27；2026-10-29 扩展）。
//
// 语义（用户裁定 2026-10-29：缓存**默认永不过期**，进程外改动只能靠本端点感知）：
//   - **缺省 volume ⇒ 清空全部卷**的状态缓存（Web UI「全部卷」视图 / `sclient volume refresh` 无参）；
//   - 指定卷 ⇒ 清空该卷状态缓存（**本地卷同样清**——本地卷自 #892 起也走缓存，跳过会让本机直写盘
//     永远无法通过 refresh 感知）；
//   - 外部卷后端实现 `registry.IndexRefresher`（secretdata）⇒ 额外重扫内存索引并原子换入；
//   - 本地卷无内存索引可重建 ⇒ 成功文案只提「状态缓存已清空」；
//   - 卷不存在/未授权 ⇒ 404/403（不泄卷存在性）；后端无索引且未装配缓存 ⇒ 405（不静默 no-op）。
func (h *Handlers) refreshVolumeHandler(w http.ResponseWriter, r *http.Request) {
	if h.volSet == nil {
		sendJSONResponse(w, refreshVolumeResponse{Success: false, Message: "卷功能未装配"}, http.StatusBadRequest)
		return
	}
	volName := strings.TrimSpace(r.URL.Query().Get("volume"))
	if volName == "" {
		h.refreshAllVolumeCaches(w, r)
		return
	}
	if !h.volumeAllowedFor(normalizeOwner(ownerFromRequest(r)), volName) {
		sendJSONResponse(w, refreshVolumeResponse{Success: false, Message: msgVolumeNotAllowed}, http.StatusForbidden)
		return
	}
	if !h.clearVolumeStateCache(w, r, volName) {
		return // 失败响应已写
	}
	// 异步形态（2026-12-05）：大卷全量重扫 > 5 分钟，同步请求必然被客户端超时误判为失败。
	if refreshAsyncRequested(h, r, volName) {
		refreshVolumeAsync(h, w, r, volName)
		return
	}
	// 搜索索引同步失效（审计 2026-10-29）：索引是 owner 维度、无法按卷精确失效 ⇒ 保守全清；
	// 否则 refresh 后 list 已更新而 search 仍返回陈旧结果（无任何入口可纠正）。
	h.invalidateSearchIndexes()
	if h.volSet.HasLocalRoot(volName) {
		h.auditVolumeRefresh(r, volName, "状态缓存与搜索索引已清空（本地卷）")
		sendJSONResponse(w, refreshVolumeResponse{Success: true, Message: "卷状态缓存与搜索索引已清空: " + volName}, http.StatusOK)
		return
	}
	h.refreshExternalVolume(w, r, volName)
}

// refreshAllVolumeCaches 清空**全部卷**的状态缓存（缺省 volume 形态）。
// invalidateSearchIndexes 让全部 owner 的搜索索引失效（refresh 联动；未装配 ⇒ no-op）。
func (h *Handlers) invalidateSearchIndexes() {
	if svc := h.fileService(); svc != nil {
		svc.InvalidateAllIndexes()
	}
}

func (h *Handlers) refreshAllVolumeCaches(w http.ResponseWriter, r *http.Request) {
	if h.stateCache == nil {
		sendJSONResponse(w, refreshVolumeResponse{Success: false, Message: "卷状态缓存未装配"}, http.StatusMethodNotAllowed)
		return
	}
	if err := h.stateCache.RefreshAll(r.Context()); err != nil {
		sendJSONResponse(w, refreshVolumeResponse{Success: false, Message: "清空卷状态缓存失败: " + err.Error()}, http.StatusInternalServerError)
		return
	}
	h.RecordAudit(r.Context(), AuditEvent{
		Action: "volume_refresh", ObjectType: "volume", Object: "*", Result: AuditResultSuccess,
		Detail: "全部卷状态缓存与搜索索引已清空（外部改动收敛）",
	})
	h.invalidateSearchIndexes()
	sendJSONResponse(w, refreshVolumeResponse{Success: true, Message: "全部卷状态缓存与搜索索引已清空"}, http.StatusOK)
}

// clearVolumeStateCache 清空单卷状态缓存；失败时已写 500 并返回 false。
func (h *Handlers) clearVolumeStateCache(w http.ResponseWriter, r *http.Request, volName string) bool {
	if h.stateCache == nil {
		return true
	}
	if err := h.stateCache.Refresh(r.Context(), volName); err != nil {
		sendJSONResponse(w, refreshVolumeResponse{Success: false, Message: "清空卷状态缓存失败: " + err.Error()}, http.StatusInternalServerError)
		return false
	}
	return true
}

// refreshExternalVolume 处理外部卷：后端有自管索引则重建，否则以「状态缓存已清空」为成功。
func (h *Handlers) refreshExternalVolume(w http.ResponseWriter, r *http.Request, volName string) {
	be := h.volSet.External(volName)
	if be == nil {
		sendJSONResponse(w, refreshVolumeResponse{Success: false, Message: "卷不存在"}, http.StatusNotFound)
		return
	}
	// **两个职责互不依赖**（审查 2026-11-27）：卷设置重载**先**独立执行，再处理索引重建。
	// 此前「先断言 IndexRefresher，不满足就早返回」会让无内存索引的卷（以及将来又漏转发该
	// 能力的情形）永远无法收敛规则 —— 新增的三态/审计于是成了不可达代码。
	settingsNote, settingsDetail, settingsResult, settingsReloadedNow := h.reloadVolumeSettingsNote(r, volName)

	// 索引重建（可选能力）：不支持 ⇒ 只描述「状态缓存已清空」；失败 ⇒ 500（设置重载结果仍写入审计）。
	if rr, ok := be.(registry.IndexRefresher); ok {
		err := rr.RefreshIndex(r.Context())
		if err != nil && !errors.Is(err, registry.ErrIndexRefreshNotImplemented) {
			slog.Error("卷索引重建失败", "volume", volName, "error", err.Error())
			h.auditVolumeRefreshWithResult(r, volName,
				settingsDetail+"；索引重建失败: "+err.Error(), AuditResultError)
			sendJSONResponse(w, refreshVolumeResponse{Success: false, Message: "索引重建失败: " + err.Error()}, http.StatusInternalServerError)
			return
		}
		if err == nil {
			h.auditVolumeRefreshWithResult(r, volName, "索引重建 + "+settingsDetail, settingsResult)
			sendJSONResponse(w, refreshVolumeResponse{Success: true, Message: "卷索引已重建: " + volName + settingsNote}, http.StatusOK)
			return
		}
	}
	// 三件事都没做成（无索引重建 / 无状态缓存 / 设置也未重载）⇒ 明确 405，**不静默 no-op**
	// （既有契约：TestVolumesAPI_RefreshWithoutStateCache）。
	if h.stateCache == nil && !settingsReloadedNow {
		sendJSONResponse(w, refreshVolumeResponse{Success: false,
			Message: "该卷不支持刷新（无内存索引、无状态缓存、无可重载设置）"}, http.StatusMethodNotAllowed)
		return
	}
	if h.stateCache == nil {
		// 设置重载确实发生了（settingsReloadedNow ⇒ 上面已排除）：如实描述（不声称「索引重建」）。
		h.auditVolumeRefreshWithResult(r, volName, settingsDetail, settingsResult)
		sendJSONResponse(w, refreshVolumeResponse{Success: true, Message: "已处理: " + volName + settingsNote}, http.StatusOK)
		return
	}
	h.auditVolumeRefreshWithResult(r, volName, "状态缓存已清空 + "+settingsDetail, settingsResult)
	sendJSONResponse(w, refreshVolumeResponse{Success: true, Message: "卷状态缓存已清空: " + volName + settingsNote}, http.StatusOK)
}

// refreshAsyncRequested 判定本次刷新是否走异步形态：
//   - 显式 `async=true`（客户端 opt-in，默认同步不变）；
//   - 外部卷（本地卷刷新是清缓存，毫秒级 —— 不为此引入作业状态）。
func refreshAsyncRequested(h *Handlers, r *http.Request, volName string) bool {
	if r.URL.Query().Get("async") != "true" || volName == "" {
		return false
	}
	return !h.volSet.HasLocalRoot(volName)
}

// reloadVolumeSettingsNote 重载卷设置并返回 (响应附加说明, 审计 detail, 审计 result)。
//
// 三条纪律（安全审查 2026-11-27）：
//  1. 文案与审计**基于三态结果**，而不是「包装器是否实现接口」（包装器恒实现 ⇒ 断言恒真）；
//  2. 失败原因**分类化**：不回显内部 error 文本（可能是路径/驱动细节），只有类别；
//  3. 重载失败时审计 result 记 error，而不是 success + detail 里夹一句失败。
func (h *Handlers) reloadVolumeSettingsNote(r *http.Request, volName string) (note, auditDetail, auditResult string, didReload bool) {
	be := h.volSet.External(volName)
	outcome, err := h.volumeSettingsRefreshOutcome(r.Context(), volName, be)
	switch outcome {
	case settingsReloaded:
		return "，卷设置已重载", "索引重建 + 卷设置重载（外部改动收敛）", AuditResultSuccess, true
	case settingsReloadFailed:
		if err != nil {
			// 完整错误只进服务端日志（包级 slog，测试构造的 Handlers 可能没有 logger）。
			slog.Warn("卷设置重载失败", "volume", volName, "error", err.Error())
		}
		return "（卷设置重载失败：后端载入错误，详见服务端日志）",
			"索引重建（卷设置重载失败: 后端载入错误）", AuditResultError, false
	default:
		return "", "索引重建（外部改动收敛；该卷不支持设置重载）", AuditResultSuccess, false
	}
}

// auditVolumeRefresh 记录 refresh 成功审计（R35-b：action=volume_refresh）。
func (h *Handlers) auditVolumeRefresh(r *http.Request, volName, detail string) {
	h.auditVolumeRefreshWithResult(r, volName, detail, AuditResultSuccess)
}

// auditVolumeRefreshWithResult 以显式 result 记录 refresh 审计（卷设置重载失败时记 error）。
func (h *Handlers) auditVolumeRefreshWithResult(r *http.Request, volName, detail, result string) {
	h.RecordAudit(r.Context(), AuditEvent{
		Action: "volume_refresh", ObjectType: "volume", Object: volName, Result: result, Detail: detail,
	})
}

// ===== 卷索引刷新异步化（2026-12-05；实现细节见本段注释）=====

// volumes_refresh_async.go：卷索引重建的**异步执行 + 状态轮询**（2026-12-05）。
//
// 背景（生产实测）：大卷（1451 容器）`POST /api/volumes/refresh` 全量重扫 > 5 分钟，
// 客户端先超时（`Client.Timeout exceeded while awaiting headers`），而服务端仍在跑 ——
// 用户看到「失败」但实际在进行，且期间请求被阻塞。审计也不会落（handler 未返回）。
//
// 语义：
//   - `POST /api/volumes/refresh?volume=<v>&async=true` ⇒ **202** + 立即返回，后台执行；
//   - 同卷**单飞**：运行中重复 POST 只返回当前状态（不并发重扫）；
//   - `GET /api/volumes/refresh/status?volume=<v>` ⇒ 状态（running / started_at / ended_at /
//     message / status_code / error），客户端轮询到 `running=false` 即得最终结果；
//   - 审计仍由原 handler 写入（详情/结果一致），**中断后续跑**：重新 POST 即可（幂等重扫）。

// refreshJobResult 是后台刷新任务的最终结果（HTTP 状态 + 文案）。
type refreshJobResult struct {
	Message string `json:"message"`
	Status  int    `json:"status_code"`
}

// volumeRefreshJob 复用通用 auditJob（单飞 + 结果缓存 + done 通道，零重复实现）。
type volumeRefreshJob = asyncjob.Job[refreshJobResult]

// volumeRefreshJobFor 取某卷的刷新任务（同卷单飞）。
func volumeRefreshJobFor(h *Handlers, name string) *volumeRefreshJob {
	j, _ := h.jobs.GetOrCreate("refresh|"+name, func() any { return &volumeRefreshJob{} }).(*volumeRefreshJob)
	return j
}

// refreshVolumeAsync 启动（或复用）后台刷新并立即回 202。
//
// 关键点：后台用 `context.WithoutCancel(r.Context())` —— 保留请求内的 actor/凭据等值，
// 但**客户端断开不中断**（否则大卷永远拿不到结果）；总时限沿用审计任务的 2h 上限。
func refreshVolumeAsync(h *Handlers, w http.ResponseWriter, r *http.Request, volName string) {
	job := volumeRefreshJobFor(h, volName)
	job.Start("卷刷新 "+volName, func(ctx context.Context) (refreshJobResult, error) {
		rec := &capturedResponseWriter{hdr: http.Header{}, code: http.StatusOK}
		// 复刻请求（body 已消费；query/headers 保留）⇒ 审计的 actor 与 detail 与原路径一致。
		// ctx 由 auditJob 提供（独立超时）；actor 等值来自原请求 ⇒ 审计口径不变。
		req := r.Clone(ctx)
		req.Body = http.NoBody
		h.refreshExternalVolume(rec, req, volName)
		res := refreshJobResult{Message: rec.text(), Status: rec.code}
		if rec.code >= http.StatusBadRequest {
			return res, &refreshStatusError{status: rec.code, msg: res.Message}
		}
		return res, nil
	}, nil) // nil ⇒ auditJob 不打日志（错误已在响应/状态里可见）
	snap := job.Snapshot()
	msg := "已开始后台重建卷索引（可用 GET /api/volumes/refresh/status 轮询）"
	if !snap.Running { // 已在跑或刚跑完 ⇒ 如实返回当前结果，不谎称「已开始」
		msg = snap.Result.Message
		if snap.Err != "" {
			msg = snap.Err
		}
	}
	sendJSONResponse(w, refreshVolumeResponse{Success: true, Message: msg}, http.StatusAccepted)
}

// refreshStatusError 让 auditJob 记录失败原因（不含内部细节以外的东西：message 本就是用户面文案）。
type refreshStatusError struct {
	status int
	msg    string
}

func (e *refreshStatusError) Error() string { return e.msg }

// refreshVolumeStatusHandler 处理 GET /api/volumes/refresh/status?volume=<v>。
func (h *Handlers) refreshVolumeStatusHandler(w http.ResponseWriter, r *http.Request) {
	volName := r.URL.Query().Get("volume")
	if volName == "" {
		sendJSONResponse(w, map[string]any{"success": false, "message": "缺少 volume 参数"}, http.StatusBadRequest)
		return
	}
	if h.volSet == nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": "卷功能未装配"}, http.StatusBadRequest)
		return
	}
	if !h.volumeAllowedFor(normalizeOwner(ownerFromRequest(r)), volName) {
		sendJSONResponse(w, map[string]any{"success": false, "message": msgVolumeNotAllowed}, http.StatusForbidden)
		return
	}
	job := volumeRefreshJobFor(h, volName)
	snap := job.Snapshot()
	resp := map[string]any{
		"success": true, "volume": volName, "running": snap.Running,
		"message": snap.Result.Message, "status_code": snap.Result.Status, "error": snap.Err,
	}
	if !snap.StartedAt.IsZero() {
		resp["started_at"] = snap.StartedAt.UTC().Format(time.RFC3339)
	}
	if !snap.EndedAt.IsZero() {
		resp["ended_at"] = snap.EndedAt.UTC().Format(time.RFC3339)
	}
	// 阶段（可选能力）：running 期间区分「正在扫」与「正在换入」，把「慢」与「卡住」分开。
	if be := h.volSet.External(volName); be != nil {
		if rp, ok := be.(registry.RefreshPhaseReporter); ok {
			if ph := rp.RefreshPhase(); ph != "" {
				resp["phase"] = ph
			}
		}
	}
	sendJSONResponse(w, resp, http.StatusOK)
}

// capturedResponseWriter 是最小 ResponseWriter（只收集状态码与 body），供后台任务复用
// 既有的「写 HTTP 响应」实现，避免把 handler 逻辑复制一遍。
type capturedResponseWriter struct {
	hdr  http.Header
	code int
	buf  bytes.Buffer
}

func (c *capturedResponseWriter) Header() http.Header { return c.hdr }

func (c *capturedResponseWriter) WriteHeader(code int) { c.code = code }

func (c *capturedResponseWriter) Write(b []byte) (int, error) { return c.buf.Write(b) }

func (c *capturedResponseWriter) text() string { return c.buf.String() }
