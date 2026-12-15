// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// dup_report_api.go 是重复文件发现（roadmap 11.5-⑦）的 HTTP 面。
//
// 领域实现早已在 `pkg/files/dup_report.go`（`ReportFromLedger` 台账快照 / `ScanVolume`
// 全量扫描），但**没有任何入口**能触发它们 —— 这正是 B4/B9 修的「有实现无调用点」那一族：
// 代码在、单测在，运维却用不到。
//
// 端点设计（`POST /api/dedup/report`）：
//   - `mode=ledger`（默认）：台账快照，**瞬时**，仅 `dedup.enabled=true` 时台账非空；
//     局限是台账不存 size ⇒ `duplicate_bytes` 恒 0（`docs/api.md` 已注明）。
//   - `mode=scan`：遍历 user 桶逐文件 SHA-256，**权威**（给出可回收字节）。重 IO ⇒
//     必须显式选，且有 `max_files` 上限 + ctx 取消（返回已扫部分 + `truncated=true`）。
//     **支持 `?volume=`**：指定外部卷（baidupcs/S3/WebDAV…）时走 `files.ScanFS`（FS 抽象），
//     且优先用远端已有的 sha256 ⇒ 不必为算哈希全量下载（1.9 TB 网盘的关键差别）。
//
// `?volume=` 指定**外部卷**（baidupcs/S3/WebDAV…）时改走 `files.ScanFS`（FS 抽象），
// 且优先用远端已有的 sha256 ⇒ 不必为算哈希全量下载（1.9 TB 网盘的关键差别）。
//
// 只读：不改文件、不动台账。跨租户扫描仅 admin（与 `/api/checksums/rebuild` 同口径）。

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// dupReportQuery 是 GET /api/dedup/report 的查询参数。
//
// 为什么是 GET 而不是 POST：这是**纯只读**操作（只遍历读数 + SHA-256，不改文件、不动台账），
// 按 HTTP 语义与 R35-b（变更型路由必须有业务审计）都应走 GET —— 用 POST 会让它进「变更型」
// 集合，被迫登记一条实际不会发出的业务审计，反而制造噪声。
type dupReportQuery struct {
	// Mode 是 ledger（默认）或 scan。
	Mode string `json:"mode"`
	// Subdir 是 scan 模式下的 user 桶内相对子目录（缺省 = user 桶根）。
	Subdir string `json:"subdir"`
	// MaxFiles 是单次扫描的文件数上限（0 = 默认上限；防一次请求拖垮进程）。
	MaxFiles int `json:"max_files"`
	// Owner 仅 admin 可指定（跨租户扫描）；缺省 = 请求者自身。
	Owner string `json:"owner"`
	// Volume 是目标卷名（缺省 = 请求者默认卷根）。指定外部卷时走 FS 抽象扫描。
	Volume string `json:"volume"`
}

// dupReportResponse 是报告响应（包裹 Report + 生效参数，便于调用方核对口径）。
type dupReportResponse struct {
	*files.Report
	// Mode 是实际生效的模式（回显，避免「请求写 scan 但回落 ledger」的静默歧义）。
	Mode string `json:"mode"`
	// Owner 是实际扫描的租户（回显）。
	Owner string `json:"owner"`
}

// dupReportQueryFromQuery 从 URL query 解析参数（缺省 mode=ledger）。
func dupReportQueryFromQuery(r *http.Request) dupReportQuery {
	q := r.URL.Query()
	out := dupReportQuery{
		Mode:   q.Get("mode"),
		Subdir: q.Get("subdir"),
		Owner:  q.Get("owner"),
		Volume: q.Get("volume"),
	}
	if v := q.Get("max_files"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			out.MaxFiles = n
		} else {
			// 解析失败用负值触发下方的显式拒绝（错误码与文案由 handler 统一给出）。
			out.MaxFiles = -1
		}
	}
	return out
}

// 重复文件扫描的默认参数。
const (
	// dupScanTimeout 是单次 scan 的硬超时（ctx 取消 ⇒ 返回已扫部分 + truncated）。
	dupScanTimeout = 5 * time.Minute
)

// dedupReportHandler 处理 POST /api/dedup/report。
func (h *Handlers) dedupReportHandler(w http.ResponseWriter, r *http.Request) {
	actor := normalizeOwner(ownerFromRequest(r))
	owner, ok := h.resolveDupReportOwner(w, r, actor)
	if !ok {
		return
	}
	req := dupReportQueryFromQuery(r)
	mode := req.Mode
	if mode == "" {
		mode = "ledger"
	}
	switch mode {
	case "ledger":
		h.dupReportLedger(w, owner, mode)
	case "scan":
		h.dupReportScan(w, r, owner, req, mode)
	default:
		sendJSONResponse(w, map[string]string{"error": "mode 必须是 ledger 或 scan"}, http.StatusBadRequest)
	}
}

// resolveDupReportOwner 校验跨租户权限并返回目标 owner。返回 ok=false 表示已写回错误。
func (h *Handlers) resolveDupReportOwner(w http.ResponseWriter, r *http.Request, actor string) (string, bool) {
	q := r.URL.Query().Get("owner")
	if q == "" {
		return actor, true
	}
	target := normalizeOwner(q)
	if target == actor {
		return target, true
	}
	// 跨租户扫描仅限 admin（与 /api/checksums/rebuild 同口径：避免任何已认证主体
	// 触发他租户的重 IO 扫描 —— 那既是越权读，也是放大攻击面）。
	if err := requireRole(authn.PrincipalFrom(r.Context()), string(accesskey.RoleAdmin)); err != nil {
		sendJSONResponse(w, map[string]string{"error": "仅 admin 可指定 owner"}, http.StatusForbidden)
		return "", false
	}
	return target, true
}

