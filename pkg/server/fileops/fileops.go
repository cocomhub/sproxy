// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package fileops 承载**文件操作的用户面**（上传 / 列表 / 搜索 / 标签 / 删除 / 重命名 /
// 建删目录 / 批量操作）—— 即 Phase 6「HTTP 面归域」的第一批（判据 50–53）。
//
// 为什么单独成包：这些端点的实体早就在 `pkg/files`（`Service.Upload` 等），但 HTTP 载体
// 一直留在装配根（`pkg/server/upload_handler.go` 等 5 个文件、12 个一行薄适配）。它们
// 只依赖「文件服务」这一个能力，却让装配根长期背着文件域的 HTTP 面 —— 新端点没有去处、
// 测试跟着堆回根（实测根侧 346 个测试文件 / 76,913 行）。
//
// 契约（见 `docs/designs/2026-12-14-assembly-slimming-phase6.md` §5）：
//   - `Deps` 只收**惰性访问器**（`Files func() *files.Service`）与 `*slog.Logger`；
//   - 未装配 ⇒ 端点返回 503（**不 panic**，与 `trash`/`share` 等域一致）；
//   - 路由在 `routes.go` 声明，装配层只做 `router.Register` + 分类 → wrapper 映射（R38）。
package fileops

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// Deps 是本域的能力注入（只允许惰性访问器 / 窄接口，见设计 §5.2）。
type Deps struct {
	// Files 返回文件服务；nil = 未装配（端点返回 503）。
	Files func() *files.Service
	// Logger 是业务日志器（nil → 静默）。
	Logger *slog.Logger
	// Audit 记录业务审计（运维面写动作留痕）；nil = 不记录。
	Audit func(ctx context.Context, action, objectType, object, result, detail string)
}

// Service 是文件操作 HTTP 面的载体。
type Service struct {
	d Deps
}

// New 构造本域服务。
func New(d Deps) *Service { return &Service{d: d} }

func (s *Service) files() *files.Service {
	if s == nil || s.d.Files == nil {
		return nil
	}
	return s.d.Files()
}

// unavailable 写出「文件服务未装配」的 503（本域所有端点的统一兜底）。
func unavailable(w http.ResponseWriter) {
	httpjson.Send(w, http.StatusServiceUnavailable, map[string]any{"success": false, "message": "文件服务未装配"})
}

// dispatch 是 12 个端点的**唯一**执行骨架：查能力 → nil 门 → 委托领域实现。
// 用方法表达式（`(*files.Service).Upload`）作为实参 ⇒ 领域方法改名/删除在编译期失败。
func (s *Service) dispatch(w http.ResponseWriter, r *http.Request,
	fn func(*files.Service, http.ResponseWriter, *http.Request)) {
	svc := s.files()
	if svc == nil {
		unavailable(w)
		return
	}
	fn(svc, w, r)
}

// Upload 是 `POST /upload` 的 HTTP 面。
func (s *Service) Upload(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).Upload)
}

// ListFiles 是 `GET /api/files` 的 HTTP 面。
func (s *Service) ListFiles(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).ListFiles)
}

// Download 是 `GET /download` 的 HTTP 面（实体：files.Service.Download）。
func (s *Service) Download(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).Download)
}

// Stat 是 `HEAD /api/files/stat` 的 HTTP 面（实体：files.Service.Stat）。
func (s *Service) Stat(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).Stat)
}

// LocateByChecksum 是 `GET /api/files/locate` 的 HTTP 面（实体：files.Service.LocateByChecksumHTTP）。
func (s *Service) LocateByChecksum(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).LocateByChecksumHTTP)
}

// LocateVolumes 是 `GET /api/volumes/locate` 的 HTTP 面（显式卷定位候选）。
func (s *Service) LocateVolumes(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).LocateVolumesHTTP)
}

// SearchFiles 是 `GET /api/files/search` 的 HTTP 面。
func (s *Service) SearchFiles(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).SearchFiles)
}

