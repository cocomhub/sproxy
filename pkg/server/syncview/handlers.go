// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
)

// syncOwnerFor 解析同步任务请求的 owner：actor 非空用 actor；空 actor 且 Principal 非 admin
// （回环无认证兜底合成的 user）⇒ anonymous，不能落进 syncmgr 的空 owner=管理员全量分支；
// 仅 admin 角色或无 Principal（旧直调）保留空 owner 全量语义。
func syncOwnerFor(r *http.Request) string {
	ctx := r.Context()
	if p := authn.PrincipalFrom(ctx); p != nil && p.Role == string(accesskey.RoleAdmin) {
		return ""
	}
	if actor := authn.ActorFrom(ctx); actor != "" {
		return actor
	}
	if p := authn.PrincipalFrom(ctx); p != nil && p.Role != string(accesskey.RoleAdmin) {
		return storage.AnonymousOwner
	}
	return ""
}

// syncCreateTask 处理 POST /api/sync/tasks（创建并启动同步任务）。
func (s *Service) HandleCreateTask(w http.ResponseWriter, r *http.Request) {
	if s.mgr() == nil {
		s.NotConfigured(w)
		return
	}
	// owner 字段兼容历史客户端（服务端始终用认证 actor 覆盖，见下方赋值）。
	var body struct {
		syncmgr.CreateRequest
		Owner string `json:"owner,omitempty"`
	}
	if !decodeSyncRequest(w, r, &body) {
		return
	}
	req := body.CreateRequest
	_ = body.Owner // 仅白名单放行，绝不采信 body 的 owner
	// 多租户：owner 由请求认证上下文派生（SproxySig→AK，api_keys→key 名，未认证→空）。
	// CreateRequest.Owner 为 json:"-"，客户端 body 无法伪造。
	req.Owner = syncOwnerFor(r)

	task, isNew, err := s.mgr().SubmitAndStart(req)
	if err != nil {
		// 存储不足映射 507（pull 占位预留已降级为按需，创建不再 507；此处兜底其余配额错误路径）；
		// 其余（输入校验/remote 缺失等）400
		if errors.Is(err, syncmgr.ErrStorageFull) || errors.Is(err, capacity.ErrStorageFull) {
			sendJSONResponse(w, map[string]string{"error": err.Error()}, http.StatusInsufficientStorage)
			return
		}
		// 用户卷跨 owner（U4）：404 防枚举（与 ErrNotFound 同语义，不泄露卷是否存在）。
		if errors.Is(err, syncmgr.ErrUserVolumeNotOwned) {
			sendJSONResponse(w, map[string]string{"error": err.Error()}, http.StatusNotFound)
			return
		}
		sendJSONResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
		return
	}

	snapshot := s.mgr().Get(task.ID, syncOwnerFor(r))
	if snapshot == nil {
		sendJSONResponse(w, map[string]string{"error": "task created but not found"}, http.StatusInternalServerError)
		return
	}
	// 新建 201，去重复用既有活跃任务 200（审查 M-8）
	status := http.StatusCreated
	if !isNew {
		status = http.StatusOK
	}
	s.audit(r.Context(), Record{
		Action: "sync_task_create", ObjectType: "task", Object: snapshot.ID, Result: resultSuccess,
		Detail: "同步任务已创建",
	})
	sendJSONResponse(w, snapshot, status)
}

// decodeSyncRequest 严格解析同步任务请求体并读至 EOF（未知字段/尾随内容 ⇒ 400）。
func decodeSyncRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MiB
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		sendJSONResponse(w, map[string]string{"error": msgInvalidRequestBody}, http.StatusBadRequest)
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err != nil {
			sendJSONResponse(w, map[string]string{"error": msgInvalidRequestBody}, http.StatusBadRequest)
		} else {
			sendJSONResponse(w, map[string]string{"error": "请求体含多余内容"}, http.StatusBadRequest)
		}
		return false
	}
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		sendJSONResponse(w, UploadResponse{Success: false, Message: msgBadRequest}, http.StatusBadRequest)
		return false
	}
	return true
}

// syncListTasks 处理 GET /api/sync/tasks。
func (s *Service) HandleListTasks(w http.ResponseWriter, r *http.Request) {
	if s.mgr() == nil {
		s.NotConfigured(w)
		return
	}
	tasks := s.mgr().List(syncOwnerFor(r))
	sendJSONResponse(w, map[string]any{"success": true, "tasks": tasks}, http.StatusOK)
}

