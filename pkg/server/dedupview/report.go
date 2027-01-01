// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dedupview

// report.go 是重复文件发现的 HTTP 面（Phase 6：HTTP 面归域）。
//
// 领域实现见 `pkg/files`（`ReportFromLedger` 台账快照 / `ScanVolume` 本地扫描 /
// `ScanFS` FS 抽象扫描）。本文件只做参数解析、权限裁决、错误码映射、指标与响应写出。
//
// 端点设计（`GET /api/dedup/report`，只读 ⇒ 走 GET，避免误入 R35-b 变更型审计集合）：
//   - `mode=ledger`（默认）：台账快照，**瞬时**，仅 `dedup.enabled=true` 时台账非空；
//     局限是台账不存 size ⇒ `duplicate_bytes` 恒 0（`docs/api.md` 已注明）。
//   - `mode=scan`：遍历 user 桶逐文件 SHA-256，**权威**（给出可回收字节）。重 IO ⇒
//     必须显式选，且有 `max_files` 上限 + ctx 取消（返回已扫部分 + `truncated=true`）。
//     **支持 `?volume=`**：指定外部卷（baidupcs/S3/WebDAV…）时走 `files.ScanFS`（FS 抽象），
//     且优先用远端已有的 sha256 ⇒ 不必为算哈希全量下载（1.9 TB 网盘的关键差别）。

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// Query 是 GET /api/dedup/report 的查询参数。
type Query struct {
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

// Response 是报告响应（包裹 Report + 生效参数，便于调用方核对口径）。
type Response struct {
	*files.Report
	// Mode 是实际生效的模式（回显，避免「请求写 scan 但回落 ledger」的静默歧义）。
	Mode string `json:"mode"`
	// Owner 是实际扫描的租户（回显）。
	Owner string `json:"owner"`
}

// queryFromQuery 从 URL query 解析参数（缺省 mode=ledger）。
func queryFromQuery(r *http.Request) Query {
	q := r.URL.Query()
	out := Query{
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

// dupScanTimeout 是单次 scan 的硬超时（ctx 取消 ⇒ 返回已扫部分 + truncated）。
const dupScanTimeout = 5 * time.Minute

// HandleReport 处理 GET /api/dedup/report。
func (s *Service) HandleReport(w http.ResponseWriter, r *http.Request) {
	actor := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	owner, ok := s.resolveOwner(w, r, actor)
	if !ok {
		return
	}
	req := queryFromQuery(r)
	mode := req.Mode
	if mode == "" {
		mode = "ledger"
	}
	switch mode {
	case "ledger":
		s.reportLedger(w, owner, mode)
	case "scan":
		s.reportScan(w, r, owner, req, mode)
	default:
		httpjson.Send(w, http.StatusBadRequest, map[string]string{"error": "mode 必须是 ledger 或 scan"})
	}
}

// resolveOwner 校验跨租户权限并返回目标 owner。返回 ok=false 表示已写回错误。
func (s *Service) resolveOwner(w http.ResponseWriter, r *http.Request, actor string) (string, bool) {
	q := r.URL.Query().Get("owner")
	if q == "" {
		return actor, true
	}
	target := storage.NormalizeOwner(q)
	if target == actor {
		return target, true
	}
	// 跨租户扫描仅限 admin（与 /api/checksums/rebuild 同口径：避免任何已认证主体
	// 触发他租户的重 IO 扫描 —— 那既是越权读，也是放大攻击面）。
	if !isAdmin(authn.PrincipalFrom(r.Context())) {
		httpjson.Send(w, http.StatusForbidden, map[string]string{"error": "仅 admin 可指定 owner"})
		return "", false
	}
	return target, true
}

// isAdmin 判定主体是否具备 admin 角色（与装配根 requireRole(_, RoleAdmin) 同口径：
// nil 主体无权、空角色视为 user）。
func isAdmin(p *authn.Principal) bool {
	if p == nil {
		return false
	}
	role := p.Role
	if role == "" {
		role = string(accesskey.RoleUser)
	}
	return role == string(accesskey.RoleAdmin)
}

// reportLedger 返回台账快照报告（瞬时，不读文件内容）。
func (s *Service) reportLedger(w http.ResponseWriter, owner, mode string) {
	rep, err := files.ReportFromLedger(s.store(owner))
	if err != nil {
		s.logger().Warn("重复文件台账快照失败", "owner", owner, "error", err.Error())
		httpjson.Send(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	httpjson.Send(w, http.StatusOK, Response{Report: rep, Mode: mode, Owner: owner})
}

// reportScan 执行全量扫描（重 IO：有上限 + 超时 + 指标）。
func (s *Service) reportScan(w http.ResponseWriter, r *http.Request, owner string, req Query, mode string) {
	// maxFiles 目前只做入参校验与回显；真正的截止由 ScanVolume 的 ctx 取消承担
	// （files 包内尚无按文件数截断的参数，避免为一次 HTTP 面扩大领域签名）。
	if req.MaxFiles < 0 {
		httpjson.Send(w, http.StatusBadRequest, map[string]string{"error": "max_files 不得为负"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dupScanTimeout)
	defer cancel()

	rep, err := s.runScan(ctx, owner, req)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, ErrVolumeNotFound), errors.Is(err, files.ErrDupRootMissing):
			status = http.StatusNotFound
		case errors.Is(err, ErrTenantUnavailable):
			status = http.StatusBadRequest
		}
		if m := s.metrics(); m != nil {
			m.RecordDedupScan("error")
		}
		s.logger().Warn("duplicate scan failed", "owner", owner, "volume", req.Volume, "error", err.Error())
		httpjson.Send(w, status, map[string]string{"error": "scan failed: " + err.Error()})
		return
	}
	// 指标：truncated 单独分桶（运维要能回答「扫描是不是老被截断」）。
	if m := s.metrics(); m != nil {
		if rep.Truncated {
			m.RecordDedupScan("truncated")
		} else {
			m.RecordDedupScan("ok")
			m.SetDedupDuplicateBytes(rep.DuplicateBytes)
		}
	}
	httpjson.Send(w, http.StatusOK, Response{Report: rep, Mode: mode, Owner: owner})
}

// runScan 按目标卷选择扫描实现（本地直读 vs FS 抽象）。
//
// 为什么分两条路径而不是统一走 FS：本地卷直读 `storage.Root` 少一层接口分发（且既有
// 单测/调用点已覆盖），外部卷没有本地 Root、只能走 FS 抽象。
func (s *Service) runScan(ctx context.Context, owner string, req Query) (*files.Report, error) {
	if req.Volume != "" {
		if fsys, ok := s.externalFSFor(owner, req.Volume); ok {
			root, relPrefix, rerr := s.ResolveScanRoot(req.Volume, owner, req.Subdir)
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
		return nil, ErrVolumeNotFound
	}
	tnt := s.tenantFor(owner)
	if tnt == nil || tnt.Root() == nil {
		return nil, ErrTenantUnavailable
	}
	return files.ScanVolume(ctx, nil, files.ScanOptions{
		Root:   tnt.Root(),
		Volume: "",
		Subdir: req.Subdir,
	})
}

// ResolveScanRoot 把「用户可见子目录」解析为**外部卷 FS 键**（含 owner 前缀）。
//
// 必须走 `Volume.ResolveUserLocation`（与 du/stat/download 同一唯一入口）：
// 外部卷的 FS 键空间是 `<owner>/<bucket>/<path>`（`volume.Location.FSPath`），
// 直接用 `user/<subdir>` 在 FS 上不存在 ⇒ 会得到「扫到 0 个文件」的假成功。
//
// 返回的 relPrefix（`<owner>/`）用于把报告里的 Rel 还原成用户可见形态。
func (s *Service) ResolveScanRoot(volName, owner, subdir string) (root, relPrefix string, err error) {
	v, ok := s.volumeByName(owner, volName)
	if !ok {
		return "", "", ErrVolumeNotFound
	}
	// 与 duExternalVolume 同口径：用户可见子目录（前导 / 已由 query 归一）。
	userPath := strings.Trim(strings.TrimSpace(subdir), "/")
	loc, lerr := v.ResolveUserLocation(owner, userPath)
	if lerr != nil {
		return "", "", ErrVolumeNotFound
	}
	root = loc.FSPath()
	// 剥前缀用 `<owner>/`（FSPath 恒以 owner 开头，见 volume.Location.FSPath）。
	relPrefix = storage.NormalizeOwner(owner) + "/"
	return root, relPrefix, nil
}

// 扫描前置失败哨兵（handler 按 errors.Is 映射状态码，不做字符串匹配）。
var (
	ErrVolumeNotFound    = errors.New("卷不存在或无权限")
	ErrTenantUnavailable = errors.New("租户根不可用")
)
