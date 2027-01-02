// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// group.go 是云任务组（group）的 HTTP 编排入口（P1-c S2b）：创建、列表、详情、
// 取消、删除、恢复。
//
// 分层纪律与 download.go 相同（docs/archive/2026-10-31-cloudtasks-deps-mapping.md
// §4/§9.5）：owner 由装配层解析后显式传入；响应写出用包内 writeJSON；行为与迁移前
// 逐行等价（状态码、错误文案、审计动作一律不变，由 pkg/server 的既有 HTTP 测试锁定）。
//
// 组归档产物的清理（DeleteGroupArchive）随 S3c 迁入本包（transfer.go）：归档名落 archive 桶
// 的走 DeleteCloudArchive（按登记释放），外部卷转存 URL 的按卷可信 FS 删除并同源释放配额。
package cloudtasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/cloud"
	"github.com/cocomhub/sproxy/pkg/cloudfilename"
)

// msgGroupNotFound 与装配层 pkg/server/errors.go 的同名文案逐字一致（既有测试断言 message）。
const msgGroupNotFound = "任务组不存在"

// cloudGroupCreateRequest 是组创建请求体（字段顺序与 JSON 名与迁移前逐字一致）。
type cloudGroupCreateRequest struct {
	Name string                `json:"name"`
	URLs []cloudfilename.Entry `json:"urls"`
	// C1：组级三参（transfer/save/download_local）——与服务端单条/批量入口对齐。
	// 组内每个子任务均按此参数创建（曾硬编码 Save:true + 无 transfer，组链三参
	// 最后一跳被丢弃：--transfer-volume 对组无效果且静默做错）。
	Transfer      *cloud.TransferSpec `json:"transfer,omitempty"`
	Save          *bool               `json:"save,omitempty"`
	DownloadLocal bool                `json:"download_local,omitempty"`
	// IntegrityMustPass 强制源文件完整性（同单条语义；组内每个子任务）。
	IntegrityMustPass bool `json:"integrity_must_pass,omitempty"`
}

// CreateGroup 处理 POST /api/cloud/groups。
func (s *Service) CreateGroup(w http.ResponseWriter, r *http.Request, owner string) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MiB

	var req cloudGroupCreateRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		s.writeError(w, http.StatusBadRequest, msgInvalidRequestBody)
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		s.writeJSON(w, uploadResponse{Success: false, Message: msgBadRequest}, http.StatusBadRequest)
		return
	}
	// I-3：读完全部 body 触发 bodyValidator EOF 哈希校验（Decode 不读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		s.writeJSON(w, uploadResponse{Success: false, Message: msgBadRequest}, http.StatusBadRequest)
		return
	}
	if len(req.URLs) == 0 {
		s.writeError(w, http.StatusBadRequest, "urls is required")
		return
	}
	if maxBatch := s.deps.Tasks.MaxBatchURLs(); len(req.URLs) > maxBatch {
		s.writeError(w, http.StatusBadRequest, fmt.Sprintf("maximum %d URLs per group", maxBatch))
		return
	}
	// 转存目标卷 ACL 校验（H2/R1：防跨租户覆写）：owner 必须被目标卷 ACL 放行。
	// 与单条/批量路径一致（组内每个子任务转存同目标卷）。
	if errMsg := s.checkTransferACL(owner, req.Transfer); errMsg != "" {
		s.writeError(w, http.StatusForbidden, errMsg)
		return
	}

	// 校验并规范化 URL：必须把规范化后的 URL/Filename 传给 CreateGroup，与单条/
	// 批量路径保持一致——否则同一内容的不同拼写（如 http://host/a 与 http://host/a/）
	// 在单条路径会被去重、在组路径会生成两个下载，组内文件名冲突判定也基于未
	// 规范化的值，导致与 UI/CLI 本地预检偶发不一致。
	normalized, nerr := normalizeGroupURLs(req.URLs, s.deps.Tasks.AllowPrivate())
	if nerr != nil {
		s.writeError(w, http.StatusBadRequest, nerr.Error())
		return
	}

	group, err := s.deps.Groups.SubmitAndStartGroup(req.Name, normalized, owner, cloud.TaskParams{Transfer: req.Transfer, DownloadLocal: req.DownloadLocal, Save: SaveOrDefault(req.Save), IntegrityMustPass: req.IntegrityMustPass})
	if err != nil {
		s.writeError(w, groupErrorStatus(err), err.Error())
		return
	}
	// 返回快照副本：SubmitAndStartGroup 返回的指针与 m.groups 共享，下载 goroutine
	// 可能在 json.Marshal 期间并发写组状态字段（UpdateGroupStatus），需副本隔离防 data race。
	s.deps.Audit.Record(r.Context(), "cloud_group_create", "task", group.ID, auditResultSuccess,
		"urls="+fmt.Sprintf("%d", len(normalized)))
	snapshot, ok := s.deps.Groups.GetGroup(group.ID, owner)
	if !ok {
		s.writeError(w, http.StatusInternalServerError, "group created but not found")
		return
	}
	s.writeJSON(w, snapshot, http.StatusOK)
}