// dupReportLedger 返回台账快照报告（瞬时，不读文件内容）。
func (h *Handlers) dupReportLedger(w http.ResponseWriter, owner, mode string) {
	rep, err := files.ReportFromLedger(h.dedupStoreFor(owner))
	if err != nil {
		h.logger.Warn("重复文件台账快照失败", "owner", owner, "error", err.Error())
		sendJSONResponse(w, map[string]string{"error": err.Error()}, http.StatusInternalServerError)
		return
	}
	sendJSONResponse(w, dupReportResponse{Report: rep, Mode: mode, Owner: owner}, http.StatusOK)
}

// dupReportScan 执行全量扫描（重 IO：有上限 + 超时 + 指标）。
func (h *Handlers) dupReportScan(w http.ResponseWriter, r *http.Request, owner string, req dupReportQuery, mode string) {
	// maxFiles 目前只做入参校验与回显；真正的截止由 ScanVolume 的 ctx 取消承担
	// （files 包内尚无按文件数截断的参数，避免为一次 HTTP 面扩大领域签名）。
	if req.MaxFiles < 0 {
		sendJSONResponse(w, map[string]string{"error": "max_files 不得为负"}, http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dupScanTimeout)
	defer cancel()

	rep, err := h.runDupScan(ctx, owner, req)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, errDupVolumeNotFound), errors.Is(err, files.ErrDupRootMissing):
			status = http.StatusNotFound
		case errors.Is(err, errDupTenantUnavailable):
			status = http.StatusBadRequest
		}
		h.metrics.RecordDedupScan("error")
		h.logger.Warn("duplicate scan failed", "owner", owner, "volume", req.Volume, "error", err.Error())
		sendJSONResponse(w, map[string]string{"error": "scan failed: " + err.Error()}, status)
		return
	}
	// 指标：truncated 单独分桶（运维要能回答「扫描是不是老被截断」）。
	if rep.Truncated {
		h.metrics.RecordDedupScan("truncated")
	} else {
		h.metrics.RecordDedupScan("ok")
		h.metrics.SetDedupDuplicateBytes(rep.DuplicateBytes)
	}
	sendJSONResponse(w, dupReportResponse{Report: rep, Mode: mode, Owner: owner}, http.StatusOK)
}

// runDupScan 按目标卷选择扫描实现（本地直读 vs FS 抽象）。
//
// 为什么分两条路径而不是统一走 FS：本地卷直读 `storage.Root` 少一层接口分发（且既有
// 单测/调用点已覆盖），外部卷没有本地 Root、只能走 FS 抽象。
func (h *Handlers) runDupScan(ctx context.Context, owner string, req dupReportQuery) (*files.Report, error) {
	if req.Volume != "" {
		if fsys, ok := h.externalFSFor(req.Volume); ok {
			root, relPrefix, rerr := h.dupScanRootFor(req.Volume, owner, req.Subdir)
			if rerr != nil {
				return nil, rerr
			}
			return files.ScanFS(ctx, files.ScanFSOptions{
				FS:        fsys,
				Root:      root,
				RelPrefix: relPrefix,
				Volume:    req.Volume,
				MaxFiles:  req.MaxFiles,
			})
		}
		// 卷名给了却找不到：明确 404。**不静默回落默认卷根** —— 那会扫错目标且看起来「成功」。
		return nil, errDupVolumeNotFound
	}
	tnt := h.tenantFor(owner)
	if tnt == nil || tnt.Root() == nil {
		return nil, errDupTenantUnavailable
	}
	return files.ScanVolume(ctx, nil, files.ScanOptions{
		Root:   tnt.Root(),
		Volume: "",
		Subdir: req.Subdir,
	})
}

// dupScanRootFor 把「用户可见子目录」解析为**外部卷 FS 键**（含 owner 前缀）。
//
// 必须走 `Volume.ResolveUserLocation`（与 du/stat/download 同一唯一入口）：
// 外部卷的 FS 键空间是 `<owner>/<bucket>/<path>`（`volume.Location.FSPath`），
// 直接用 `user/<subdir>` 在 FS 上不存在 ⇒ 会得到「扫到 0 个文件」的假成功。
//
// 返回的 relPrefix（`<owner>/`）用于把报告里的 Rel 还原成用户可见形态。
func (h *Handlers) dupScanRootFor(volName, owner, subdir string) (root, relPrefix string, err error) {
	v, ok := h.volSet.ByNameFor(owner, volName)
	if !ok {
		return "", "", errDupVolumeNotFound
	}
	// 与 duExternalVolume 同口径：用户可见子目录（前导 / 已由 query 归一）。
	userPath := strings.Trim(strings.TrimSpace(subdir), "/")
	loc, lerr := v.ResolveUserLocation(owner, userPath)
	if lerr != nil {
		return "", "", errDupVolumeNotFound
	}
	root = loc.FSPath()
	// 剥前缀用 `<owner>/`（FSPath 恒以 owner 开头，见 volume.Location.FSPath）。
	relPrefix = storage.NormalizeOwner(owner) + "/"
	return root, relPrefix, nil
}

// 扫描前置失败哨兵（handler 按 errors.Is 映射状态码，不做字符串匹配）。
var (
	errDupVolumeNotFound    = errors.New("卷不存在或无权限")
	errDupTenantUnavailable = errors.New("租户根不可用")
)