// syncGetTask 处理 GET /api/sync/tasks/{id}。
// 扇出父任务（Remote 空 + 有 FanoutChildren）返回聚合视图（FanoutSummary：每 remote 子任务状态）。
func (s *Service) HandleGetTask(w http.ResponseWriter, r *http.Request) {
	if s.mgr() == nil {
		s.NotConfigured(w)
		return
	}
	id := r.PathValue("id")
	task := s.mgr().Get(id, syncOwnerFor(r))
	if task == nil {
		sendJSONResponse(w, map[string]string{"error": "任务不存在"}, http.StatusNotFound)
		return
	}
	// 扇出父任务：返回聚合视图（子任务明细由 FanoutChildren 承载）。
	if task.Remote == "" {
		if children := s.mgr().FanoutChildren(task.ID); len(children) > 0 {
			sendJSONResponse(w, s.mgr().FanoutSummaryOf(task.ID), http.StatusOK)
			return
		}
	}
	sendJSONResponse(w, task, http.StatusOK)
}

// syncCancelTask 处理 POST /api/sync/tasks/{id}/cancel。
func (s *Service) HandleCancelTask(w http.ResponseWriter, r *http.Request) {
	if s.mgr() == nil {
		s.NotConfigured(w)
		return
	}
	id := r.PathValue("id")
	if err := s.mgr().CancelTask(id, syncOwnerFor(r)); err != nil {
		status := httpx.StatusForError(err, syncmgr.ErrNotFound)
		sendJSONResponse(w, map[string]string{"error": err.Error()}, status)
		return
	}
	sendJSONResponse(w, map[string]string{"status": "cancelled"}, http.StatusOK)
}