// normalizeGroupURLs 校验并规范化组内每个 URL（单条/批量同款规则），返回规范化条目或错误。
// 抽离 CreateGroup 控制 gocognit（gocognit=15 门禁）。
func normalizeGroupURLs(urls []cloudfilename.Entry, allowPrivate bool) ([]cloudfilename.Entry, error) {
	normalized := make([]cloudfilename.Entry, len(urls))
	for i, entry := range urls {
		cleanedURL, cleanedFilename, err := ValidateCloudDownloadURL(entry.URL, entry.Filename, allowPrivate)
		if err != nil {
			return nil, err
		}
		normalized[i] = cloudfilename.Entry{URL: cleanedURL, Filename: cleanedFilename}
	}
	return normalized, nil
}

// groupErrorStatus 把组创建错误映射为 HTTP 状态码（与单条/批量路径一致；未知错误 → 500）。
func groupErrorStatus(err error) int {
	// **全部按哨兵判定，不按文案**（2026-12-03）：此前这里是 `strings.Contains(err.Error(),
	// "语义空洞")` 之类 —— 文案一改（本地化/润色）就静默退化成 500，而且测试会红在错误的地方。
	switch {
	case errors.Is(err, cloud.ErrFilenameConflict) || errors.Is(err, cloud.ErrDuplicateURL):
		// 客户端输入错误 → 409（不是服务端故障）
		return http.StatusConflict
	case IsStorageFull(err):
		return http.StatusInsufficientStorage
	case errors.Is(err, cloud.ErrNoOutput), // 无任何产出（save=false + 不下载 + 无转存）
		errors.Is(err, cloud.ErrVolumeNotAssembled),
		errors.Is(err, cloud.ErrVolumeProtocolUndeclared),
		errors.Is(err, cloud.ErrSecretsVolumeTarget):
		// 输入/配置错误 → 400
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

// GetGroup 处理 GET /api/cloud/groups/{id}。
func (s *Service) GetGroup(w http.ResponseWriter, r *http.Request, owner string) {
	id := r.PathValue("id")

	// 审查 Minor 2：先 GetGroup 校验 owner 可见性（跨 owner 立即 404，不对不可见资源
	// 执行 UpdateGroupStatus 写操作，消除计时侧信道），通过后再刷新状态并二次 GetGroup
	// 取最新快照。
	if _, ok := s.deps.Groups.GetGroup(id, owner); !ok {
		s.writeError(w, http.StatusNotFound, msgGroupNotFound)
		return
	}
	s.deps.Groups.UpdateGroupStatus(id)
	group, ok := s.deps.Groups.GetGroup(id, owner)
	if !ok {
		s.writeError(w, http.StatusNotFound, msgGroupNotFound)
		return
	}

	// 获取组详情时一并返回子任务（仅对请求者可见的子任务，IDOR 防护）。
	// 批量快照走领域 API（domain 侧一次持锁 + 同一 ownerVisible 规则），装配层不触碰
	// 领域内部状态。
	tasks := s.deps.Tasks.SnapshotTasks(group.TaskIDs, owner)

	s.writeJSON(w, map[string]any{
		"group": group,
		"tasks": tasks,
	}, http.StatusOK)
}

// ListGroups 处理 GET /api/cloud/groups。
// 返回 {groups, total} 容器；total 为按 status 过滤后的组总数（不受分页影响）。
func (s *Service) ListGroups(w http.ResponseWriter, r *http.Request, owner string) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if !validGroupListStatus(status) {
		s.writeError(w, http.StatusBadRequest,
			"未知的 status 过滤值（合法值：pending|downloading|running|completed|failed|cancelled）")
		return
	}
	offset, limit := ParseOffsetLimit(r)
	// 先刷新所有可见组的最新状态，再按 status 过滤返回。否则只刷新"当前已处于该状态"
	// 的组，刚转换到目标状态的组会被过滤查询漏掉，客户端看到的状态滞后。
	allGroups, _ := s.deps.Groups.ListGroups("", -1, 0, owner)
	for _, g := range allGroups {
		s.deps.Groups.UpdateGroupStatus(g.ID)
	}
	// total 需按同 status 过滤后的总数计算（ListGroups 内部过滤后统计）
	groups, total := s.deps.Groups.ListGroups(status, offset, limit, owner)
	if groups == nil {
		groups = []*cloud.CloudTaskGroup{} // 空集合是 `[]`，不是 `null`
	}
	s.writeJSON(w, map[string]any{"groups": groups, "total": total}, http.StatusOK)
}

// validGroupListStatus 校验组列表 status 过滤闭集（空 = 任意；running 为兼容旧客户端值）。
func validGroupListStatus(status string) bool {
	switch status {
	case "", "pending", "downloading", "running", "completed", "failed", "cancelled":
		return true
	}
	return false
}

// CancelGroup 处理 POST /api/cloud/groups/{id}/cancel。
func (s *Service) CancelGroup(w http.ResponseWriter, r *http.Request, owner string) {
	id := r.PathValue("id")
	if err := s.deps.Groups.CancelGroup(id, owner); err != nil {
		status := httpx.StatusForError(err, cloud.ErrGroupNotFound)
		s.writeError(w, status, err.Error())
		return
	}
	s.writeJSON(w, map[string]string{"status": "cancelled"}, http.StatusOK)
}

// DeleteGroup 处理 DELETE /api/cloud/groups/{id}。
// P5：组删除时联动清理组归档文件并释放 archive 桶 Scope（防孤儿归档虚高占用）。
func (s *Service) DeleteGroup(w http.ResponseWriter, r *http.Request, owner string) {
	id := r.PathValue("id")
	// 先取组快照（含 ArchiveFile），DeleteGroup 后组对象已从 map 移除无法再查。
	var archiveFile string
	if g, ok := s.deps.Groups.GetGroup(id, owner); ok {
		archiveFile = g.ArchiveFile
	}
	if err := s.deps.Groups.DeleteGroup(id, owner); err != nil {
		status := httpx.StatusForError(err, cloud.ErrGroupNotFound)
		s.deps.Audit.Record(r.Context(), "cloud_group_delete", "task", id, auditResultError, err.Error())
		s.writeError(w, status, err.Error())
		return
	}
	s.deps.Audit.Record(r.Context(), "cloud_group_delete", "task", id, auditResultSuccess, "")
	// 组归档文件联动删除（桶归档名或外部卷转存 URL）。失败仅记日志
	// （组删除已完成，归档残留由周期扫描校准兜底；不把归档清理失败当作组删除失败）。
	if archiveFile != "" {
		if aErr := s.DeleteGroupArchive(owner, archiveFile); aErr != nil {
			s.deps.Logger.Warn("删除组归档失败（残留由周期扫描校准）", "group_id", id, "archive", archiveFile, "error", aErr)
		}
	}
	s.writeJSON(w, map[string]string{"status": "deleted"}, http.StatusOK)
}

// ResumeGroup 处理 POST /api/cloud/groups/{id}/resume。
func (s *Service) ResumeGroup(w http.ResponseWriter, r *http.Request, owner string) {
	id := r.PathValue("id")
	s.handleResume(w, r, cloud.ErrGroupNotFound, func(ctx context.Context, force bool) error {
		return s.deps.Groups.ResumeGroup(id, force, owner)
	})
}

// resumeRequestBody 是「恢复」类端点的请求体（当前只有 force）。
type resumeRequestBody struct {
	Force bool `json:"force"`
}

// parseResumeRequest 解析「恢复」类端点的公共入参（task / group 共用）。
//
// 收敛理由（2026-12-05，dupl 检出）：`ResumeTask` 与 `ResumeGroup` 此前各自重复
// 「取 PathValue("id") + MaxBytesReader(1 KiB) + 解析 {force}」共 6 行。
// 体积上限 1 KiB 是刻意的小额度（该端点只接受一个布尔）。
// 请求体可选（空体等价 {}），但非空必须严格解析：畸形 JSON / 未知字段 / 尾部多余内容
// 均返回 400 且不执行恢复（畸形请求不得静默按 force=false 触发状态变更）。
func parseResumeRequest(w http.ResponseWriter, r *http.Request) (string, resumeRequestBody, error) {
	var req resumeRequestBody
	id := r.PathValue("id")
	r.Body = http.MaxBytesReader(w, r.Body, 1<<10) // 1 KiB
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		if errors.Is(err, io.EOF) { // 空体允许：默认 force=false
			return id, req, nil
		}
		return id, req, errors.New(msgInvalidRequestBody)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return id, req, errors.New(msgInvalidRequestBody)
	}
	return id, req, nil
}
