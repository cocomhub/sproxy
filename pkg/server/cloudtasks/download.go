// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// download.go 是云任务 CRUD 的 HTTP 编排入口（P1-c S2a）：创建（单条/批量）、列表、
// 详情、取消、删除、恢复。
//
// 分层纪律（docs/archive/2026-10-31-cloudtasks-deps-mapping.md §4/§9.5）：
//   - owner（任务归属与可见性）由装配层从认证上下文解析后**显式传入**；本包不持有
//     ctx→actor 的键（`ActorFrom` 的 ctx key 是装配层私有）；
//   - 响应写出用包内 writeJSON（Deps 已满 8 字段，HTTP 面在包内自洽）；
//   - 行为与迁移前逐行等价：状态码、错误文案、审计动作、批量逐项结果字段一律不变
//     （由 pkg/server 的既有 HTTP 测试继续锁定）。
package cloudtasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/cloud"
	"github.com/cocomhub/sproxy/pkg/cloudfilename"
	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
)

// Service 是云任务 CRUD 的编排入口。
//
// 除 archiveUsage（归档桶占用登记，删除时按登记释放）外无状态：全部依赖经 Deps 注入，
// 适配器逐调用读取装配层当前状态（运行期替换卷集/配置即刻生效），因此可在路由注册期
// 构造一次后并发复用。
type Service struct {
	deps  Deps
	usage *archiveUsage
}

// nopAudit 是 Audit 未注入时的空实现（避免各 handler 错误/成功路径直接 nil 接口调用 panic）。
type nopAudit struct{}

func (nopAudit) Record(context.Context, string, string, string, string, string) {}

// New 构造编排入口。Logger 为 nil 时回落 slog.Default()（与装配层响应日志的缺省一致），
// Audit 为 nil 时回落空实现（审计是旁路记录，不得因未注入让动作/取消/删除端点 panic）。
func New(deps Deps) *Service {
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if deps.Audit == nil {
		deps.Audit = nopAudit{}
	}
	return &Service{deps: deps, usage: &archiveUsage{}}
}

// 响应头/文案/审计结果常量。
//
// 文案与装配层 pkg/server/errors.go 逐字一致：既有 HTTP 测试断言 message，改写即回归。
// 审计结果的**值**与 pkg/server 的 AuditResult* 同源（审计类型/常量的唯一实现处是
// pkg/audit，此处只承载值契约，不定义审计类型）。
const (
	headerContentType = httpx.HeaderContentType
	contentTypeJSON   = httpx.ContentTypeJSON

	msgInvalidRequestBody = "请求体不合法"
	msgBadRequest         = "请求体校验失败"

	auditResultSuccess = "success"
	auditResultError   = "error"
)

// writeJSON 写出 JSON 响应：委托 internal/httpjson（全仓唯一实现），告警日志仍用本服务
// 的实例日志器。此前本包持有一份与装配层 sendJSONResponse 等价的副本，现已收敛。
func (s *Service) writeJSON(w http.ResponseWriter, response any, statusCode int) {
	httpjson.SendOpt(w, statusCode, response, httpjson.Opt{Logger: s.deps.Logger})
}

// writeError 写出 `{"error": <msg>}` 形态（唯一入口：body 形状只由 internal/httpjson 定义）。
func (s *Service) writeError(w http.ResponseWriter, statusCode int, msg string) {
	httpjson.SendOpt(w, statusCode, struct {
		Error string `json:"error"`
	}{Error: msg}, httpjson.Opt{Logger: s.deps.Logger})
}

// uploadResponse 是请求体校验失败时的响应包。字段/JSON 名与装配层 UploadResponse
// 逐字一致（success / message / file_checksum），保证响应字节零变化。
type uploadResponse struct {
	Success  bool   `json:"success"`
	Message  string `json:"message"`
	Checksum string `json:"file_checksum,omitempty"`
}