// SemanticSearch 是 `GET /api/search/semantic` 的 HTTP 面。
func (s *Service) SemanticSearch(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).SemanticSearchHTTP)
}

// Tags 是 `POST /api/tags` 的 HTTP 面（写标签）。
func (s *Service) Tags(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).Tags)
}

// TagsRead 是 `GET /api/tags` 的 HTTP 面（读标签）。
func (s *Service) TagsRead(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).TagsRead)
}

// Delete 是 `POST /delete` 的 HTTP 面。
func (s *Service) Delete(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).Delete)
}

// BatchDelete 是 `POST /api/batch/delete` 的 HTTP 面。
func (s *Service) BatchDelete(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).BatchDelete)
}

// Rename 是 `POST /rename` 的 HTTP 面。
func (s *Service) Rename(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).Rename)
}

// BatchRename 是 `POST /api/batch/rename` 的 HTTP 面。
func (s *Service) BatchRename(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).BatchRename)
}

// Mkdir 是 `POST /mkdir` 的 HTTP 面。
func (s *Service) Mkdir(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).Mkdir)
}

// Rmdir 是 `POST /rmdir` 的 HTTP 面。
func (s *Service) Rmdir(w http.ResponseWriter, r *http.Request) {
	s.dispatch(w, r, (*files.Service).Rmdir)
}

// AuditActionChecksumRebuild 是重建端点的业务审计动作（R35-b 登记：action=checksum_rebuild）。
const AuditActionChecksumRebuild = "checksum_rebuild"

// checksumRebuildResponse 是重建结果。
type checksumRebuildResponse struct {
	Success bool   `json:"success"`
	Owner   string `json:"owner"`
	Entries int    `json:"entries"`
	Message string `json:"message,omitempty"`
}

// HandleChecksumRebuild 处理 `POST /api/checksums/rebuild?owner=<owner>`：
// 从对象 meta sidecar 重建指定 owner 的 checksum 台账（运维修复面，§15.1 步骤 ②）。
//
// owner 缺省 = 请求主体（未认证 → anonymous）；跨租户修复仅限 admin
// （否则任何已认证主体都能触发他租户的台账重建 = 跨租户写）。
func (s *Service) HandleChecksumRebuild(w http.ResponseWriter, r *http.Request) {
	actor := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	owner := actor
	if q := r.URL.Query().Get("owner"); q != "" {
		target := storage.NormalizeOwner(q)
		if target != actor {
			if !isAdmin(authn.PrincipalFrom(r.Context())) {
				httpjson.Send(w, http.StatusForbidden, checksumRebuildResponse{Success: false, Owner: target, Message: "仅 admin 可指定 owner"})
				return
			}
		}
		owner = target
	}
	svc := s.files()
	if svc == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, checksumRebuildResponse{Success: false, Owner: owner, Message: "文件服务未装配"})
		return
	}
	n, err := svc.RebuildChecksums(r.Context(), owner)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, files.ErrChecksumStoreUnavailable) {
			status = http.StatusServiceUnavailable
		}
		s.logWarn("checksum 台账重建失败", owner, err)
		httpjson.Send(w, status, checksumRebuildResponse{Success: false, Owner: owner, Message: "重建失败: " + err.Error()})
		return
	}
	if s.d.Audit != nil {
		s.d.Audit(r.Context(), AuditActionChecksumRebuild, "checksum", owner, "success", "entries="+strconv.Itoa(n))
	}
	httpjson.Send(w, http.StatusOK, checksumRebuildResponse{Success: true, Owner: owner, Entries: n})
}

// isAdmin 报告主体是否具备 admin 角色（nil 主体 / 空角色默认 user ⇒ false）。
// 与装配根 requireRole(_, RoleAdmin) 同口径（空角色视为 user）。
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

// logWarn 是 nil 安全日志出口。
func (s *Service) logWarn(msg, owner string, err error) {
	if s == nil || s.d.Logger == nil {
		return
	}
	s.d.Logger.Warn(msg, "owner", owner, "error", err.Error())
}