// syncRetryTask 处理 POST /api/sync/tasks/{id}/retry（失败单文件重试）。
// 请求体 JSON：{"files": ["a.txt", "b.txt"]}（空 = 重试全部失败文件）。
// 响应：{retried: [{path, action, error}], skipped: [path...]}。跨 owner 404。
func (s *Service) HandleRetryTask(w http.ResponseWriter, r *http.Request) {
	if s.mgr() == nil {
		s.NotConfigured(w)
		return
	}
	var req struct {
		Files []string `json:"files"`
	}
	if !decodeSyncRequest(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	res, err := s.mgr().RetryFiles(r.Context(), id, syncOwnerFor(r), req.Files)
	if err != nil {
		status := httpx.StatusForError(err, syncmgr.ErrNotFound)
		sendJSONResponse(w, map[string]string{"error": err.Error()}, status)
		return
	}
	sendJSONResponse(w, res, http.StatusOK)
}

// syncDeleteTask 处理 DELETE /api/sync/tasks/{id}。
func (s *Service) HandleDeleteTask(w http.ResponseWriter, r *http.Request) {
	if s.mgr() == nil {
		s.NotConfigured(w)
		return
	}
	id := r.PathValue("id")
	if err := s.mgr().DeleteTask(id, syncOwnerFor(r)); err != nil {
		sendJSONResponse(w, map[string]string{"error": err.Error()}, http.StatusNotFound)
		return
	}
	sendJSONResponse(w, map[string]string{"status": "deleted"}, http.StatusOK)
}

// syncConflictsNotConfigured 冲突索引未装配 → 400。
func (s *Service) conflictsNotConfigured(w http.ResponseWriter) {
	sendJSONResponse(w, map[string]string{"error": "sync conflicts not configured"}, http.StatusBadRequest)
}

// syncListConflicts 处理 GET /api/sync/conflicts——列出未解决冲突（时间升序）。
func (s *Service) HandleListConflicts(w http.ResponseWriter, r *http.Request) {
	if s.conflicts() == nil {
		s.conflictsNotConfigured(w)
		return
	}
	items := s.conflicts().List(syncOwnerFor(r))
	if items == nil {
		items = []*syncmgr.ConflictItem{} // 空集合是 `[]`，不是 `null`
	}
	sendJSONResponse(w, map[string]any{"success": true, "conflicts": items}, http.StatusOK)
}

// syncGetConflict 处理 GET /api/sync/conflicts/{id}——单条（含已 resolved 历史）。
func (s *Service) HandleGetConflict(w http.ResponseWriter, r *http.Request) {
	if s.conflicts() == nil {
		s.conflictsNotConfigured(w)
		return
	}
	id := r.PathValue("id")
	item, ok := s.conflicts().GetFor(syncOwnerFor(r), id)
	if !ok {
		sendJSONResponse(w, map[string]string{"error": "conflict not found"}, http.StatusNotFound)
		return
	}
	sendJSONResponse(w, item, http.StatusOK)
}

// syncResolveConflict 处理 POST /api/sync/conflicts/{id}/resolve。
// body: {"choice":"ours|theirs|manual","content":"..."}。
// ours/theirs：把对应侧内容写回冲突文件路径（替换标记文件）；manual：写 content。
// 成功后条目标 resolved（不再列表出现）。
func (s *Service) HandleResolveConflict(w http.ResponseWriter, r *http.Request) {
	if s.conflicts() == nil {
		s.conflictsNotConfigured(w)
		return
	}
	id := r.PathValue("id")
	owner := syncOwnerFor(r)
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body struct {
		Choice  string `json:"choice"`
		Content string `json:"content"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // 未知字段不得静默忽略（覆盖写冲突文件入口）
	if err := dec.Decode(&body); err != nil {
		sendJSONResponse(w, map[string]string{"error": "无效请求体"}, http.StatusBadRequest)
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		sendJSONResponse(w, map[string]string{"error": "请求体含多余内容"}, http.StatusBadRequest)
		return
	}
	// 读至 EOF 触发 SproxySig bodyValidator 哈希比对（Decode 不保证读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		sendJSONResponse(w, map[string]string{"error": msgBadRequest}, http.StatusBadRequest)
		return
	}
	item, ok := s.conflicts().GetFor(owner, id)
	if !ok {
		sendJSONResponse(w, map[string]string{"error": "conflict not found"}, http.StatusNotFound)
		return
	}
	var content []byte
	switch body.Choice {
	case "ours", "theirs":
		// Resolve 内部取对应侧快照写回（替换标记文件）。
		got, rerr := s.conflicts().ResolveFor(owner, id, body.Choice)
		if rerr != nil {
			sendJSONResponse(w, map[string]string{"error": rerr.Error()}, http.StatusBadRequest)
			return
		}
		content = got
	case "manual":
		if body.Content == "" {
			sendJSONResponse(w, map[string]string{"error": "manual 解决需显式 content"}, http.StatusBadRequest)
			return
		}
		content = []byte(body.Content)
		// 手动内容：直接写回文件 + 标 resolved（走 Resolve 的 ours 语义后覆盖——
		// 用 MarkResolved 语义；此处写文件后调用 index 的 manual 变体）。
		if merr := s.conflicts().ResolveManualFor(owner, id, string(content)); merr != nil {
			sendJSONResponse(w, map[string]string{"error": merr.Error()}, http.StatusBadRequest)
			return
		}
	default:
		sendJSONResponse(w, map[string]string{"error": "choice 仅支持 ours|theirs|manual"}, http.StatusBadRequest)
		return
	}
	// 写回冲突文件路径（替换带标记文件）。Path 是同步相对路径——经 tenant root 解析落盘；
	// 管理员（owner=""）跨 owner 解决时按条目自身 Owner 落盘，不能写到 anonymous 根。
	targetOwner := item.Owner
	if targetOwner == "" {
		targetOwner = owner
	}
	if werr := s.writeConflictFileForOwner(targetOwner, item.Path, content); werr != nil {
		sendJSONResponse(w, map[string]string{"error": fmt.Sprintf("写回冲突文件失败: %v", werr)}, http.StatusInternalServerError)
		return
	}
	// 冲突解决 = 覆盖写入（破坏性）⇒ 必须审计（记路径与选择）。
	s.audit(r.Context(), Record{
		Action: "sync_conflict_resolve", ObjectType: "file", Object: item.Path, Result: resultSuccess,
		Detail: "choice=" + body.Choice + " id=" + id,
	})
	sendJSONResponse(w, map[string]any{"success": true, "path": item.Path}, http.StatusOK)
}

// writeConflictFile 把解决内容写回冲突文件。Path 是**引擎相对路径**（`sync` 引擎 dst 侧
// rel，如 `docs/a.txt`；见 merge3_engine.go 的 `ConflictRecord{Path: f.dstPath}`），物理落
// `<租户 user 根>/<Path>`，即租户根相对键 `user/<Path>`。
func (s *Service) WriteConflictFile(rel string, content []byte) error {
	return s.writeConflictFileForOwner("", rel, content)
}

// writeConflictFileForOwner 把解决内容写回 owner 的租户 user 桶。
//
// 优先经租户 Root 的 WriteUserVisible：加密卷透明加密（旧 os.WriteFile 会把明文直接
// 落进密文位置，破坏 at-rest 加密）并保留 owner 归属（旧实现固定 tenantRoot("") 把
// 已认证 owner 的冲突写到 anonymous 租户）。仅有旧 syncTenantRoot 注入（兼容单测夹具）
// 时回落按绝对 user 根的写路径。
func (s *Service) writeConflictFileForOwner(owner, rel string, content []byte) error {
	clean, cerr := pathguard.ValidateFilePath(rel)
	if cerr != nil {
		return cerr
	}
	if tnt := s.tenant(owner); tnt != nil && tnt.Root() != nil {
		if werr := writeConflictViaRoot(tnt, clean, content); werr != nil {
			return werr
		}
		s.RelinkConflictMeta(owner, clean)
		return nil
	}
	// Path 形如 "user/dir/f.txt"（相对 user 桶）——tenantRoot 返回 user 根，拼 rel。
	userRoot, _, ok := s.tenantRoot(owner)
	if !ok || userRoot == "" {
		return fmt.Errorf("租户不可用")
	}
	if werr := writeConflictViaAbsRoot(userRoot, clean, content); werr != nil {
		return werr
	}
	// M1 修复（第 7 轮 MAJOR）：写回内容替换了带冲突标记的文件，而 sidecar 仍描述 marker
	// 内容 → 不联动会让后续下载/转存逐分块校验恒失配（fail-closed 固化不可读、幂等重传
	// 不自愈）。重建 sidecar（失败则失效旧 sidecar，读侧不校验）。
	s.RelinkConflictMeta(owner, clean)
	return nil
}

// writeConflictViaRoot 经租户 Root 的 WriteUserVisible 写 user 桶（加密卷透明加密）。
func writeConflictViaRoot(tnt *storage.Tenant, clean string, content []byte) error {
	root := tnt.Root()
	bucketRel := tnt.UserRoot() + "/" + clean
	if dir := path.Dir(bucketRel); dir != "." && dir != "" {
		if mkErr := root.MkdirAll(dir, 0o755); mkErr != nil {
			return mkErr
		}
	}
	w, werr := rootfs.WriteUserVisible(root, bucketRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if werr != nil {
		return werr
	}
	if _, werr := w.Write(content); werr != nil {
		_ = w.Close()
		return werr
	}
	return w.Close()
}

// writeConflictViaAbsRoot 是仅有绝对 user 根注入时的兼容落盘（单测旧夹具）。
func writeConflictViaAbsRoot(userRoot, clean string, content []byte) error {
	full := filepath.Join(userRoot, filepath.FromSlash(clean))
	if dir := filepath.Dir(full); dir != "" {
		if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
			return mkErr
		}
	}
	return os.WriteFile(full, content, 0o644)
}

// relinkConflictMeta 冲突解决写回后重建 sidecar（M1）：写回内容替换了带冲突标记的文件，
// 旧 sidecar 描述的是 marker 内容 → 必须重建；重建失败则**失效**旧 sidecar（读侧不校验），
// 绝不保留陈旧证据（否则该文件永久校验失配、无法下载）。
//
// rel 是**引擎相对路径**（如 `docs/a.txt`）；writeConflictFile 把它落在 user 桶根下，故
// 租户根相对键 = `user/<rel>`（与下载路径 `user/<rel>` → `meta/<rel>.meta` 同一键空间）。
func (s *Service) RelinkConflictMeta(owner, rel string) {
	// nil 安全（判据 16）：本方法是内部工具函数，可能被零值 Service 调用。
	if s == nil || s.writeMeta == nil {
		return
	}
	tnt := s.tenant(owner)
	if tnt == nil || tnt.Root() == nil {
		return
	}
	root := tnt.Root()
	bucketRel := "user/" + rel
	if err := s.writeMeta(context.Background(), owner, root, bucketRel); err != nil {
		if s.logger != nil { // 未注入日志器（SetDeps 的 logger=nil = 未装配）时不得 panic
			s.logger.Warn("同步冲突写回：重建 sidecar 失败，已失效旧 sidecar（读侧将不校验）",
				"path", bucketRel, "error", err)
		}
		_ = root.Remove(meta.MetaPath(bucketRel))
	}
}