// BatchTaskResult 是批量创建任务的单项结果（HTTP 响应模型）。
// 字段顺序与 JSON 名与迁移前的 pkg/server.CloudBatchTaskResult 逐字一致。
type BatchTaskResult struct {
	ID       string `json:"id"`
	Owner    string `json:"owner,omitempty"` // 任务归属（创建者 AK / API key 名；空 = 全局兼容）
	URL      string `json:"url"`
	Filename string `json:"filename"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
}

// SaveOrDefault 解析客户端 save 参数（nil = 默认 true 保留，零回归）。
//
// 导出是因为组创建（group.go）与单条/批量必须共用同一默认语义——两处各写一遍会让
// 「save 缺省保留」出现第二份事实源。
func SaveOrDefault(s *bool) bool {
	if s == nil {
		return true
	}
	return *s
}

// IsStorageFull 判断错误是否为存储配额超限（全局账本或租户 quota.Scope）。
//
// 导出理由同 SaveOrDefault：组创建的 groupErrorStatus 在 group.go，507 映射必须与
// 单条/批量同源（两个哨兵错误都认）。
func IsStorageFull(err error) bool {
	return errors.Is(err, capacity.ErrStorageFull) || errors.Is(err, quota.ErrStorageFull)
}

// ParseOffsetLimit 解析 ?offset=&limit= 查询参数。
// 解析失败（缺失或非整数）返回默认值：offset=-1（不偏移）、limit=0（返回全部）。
//
// 导出理由：组列表（group.go）与任务列表共用同一分页语义。
func ParseOffsetLimit(r *http.Request) (offset, limit int) {
	offset = -1
	limit = 0
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			offset = n
		}
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	return offset, limit
}

// ValidateCloudDownloadURL 校验下载 URL 和可选的文件名。
// 执行 scheme 检查、可选 SSRF 防护、文件名提取和路径穿越防护。
// 返回 (cleanedURL, cleanedFilename, error)。
//
// 导出理由：组创建（group.go → normalizeGroupURLs）与单条/批量三条入口必须共用同一
// 清洗规则，否则同一内容的不同拼写会在某条路径上失去去重。
func ValidateCloudDownloadURL(rawURL, rawFilename string, allowPrivate bool) (string, string, error) {
	entry := cloudfilename.Entry{URL: rawURL, Filename: rawFilename}
	if err := cloudfilename.ValidateEntry(entry); err != nil {
		return "", "", err
	}
	// SSRF 深层防护：检查 host 不解析到内部 IP（除非 allowPrivate）
	if !allowPrivate {
		if hostErr := downloader.ValidateURLHost(rawURL); hostErr != nil {
			return "", "", fmt.Errorf("unsafe URL: %w", hostErr)
		}
	}
	fn, err := cloudfilename.ResolveFilename(entry)
	if err != nil {
		return "", "", err
	}
	parsed, _ := url.Parse(rawURL)
	return parsed.String(), fn, nil
}

// validateFallbackURLs 用与主 URL 相同的校验/清洗规则处理 fallback_urls。
// 安全：备选源在主源失败时会被自动切换下载，若不在此校验即成为 SSRF/非法 scheme 绕过路径
// （旧实现直接透传 raw fallback_urls）。返回规范化后的备选列表（不含主源，主源由
// manager 的 normalizeTaskSourceList 统一 prepend）。
func validateFallbackURLs(raw []string, allowPrivate bool) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	for i, u := range raw {
		cleaned, _, err := ValidateCloudDownloadURL(u, "", allowPrivate)
		if err != nil {
			return nil, fmt.Errorf("fallback_urls[%d] 不合法: %w", i, err)
		}
		out = append(out, cleaned)
	}
	return out, nil
}

// TransferACLRejection 校验转存目标卷对 owner 的 ACL（H2/R1：防跨租户覆写）。
// transfer 为 nil 或卷放行 → 返回 ""；卷未装配/ACL 拒绝 → 返回错误文案（调用方 403）。
//
// 导出理由：组创建（group.go）与单条/批量三条入口的 ACL 判定与文案必须同源。
func TransferACLRejection(vols Volumes, owner string, transfer *cloud.TransferSpec) string {
	if transfer == nil {
		return ""
	}
	if !vols.Allowed(owner, transfer.Volume) {
		return fmt.Sprintf("转存目标卷 %q 对当前用户不可用（ACL 拒绝）", transfer.Volume)
	}
	return ""
}

// checkTransferACL 是 TransferACLRejection 在编排核心内的取用形态。
func (s *Service) checkTransferACL(owner string, transfer *cloud.TransferSpec) string {
	return TransferACLRejection(s.deps.Volumes, owner, transfer)
}

// withShareTarget 把 spx_target 参数叠加到分享 URL（已有则覆盖）。
// 设计：目标文件以 URL query 表达（而非新增任务结构字段），免改 CloudTask/去重键，
// 且不同 target 天然产生不同 URL ⇒ 云端任务去重不会把分卷 A/B 误吸收成同一任务。
func withShareTarget(rawURL, target string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return rawURL
	}
	q := u.Query()
	q.Set("spx_target", target)
	u.RawQuery = q.Encode()
	return u.String()
}

// CreateDownload 处理 POST /api/cloud/download。
func (s *Service) CreateDownload(w http.ResponseWriter, r *http.Request, owner string) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 限 1 MiB

	var req struct {
		URL      string `json:"url"`
		Filename string `json:"filename,omitempty"`
		// TargetFile 是分享内目标文件名（可选；PikPak 分享时按名选文件，分卷 A/B/C
		// 各提交一次实现"分卷全套"）。非空时叠加到 URL query（spx_target 参数）
		// 传给下载器；空 = 下载器默认选最大视频（零回归）。
		TargetFile string `json:"target_file,omitempty"`
		// Transfer 是转存目标（可选）：下载完成后把产物转存到指定卷。
		Transfer *cloud.TransferSpec `json:"transfer,omitempty"`
		// Save 是否保留 cloud 桶副本（服务端化 keep-files；默认 true 零回归）。
		// false = 任务完成（含转存）后服务端自动删除 cloud 桶文件——客户端异常
		// 也不残留，清理状态记入 CleanupStatus 供审计。
		Save *bool `json:"save,omitempty"`
		// DownloadLocal 客户端是否下载本地（链式拉取 cloud 桶文件）。false = 服务端
		// 可转存后即删。创建期真空洞校验（不下载+不转存+不保留）以此消歧。
		DownloadLocal bool `json:"download_local,omitempty"`
		// IntegrityMustPass 强制源文件完整性（语义校验失败阻断任务，不放行标记 damaged）。
		IntegrityMustPass bool `json:"integrity_must_pass,omitempty"`
		// MetaExtra 是转存产物的自定义元数据（客户端传入；仅 Transfer 非空时有意义）。
		// 转存成功后与来源信息（source=transfer/source_url/etag）合并写入目标卷 meta.Extra。
		MetaExtra map[string]any `json:"meta_extra,omitempty"`
		// ExpectedChecksum 期望产物 checksum（修复场景传目标 meta 的 sha256）；
		// 非空时下载完成、转存前必须一致，否则失败并归类 content_mismatch（→ 换源重试）。
		ExpectedChecksum string `json:"expected_checksum,omitempty"`
		// FallbackURLs 备选源（同内容多条 URL）；主源源类失败/内容不一致时自动切换。
		FallbackURLs []string `json:"fallback_urls,omitempty"`
	}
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

	cleanedURL, cleanedFilename, err := ValidateCloudDownloadURL(req.URL, req.Filename, s.deps.Tasks.AllowPrivate())
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// target_file 非空 → 叠加 spx_target 到 URL（下载器按名选分享内文件）。
	// 同分享不同 target ⇒ URL 不同 ⇒ 云端任务去重（findByURL 语义一致）不会误吸收。
	fallbackURLs, ferr := validateFallbackURLs(req.FallbackURLs, s.deps.Tasks.AllowPrivate())
	if ferr != nil {
		s.writeError(w, http.StatusBadRequest, ferr.Error())
		return
	}
	if targetFile := strings.TrimSpace(req.TargetFile); targetFile != "" {
		cleanedURL = withShareTarget(cleanedURL, targetFile)
		// 备选源切源后仍按同一目标文件选片：不叠加 spx_target 会静默下载分享内「最大文件」。
		for i := range fallbackURLs {
			fallbackURLs[i] = withShareTarget(fallbackURLs[i], targetFile)
		}
	}
	// 真空洞校验（不下载本地 + 无 transfer + save=false → 无任何产出）由 CreateTask
	// fail-closed 兜底；此处无需预检（download_local 消歧后语义完整）。
	// 转存目标卷 ACL 校验（H2/R1：防跨租户覆写）：owner 必须被目标卷 ACL 放行。
	if errMsg := s.checkTransferACL(owner, req.Transfer); errMsg != "" {
		s.writeError(w, http.StatusForbidden, errMsg)
		return
	}

	// 创建任务并启动下载。提交时文件大小未知（-1），SubmitAndStart 的同步条件
	// （totalSize > 0 且 < syncThreshold）不满足，因此恒异步执行：客户端断连后
	// 服务端继续异步下载，不阻塞 handler。
	task, err := s.deps.Tasks.SubmitAndStart("url", cleanedURL, cleanedFilename, -1, r.Context(), owner, cloud.TaskParams{Transfer: req.Transfer, DownloadLocal: req.DownloadLocal, Save: SaveOrDefault(req.Save), IntegrityMustPass: req.IntegrityMustPass, MetaExtra: req.MetaExtra, ExpectedChecksum: req.ExpectedChecksum, FallbackSources: fallbackURLs})
	if err != nil {
		// 存储不足（全局账本或租户 Scope）映射 507，其余视为 400（URL 等输入问题已提前拦截）
		if IsStorageFull(err) {
			s.writeError(w, http.StatusInsufficientStorage, err.Error())
			return
		}
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// 返回任务快照（避免并发修改 data race）
	snapshot, ok := s.deps.Tasks.SnapshotTask(task.ID, owner)
	if !ok {
		s.writeError(w, http.StatusInternalServerError, "task created but not found")
		return
	}
	s.writeJSON(w, snapshot, http.StatusOK)
}

// CreateBatchDownload 处理 POST /api/cloud/download/batch。
// 批量创建下载任务，始终异步执行。部分失败不中断，每项返回独立结果。
func (s *Service) CreateBatchDownload(w http.ResponseWriter, r *http.Request, owner string) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 限 1 MiB

	var req struct {
		URLs []cloudfilename.Entry `json:"urls"`
		// Transfer 批量转存目标（apply 到每个条目；逐条目可经 Entry 扩展覆盖）。
		Transfer *cloud.TransferSpec `json:"transfer,omitempty"`
		// Save 批量保存 cloud 桶副本（同单条语义；nil = 默认 true）。
		Save *bool `json:"save,omitempty"`
		// DownloadLocal 批量：客户端是否下载本地（同单条语义）。
		DownloadLocal bool `json:"download_local,omitempty"`
		// IntegrityMustPass 强制源文件完整性（同单条语义；batch 统一 apply）。
		IntegrityMustPass bool `json:"integrity_must_pass,omitempty"`
		// MetaExtra 批量转存自定义元数据（同单条语义；batch 统一 apply 到每个条目）。
		MetaExtra map[string]any `json:"meta_extra,omitempty"`
		// ExpectedChecksum 批量期望产物 checksum（同单条语义；2026-11-24 补齐——
		// 此前 batch 端点未解析，CLI `submit` 传的期望值被静默丢弃 ⇒ 错误期望值仍判 completed）。
		ExpectedChecksum string `json:"expected_checksum,omitempty"`
		// FallbackURLs 批量备选源（同单条语义）。
		FallbackURLs []string `json:"fallback_urls,omitempty"`
	}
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
		s.writeError(w, http.StatusBadRequest, fmt.Sprintf("maximum %d URLs per batch", maxBatch))
		return
	}

	fallbackURLs, ferr := validateFallbackURLs(req.FallbackURLs, s.deps.Tasks.AllowPrivate())
	if ferr != nil {
		s.writeError(w, http.StatusBadRequest, ferr.Error())
		return
	}
	// 批量转存目标卷 ACL 统一校验（R1：此前 batch 路径漏检，CLI 链式主路径可跨租户转存）。
	if errMsg := s.checkTransferACL(owner, req.Transfer); errMsg != "" {
		s.writeError(w, http.StatusForbidden, errMsg)
		return
	}

	results := make([]BatchTaskResult, 0, len(req.URLs))
	for _, entry := range req.URLs {
		cleanedURL, cleanedFilename, err := ValidateCloudDownloadURL(entry.URL, entry.Filename, s.deps.Tasks.AllowPrivate())
		if err != nil {
			// 校验失败阶段：返回用户原始 URL/Filename（此时尚无规范化值）
			results = append(results, BatchTaskResult{
				URL:      entry.URL,
				Filename: entry.Filename,
				Status:   "failed",
				Error:    err.Error(),
			})
			continue
		}

		// 批量始终异步：nil context。transfer/save/download_local 批量统一 apply；
		// 真空洞（不下载+无 transfer+save=false）由 CreateTask fail-closed 拒绝。
		task, taskErr := s.deps.Tasks.SubmitAndStart("url", cleanedURL, cleanedFilename, -1, nil, owner, cloud.TaskParams{Transfer: req.Transfer, DownloadLocal: req.DownloadLocal, Save: SaveOrDefault(req.Save), IntegrityMustPass: req.IntegrityMustPass, MetaExtra: req.MetaExtra, ExpectedChecksum: req.ExpectedChecksum, FallbackSources: fallbackURLs})
		if taskErr != nil {
			results = append(results, BatchTaskResult{
				URL:      cleanedURL,
				Filename: cleanedFilename,
				Status:   "failed",
				Error:    taskErr.Error(),
			})
			continue
		}
		// 使用快照避免并发读写 data race
		snapshot, ok := s.deps.Tasks.SnapshotTask(task.ID, owner)
		if !ok {
			results = append(results, BatchTaskResult{
				URL:      cleanedURL,
				Filename: cleanedFilename,
				Status:   "failed",
				Error:    "task created but not found",
			})
			continue
		}
		// 成功项 URL 使用规范化值，与 GET /api/cloud/tasks/{id} 的详情一致
		results = append(results, BatchTaskResult{
			ID:       snapshot.ID,
			Owner:    snapshot.Owner,
			URL:      cleanedURL,
			Filename: cleanedFilename,
			Status:   snapshot.Status,
		})
	}

	s.writeJSON(w, map[string][]BatchTaskResult{"tasks": results}, http.StatusOK)
}

// ListTasks 处理 GET /api/cloud/tasks。
// 返回 {tasks, total} 容器；total 为按 status 过滤后的任务总数（不受分页影响）。
func (s *Service) ListTasks(w http.ResponseWriter, r *http.Request, owner string) {
	filter, ferr := parseTaskListFilter(r)
	if ferr != nil {
		s.writeError(w, http.StatusBadRequest, ferr.Error())
		return
	}
	status, q := filter.Status, filter.Q
	offset, limit := filter.Offset, filter.Limit
	var tasks []*cloud.CloudTask
	var total int
	var counts map[string]int
	if qr, ok := s.deps.Tasks.(TaskQuerier); ok {
		tasks, total = qr.QueryTasks(filter, owner)
		counts = qr.VolumeCounts(filter, owner)
	} else if filter.Volume == "" && !filter.UnknownSize && filter.MinSize <= 0 && filter.MaxSize <= 0 {
		// 只有 q/status 的形态走既有路径（向后兼容，测试替身零改动）。
		if q == "" {
			tasks, total = s.deps.Tasks.ListTasks(status, offset, limit, owner)
		} else if searcher, ok2 := s.deps.Tasks.(TaskSearcher); ok2 {
			tasks, total = searcher.SearchTasks(q, status, offset, limit, owner)
		} else {
			tasks, total = searchTasksFallback(s.deps.Tasks, q, status, offset, limit, owner)
		}
	} else {
		// 替身未实现 TaskQuerier：**不假装筛选生效** —— 明说该能力不可用（fail-closed）。
		s.writeError(w, http.StatusNotImplemented, "该服务端不支持按卷/大小筛选任务（缺少 TaskQuerier 能力）")
		return
	}
	// 列表**不返回进度采样**（每任务最多 240 点，会把列表响应放大一个数量级）；
	// 进度按需经 GET /api/cloud/tasks/{id}/progress 增量拉取。
	for i := range tasks {
		if tasks[i] != nil {
			tasks[i].Progress = nil
			tasks[i].Actions = cloud.PlanTaskActions(tasks[i])
		}
	}
	if tasks == nil {
		tasks = []*cloud.CloudTask{} // 空集合是 `[]`，不是 `null`
	}
	body := map[string]any{"tasks": tasks, "total": total}
	// `volume_counts` 让卷筛选条显示**真实**计数（服务端全量统计、忽略卷过滤本身）。
	// 只有实现 TaskQuerier 时才有 —— 前端据此决定是否显示计数（不显示空对象冒充 0）。
	if counts != nil {
		body["volume_counts"] = counts
	}
	s.writeJSON(w, body, http.StatusOK)
}

// parseTaskListFilter 解析 GET /api/cloud/tasks 的过滤/排序/分页参数：
// 非法体积区间参数显式报错（不静默回落不过滤造成假筛选）。
func parseTaskListFilter(r *http.Request) (cloud.TaskFilter, error) {
	q := r.URL.Query()
	minSize, minErr := parseSizeFilterParam("min_size", q.Get("min_size"))
	if minErr != nil {
		return cloud.TaskFilter{}, minErr
	}
	maxSize, maxErr := parseSizeFilterParam("max_size", q.Get("max_size"))
	if maxErr != nil {
		return cloud.TaskFilter{}, maxErr
	}
	status := strings.TrimSpace(q.Get("status"))
	if !validTaskListStatus(status) {
		return cloud.TaskFilter{}, fmt.Errorf("未知的 status 过滤值（合法值：pending|downloading|completed|failed|cancelled|damaged）")
	}
	offset, limit := ParseOffsetLimit(r)
	return cloud.TaskFilter{
		Q:           strings.TrimSpace(q.Get("q")),
		Status:      status,
		Volume:      strings.TrimSpace(q.Get("vol")),
		MinSize:     minSize,
		MaxSize:     maxSize,
		UnknownSize: q.Get("unknown_size") == "1" || strings.EqualFold(q.Get("unknown_size"), "true"),
		Since:       parseSinceParam(q.Get("since")),
		Sort:        strings.TrimSpace(q.Get("sort")),
		Order:       strings.TrimSpace(q.Get("order")),
		Offset:      offset,
		Limit:       limit,
	}, nil
}

// validTaskListStatus 校验 status 过滤闭集（空 = 任意；damaged 为完整性校验失败子集）。
func validTaskListStatus(status string) bool {
	switch status {
	case "", "pending", "downloading", "completed", "failed", "cancelled", "damaged":
		return true
	}
	return false
}

// parseSinceParam 解析 since（unix 秒）：缺失/非法/非正 ⇒ 零值 time.Time（不设时间过滤，
// 与 TaskFilter「Since 非零时才过滤」契约一致；不能返回 1970，否则零 UpdatedAt 记录会被滤掉）。
func parseSinceParam(raw string) time.Time {
	sec := parseInt64Param(raw)
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

// parseSizeFilterParam 解析体积区间过滤参数：空 = 0（不过滤）；显式非法/负数报错。
// 不能像 parseInt64Param 那样静默回落 0——调用方会以为 min_size/max_size 已生效，
// 实际拿到未过滤结果（假筛选）。
func parseSizeFilterParam(name, raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("%s 必须为非负整数（收到 %q）", name, raw)
	}
	return v, nil
}

// parseInt64Param 解析可选的 int64 查询参数（空/非法 ⇒ 0，由调用方按"未设置"处理）。
func parseInt64Param(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// searchTasksFallback 在未实现 TaskSearcher 时按同一口径过滤（仅供测试替身/降级路径）。
//
// 语义必须与 `cloud.CloudDownloadManager.SearchTasks` 一致：先过滤，再按同一 offset/limit
// 切片，`total` 返回**匹配总数**。
func searchTasksFallback(t Tasks, q, status string, offset, limit int, owner string) ([]*cloud.CloudTask, int) {
	all, _ := t.ListTasks(status, 0, 0, owner)
	needle := strings.ToLower(q)
	var matched []*cloud.CloudTask
	for _, task := range all {
		if task == nil {
			continue
		}
		hay := strings.ToLower(task.Filename + " " + task.ID + " " + task.URL + " " + task.Status)
		if strings.Contains(hay, needle) {
			matched = append(matched, task)
		}
	}
	total := len(matched)
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return nil, total
	}
	end := offset + limit
	if limit <= 0 || end > total {
		end = total
	}
	return matched[offset:end], total
}

// GetTask 处理 GET /api/cloud/tasks/{id}。
func (s *Service) GetTask(w http.ResponseWriter, r *http.Request, owner string) {
	id := r.PathValue("id")
	task, ok := s.deps.Tasks.SnapshotTask(id, owner)
	if !ok {
		s.writeError(w, http.StatusNotFound, cloud.ErrTaskNotFound.Error())
		return
	}
	task.Actions = cloud.PlanTaskActions(task)
	s.writeJSON(w, task, http.StatusOK)
}

// GetTaskProgress 处理 GET /api/cloud/tasks/{id}/progress?since=<unix 秒>。
//
// 增量返回进度采样（`since` 之后），供 v2 页面画速率曲线：客户端只拉新增点，
// 避免每次全量传输（单任务最多 progressSampleCap 点）。
func (s *Service) GetTaskProgress(w http.ResponseWriter, r *http.Request, owner string) {
	id := r.PathValue("id")
	task, ok := s.deps.Tasks.SnapshotTask(id, owner)
	if !ok {
		s.writeError(w, http.StatusNotFound, cloud.ErrTaskNotFound.Error())
		return
	}
	var since time.Time
	if raw := r.URL.Query().Get("since"); raw != "" {
		sec, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "invalid since（需要 unix 秒）")
			return
		}
		since = time.Unix(sec, 0).UTC()
	}
	s.writeJSON(w, map[string]any{
		"task_id":  task.ID,
		"status":   task.Status,
		"samples":  task.ProgressSince(since),
		"now":      time.Now().UTC().Unix(),
		"capacity": 240,
	}, http.StatusOK)
}

// TaskActioner 是**可选能力**（细粒度人工处理）：不扩 Tasks 主接口——
// 主接口方法数受门禁约束（只减不增），且扩接口会破坏所有测试替身。
type TaskActioner interface {
	ApplyTaskAction(id string, action cloud.TaskAction, owner string) (*cloud.CloudTask, error)
	// ApplyTaskActionRequest 支持需要额外参数的动作（retry_from_url 的 url）。
	ApplyTaskActionRequest(id string, req cloud.TaskActionRequest, owner string) (*cloud.CloudTask, error)
}

// decodeTaskActionBody 严格解析任务动作请求体（单条/批量共用）：未知字段/尾部多余内容 400，
// http.MaxBytesReader 限长，并读至 EOF 触发 SproxySig bodyValidator 的请求体哈希校验。
func (s *Service) decodeTaskActionBody(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		s.writeError(w, http.StatusBadRequest, "invalid json: 请求体含多余内容")
		return false
	}
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return false
	}
	return true
}

// ApplyTaskAction 处理 POST /api/cloud/tasks/{id}/actions（body: {"action": "..."}）。
//
// 动作（用户 2026-11-26）：retry_download（退回下载阶段续传）/ retry_transfer（仅重做转存）/
// rotate_source（换备选源重下）/ discard_partial（清残留重下）。返回动作提交后的任务快照。
func (s *Service) ApplyTaskAction(w http.ResponseWriter, r *http.Request, owner string) {
	id := r.PathValue("id")
	var body struct {
		Action string `json:"action"`
		URL    string `json:"url"`
	}
	if !s.decodeTaskActionBody(w, r, 1<<16, &body) {
		return
	}
	action, rawURL, aerr := s.parseTaskAction(body.Action, body.URL)
	if aerr != nil {
		s.writeError(w, http.StatusBadRequest, aerr.Error())
		return
	}
	// 可选能力（不扩 Tasks 主接口）：方法数门禁只减不增，且扩主接口会破坏所有测试替身。
	act, ok := s.deps.Tasks.(TaskActioner)
	if !ok {
		s.writeError(w, http.StatusNotImplemented, "当前装配不支持任务动作")
		return
	}
	task, err := act.ApplyTaskActionRequest(id, cloud.TaskActionRequest{Action: action, URL: rawURL}, owner)
	if err != nil {
		// **按哨兵判定，不按文案**（文案本地化后仍要 404）。
		status := httpx.StatusForError(err, cloud.ErrTaskNotFound, cloud.ErrGroupNotFound)
		s.deps.Audit.Record(r.Context(), "cloud_task_action", "task", id, auditResultError, err.Error())
		s.writeError(w, status, err.Error())
		return
	}
	// 业务审计（R35-b）：动作改变任务执行路径，必须留痕（含动作名）。
	s.deps.Audit.Record(r.Context(), "cloud_task_action", "task", id, auditResultSuccess, string(action))
	s.writeJSON(w, map[string]any{"success": true, "action": action, "task": task}, http.StatusOK)
}

// parseTaskAction 解析并校验动作参数（`retry_from_url` 的 URL 走与创建相同的 SSRF/清洗规则）。
func (s *Service) parseTaskAction(rawAction, rawURL string) (cloud.TaskAction, string, error) {
	action, err := cloud.ParseTaskAction(rawAction)
	if err != nil {
		return "", "", err
	}
	if action != cloud.TaskActionRetryFromURL {
		return action, "", nil
	}
	if rawURL == "" {
		return "", "", fmt.Errorf("retry_from_url 需要提供 url")
	}
	cleaned, _, verr := ValidateCloudDownloadURL(rawURL, "", s.deps.Tasks.AllowPrivate())
	if verr != nil {
		return "", "", fmt.Errorf("unsafe URL: %w", verr)
	}
	return action, cleaned, nil
}

// ApplyTaskActionsBatch 处理 POST /api/cloud/tasks/actions/batch：
// body `{action, url?, ids:[...]}`，逐项执行并返回逐项结果（串行，上限 maxBatchActions）。
//
// 为什么需要：批量修复场景（一次几十个失败任务）逐个点动作不现实；串行执行避免瞬间打满下载槽。
func (s *Service) ApplyTaskActionsBatch(w http.ResponseWriter, r *http.Request, owner string) {
	const maxBatchActions = 50
	var body struct {
		Action string   `json:"action"`
		URL    string   `json:"url"`
		IDs    []string `json:"ids"`
	}
	if !s.decodeTaskActionBody(w, r, 1<<20, &body) {
		return
	}
	if len(body.IDs) == 0 {
		s.writeError(w, http.StatusBadRequest, "ids 不能为空")
		return
	}
	if len(body.IDs) > maxBatchActions {
		s.writeError(w, http.StatusBadRequest, fmt.Sprintf("单次最多 %d 个任务", maxBatchActions))
		return
	}
	action, rawURL, aerr := s.parseTaskAction(body.Action, body.URL)
	if aerr != nil {
		s.writeError(w, http.StatusBadRequest, aerr.Error())
		return
	}
	act, ok := s.deps.Tasks.(TaskActioner)
	if !ok {
		s.writeError(w, http.StatusNotImplemented, "当前装配不支持任务动作")
		return
	}
	results := make([]map[string]any, 0, len(body.IDs))
	okCount := 0
	for _, id := range body.IDs {
		task, err := act.ApplyTaskActionRequest(id, cloud.TaskActionRequest{Action: action, URL: rawURL}, owner)
		if err != nil {
			s.deps.Audit.Record(r.Context(), "cloud_task_action", "task", id, auditResultError, err.Error())
			results = append(results, map[string]any{"task_id": id, "ok": false, "error": err.Error()})
			continue
		}
		s.deps.Audit.Record(r.Context(), "cloud_task_action", "task", id, auditResultSuccess, string(action))
		okCount++
		results = append(results, map[string]any{"task_id": id, "ok": true, "task": task})
	}
	s.writeJSON(w, map[string]any{
		"success": okCount == len(body.IDs), "action": action,
		"succeeded": okCount, "failed": len(body.IDs) - okCount, "results": results,
	}, http.StatusOK)
}

// CancelTask 处理 POST /api/cloud/tasks/{id}/cancel。
func (s *Service) CancelTask(w http.ResponseWriter, r *http.Request, owner string) {
	id := r.PathValue("id")
	if err := s.deps.Tasks.CancelTask(id, owner); err != nil {
		// **按哨兵判定，不按文案**（文案一改即静默退化成 400）。
		status := httpx.StatusForError(err, cloud.ErrTaskNotFound)
		s.deps.Audit.Record(r.Context(), "cloud_cancel", "task", id, auditResultError, err.Error())
		s.writeError(w, status, err.Error())
		return
	}
	s.deps.Audit.Record(r.Context(), "cloud_cancel", "task", id, auditResultSuccess, "")
	s.writeJSON(w, map[string]string{"status": "cancelled"}, http.StatusOK)
}

// DeleteTask 处理 DELETE /api/cloud/tasks/{id}。
func (s *Service) DeleteTask(w http.ResponseWriter, r *http.Request, owner string) {
	id := r.PathValue("id")
	// 删除前拍快照：删除会连 cloud 桶产物一起清掉（转存到卷的副本不受影响），
	// 审计里必须留下「删了什么、当时在哪」——否则事后无法回答"文件最后在哪、保存了吗"
	// （2026-12-01 用户实测提问）。
	detail := ""
	if snap, ok := s.deps.Tasks.SnapshotTask(id, owner); ok && snap != nil {
		detail = cloudDeleteAuditDetail(snap)
	}
	if err := s.deps.Tasks.DeleteTask(id, owner); err != nil {
		s.deps.Audit.Record(r.Context(), "cloud_delete", "task", id, auditResultError, err.Error())
		s.writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.deps.Audit.Record(r.Context(), "cloud_delete", "task", id, auditResultSuccess, detail)
	// （历史坑）此处曾额外记一条 `cloud_group_delete`，object 是**任务 ID** ✗：
	// 既误导取证（任务删除被当成组删除），又让真正的组删除无痕。已移入组删除入口。
	s.writeJSON(w, map[string]string{"status": "deleted"}, http.StatusOK)
}

// ResumeTask 处理 POST /api/cloud/tasks/{id}/resume。
func (s *Service) ResumeTask(w http.ResponseWriter, r *http.Request, owner string) {
	id := r.PathValue("id")
	s.handleResume(w, r, cloud.ErrTaskNotFound, func(ctx context.Context, force bool) error {
		return s.deps.Tasks.ResumeTask(id, force, owner)
	})
}

// cloudDeleteAuditDetail 生成删除审计的取证摘要（JSON，超长截断）：文件名/大小/当时状态/
// 转存目标（**删除任务不会删卷里的转存副本**）/ 产物是否已被保留策略清理。
func cloudDeleteAuditDetail(t *cloud.CloudTask) string {
	if t == nil {
		return ""
	}
	transfer := ""
	if t.Transfer != nil {
		transfer = t.Transfer.Volume + ":" + t.Transfer.Path
	}
	payload := map[string]any{
		"file":              t.Filename,
		"size":              t.TotalSize,
		"status":            t.Status,
		"transfer":          transfer,
		"saved_in_volume":   transfer != "",
		"artifacts_removed": t.ArtifactsRemoved,
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	const maxDetail = 512
	if len(b) > maxDetail {
		return string(b[:maxDetail]) + "…"
	}
	return string(b)
}
