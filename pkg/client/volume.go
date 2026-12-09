// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// volume.go 提供 FileClient 的卷上下文支持（多卷服务端；单卷/无卷服务端零回归）。
//
// 设计（零值 = auto）：
//   - FileClient.Volume 是可选的「卷上下文」，零值（空串）表示 auto——请求不携带 volume 参数，
//     服务端按默认路由 / 跨卷定位（与旧版行为完全一致）；
//   - 非空时，upload/download/list/stat/delete/rename/分块路径在请求中附加 volume 参数，
//     把操作限定到指定卷（显式深入能力，向后兼容）。
//   - Volumes() / MoveVolume() 分别对应服务端 GET /api/volumes 与 POST /api/volumes/move。
package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

// VolumeInfo 是 GET /api/volumes 返回的单个卷描述（仅 owner 允许卷；allowed 恒 true）。
type VolumeInfo struct {
	Name     string `json:"name"`
	Mode     string `json:"mode"`     // 卷 ACL 模式（allow|deny）
	Capacity int64  `json:"capacity"` // 卷容量上限（0 = 不限）
	Usage    int64  `json:"usage"`    // 卷容量池当前已用字节
	Allowed  bool   `json:"allowed"`  // owner 是否允许使用
}

// WithVolume 设置 FileClient 的默认卷上下文（空 = auto，请求不携带 volume 参数）。
// 多卷服务端下可用它把后续操作限定到指定卷；单卷服务端忽略该上下文（无卷语义）。
func WithVolume(name string) Option {
	return func(c *FileClient) {
		c.volume = name
	}
}

// Volume 返回当前卷上下文（空 = auto）。
func (c *FileClient) Volume() string { return c.volume }

// SetVolume 修改 FileClient 的卷上下文（空 = auto）。
//
// 适用场景：同一客户端在多次请求间切换卷（如 mv 跨卷两步走）；调用方须自行保证
// 不在并发请求中途修改该值。缺省用法（NewFileClient + WithVolume 构造期设定）无需本方法。
func (c *FileClient) SetVolume(name string) { c.volume = name }

// appendVolumeQuery 把卷上下文作为 volume 参数写入 q（空上下文不写入——auto）。
func (c *FileClient) appendVolumeQuery(q url.Values) {
	if c.volume != "" {
		q.Set("volume", c.volume)
	}
}

// volumeQueryPart 返回可拼接到 URL 末尾的卷参数段（&volume=<name>）；空上下文返回 ""。
func (c *FileClient) volumeQueryPart() string {
	if c.volume == "" {
		return ""
	}
	return "&volume=" + url.QueryEscape(c.volume)
}

// Volumes 获取当前 owner 可见的卷列表（GET /api/volumes）。
// 服务端按 owner ACL 过滤，列表内卷 owner 均有权限；卷未装配（无卷语义）返回空列表。
func (c *FileClient) Volumes(ctx context.Context) ([]VolumeInfo, error) {
	var out struct {
		Volumes []VolumeInfo `json:"volumes"`
	}
	if err := c.doJSON(ctx, "GET", "/api/volumes", nil, &out); err != nil {
		return nil, fmt.Errorf("获取卷列表失败: %w", err)
	}
	return out.Volumes, nil
}

// MoveVolume 把 filename（同 owner 同相对路径）从 fromVol 跨卷迁移到 toVol
// （POST /api/volumes/move）。fromVol == toVol 时服务端按无操作成功（幂等）。
// 目标卷已存在同 rel、卷不在 owner 视图、配额不足等由服务端返回相应错误。
func (c *FileClient) MoveVolume(ctx context.Context, fromVol, toVol, filename string) error {
	if fromVol == "" || toVol == "" || filename == "" {
		return fmt.Errorf("from_volume、to_volume、filename 均不能为空")
	}
	q := url.Values{}
	q.Set("from_volume", fromVol)
	q.Set("to_volume", toVol)
	q.Set("filename", filename)
	var result UploadResult
	if err := c.doJSON(ctx, "POST", "/api/volumes/move?"+q.Encode(), nil, &result); err != nil {
		return fmt.Errorf("跨卷移动失败: %w", err)
	}
	return nil
}

// UserVolume 是用户自有卷描述（GET /api/volumes/user 返回的元素；创建请求体同构）。
// Owner 由服务端从请求认证派生（客户端不传）。
type UserVolume struct {
	Name     string         `json:"name"`
	Type     string         `json:"type"`            // 卷后端类型（仅外部类型：baidupcs 等已注册 backend）
	Capacity int64          `json:"capacity"`        // 独立卷容量（0 = 不限制）
	Usage    int64          `json:"usage,omitempty"` // 本系统已占用该卷的字节（C3 查询）
	Extra    map[string]any `json:"extra,omitempty"` // 类型特有配置（bduss/baidu_root/binary_path/local_root）
}

// CreateUserVolume 创建用户自有卷（POST /api/volumes/user）。
// extra 为类型特有配置（如 baidupcs 的 bduss/baidu_root/binary_path）；
// type 未注册 / extra 非法 / 重名 由服务端返回相应错误。
func (c *FileClient) CreateUserVolume(ctx context.Context, name, typ string, capacity int64, extra map[string]any) error {
	if name == "" || typ == "" {
		return fmt.Errorf("用户卷 name/type 不能为空")
	}
	req := map[string]any{
		"name": name, "type": typ, "capacity": capacity, "extra": extra,
	}
	var result UploadResult
	if err := c.doJSON(ctx, "POST", "/api/volumes/user", req, &result); err != nil {
		return fmt.Errorf("创建用户卷失败: %w", err)
	}
	return nil
}

// UserVolumes 列出当前 owner 的用户自有卷（GET /api/volumes/user）。
// 只返回 owner 自己的卷（服务端按认证过滤）。
func (c *FileClient) UserVolumes(ctx context.Context) ([]UserVolume, error) {
	var out struct {
		Volumes []UserVolume `json:"volumes"`
	}
	if err := c.doJSON(ctx, "GET", "/api/volumes/user", nil, &out); err != nil {
		return nil, fmt.Errorf("获取用户卷列表失败: %w", err)
	}
	return out.Volumes, nil
}

// DeleteUserVolume 删除用户自有卷（DELETE /api/volumes/user?name=<n>）。
// 不存在/跨 owner → ErrNotFound（404）；被活跃同步任务引用 → 409（HTTP 错误含文案）。
func (c *FileClient) DeleteUserVolume(ctx context.Context, name string) error {
	if name == "" {
		return fmt.Errorf("用户卷 name 不能为空")
	}
	q := url.Values{}
	q.Set("name", name)
	var result UploadResult
	if err := c.doJSON(ctx, "DELETE", "/api/volumes/user?"+q.Encode(), nil, &result); err != nil {
		return fmt.Errorf("删除用户卷失败: %w", err)
	}
	return nil
}

// VolumeOf 返回 filename 当前所在卷名（多卷聚合视图；owner 可见卷内定位）。
// 判定方式：列出 filename 的父目录，按精确文件名匹配条目并读取其 Volume 字段。
// 找不到条目返回空串与 ErrNotFound；单卷/旧装配路径条目无 Volume 字段时返回空串（无卷语义）。
//
// 用途：mv --to-volume 未显式给源卷时确定文件 home 卷（跨卷移动前写前定位）。
func (c *FileClient) VolumeOf(ctx context.Context, filename string) (string, error) {
	if filename == "" {
		return "", fmt.Errorf("filename 不能为空")
	}
	if containsPathTraversal(filename) {
		return "", fmt.Errorf("文件名不能包含路径穿越符 '..'")
	}
	clean := path.Clean("/" + strings.ReplaceAll(filename, "\\", "/"))
	dir := path.Dir(clean)
	base := path.Base(clean)
	if base == "." || base == "/" || base == "" {
		return "", fmt.Errorf("文件名非法: %s", filename)
	}
	var subdirs []string
	if rel := strings.TrimPrefix(dir, "/"); rel != "" {
		subdirs = strings.Split(rel, "/")
	}
	files, err := c.List(ctx, subdirs...)
	if err != nil {
		return "", err
	}
	for i := range files {
		if !files[i].IsDir && files[i].Name == base {
			return files[i].Volume, nil
		}
	}
	return "", fmt.Errorf("%w: %s", ErrNotFound, filename)
}

// CopyVolume 把 filename（同 owner 同相对路径）从 fromVol 复制到 toVol
// （POST /api/volumes/copy，保留源）。from==to 时服务端按无操作成功（幂等）。
// 目标卷已存在同 rel、卷不在 owner 视图、配额不足等由服务端返回相应错误。
func (c *FileClient) CopyVolume(ctx context.Context, fromVol, toVol, filename string) error {
	if fromVol == "" || toVol == "" || filename == "" {
		return fmt.Errorf("from_volume、to_volume、filename 均不能为空")
	}
	q := url.Values{}
	q.Set("from_volume", fromVol)
	q.Set("to_volume", toVol)
	q.Set("filename", filename)
	var result UploadResult
	if err := c.doJSON(ctx, "POST", "/api/volumes/copy?"+q.Encode(), nil, &result); err != nil {
		return fmt.Errorf("跨卷复制失败: %w", err)
	}
	return nil
}

// CopyFile 复制文件（POST /api/volumes/copy，**源保留**）：fromVol/from → toVol/to。
//
// to 为空 = 同 rel（经典跨卷复制语义）；toVol 为空 = 与源同卷（**同卷复制**：卷支持时走
// 底层 blob 直拷，不重新加解密）。force=true 时允许覆盖已存在目标（默认拒绝，绝不静默覆盖）。
func (c *FileClient) CopyFile(ctx context.Context, fromVol, from, toVol, to string, force bool) error {
	if from == "" {
		return fmt.Errorf("源路径不能为空")
	}
	// 卷可省略：服务端按文件实际所在卷解析（volume.Router.Locate），目标卷默认同源卷。
	// 空值**不发送**该参数——发送空串会被服务端当作「未提供」以外的语义。
	q := url.Values{}
	if fromVol != "" {
		q.Set("from_volume", fromVol)
	}
	if toVol != "" {
		q.Set("to_volume", toVol)
	}
	q.Set("filename", from)
	if to != "" {
		q.Set("to", to)
	}
	if force {
		q.Set("force", "true")
	}
	var result UploadResult
	if err := c.doJSON(ctx, "POST", "/api/volumes/copy?"+q.Encode(), nil, &result); err != nil {
		return fmt.Errorf("复制失败: %w", err)
	}
	return nil
}

// RebalanceVolume 触发从 fromVol 到 toVol 的卷再平衡（POST /api/volumes/rebalance）。
// 服务端逐文件迁移（按大小降序，直至 maxBytes 用尽或无可迁文件），异步语义返回
// rebalanceVolumeResult（moved/bytes_moved/remaining）。
func (c *FileClient) RebalanceVolume(ctx context.Context, fromVol, toVol string, maxBytes int64) (*RebalanceResult, error) {
	if fromVol == "" || toVol == "" {
		return nil, fmt.Errorf("from_volume、to_volume 均不能为空")
	}
	q := url.Values{}
	q.Set("from_volume", fromVol)
	q.Set("to_volume", toVol)
	if maxBytes > 0 {
		q.Set("max_bytes", fmt.Sprintf("%d", maxBytes))
	}
	var result RebalanceResult
	if err := c.doJSON(ctx, "POST", "/api/volumes/rebalance?"+q.Encode(), nil, &result); err != nil {
		return nil, fmt.Errorf("卷再平衡失败: %w", err)
	}
	if !result.Success {
		return nil, fmt.Errorf("卷再平衡失败: %s", result.Message)
	}
	return &result, nil
}

// RebalanceResult 是 POST /api/volumes/rebalance 的响应体。
type RebalanceResult struct {
	Success    bool   `json:"success"`
	Message    string `json:"message"`
	Moved      int    `json:"moved"`
	BytesMoved int64  `json:"bytes_moved"`
	Remaining  int64  `json:"remaining"`
}

// RefreshVolume 强制刷新卷缓存/索引（POST /api/volumes/refresh[?volume=<v>]，S5）。
//
// 语义（用户裁定 2026-10-29：缓存**默认永不过期**）：服务端卷状态缓存不会按时间自动过期，
// **进程外**改动（运维直写盘、同根多实例、网盘 App 直改）只能通过本方法感知。
//   - volName == "" ⇒ 清空**全部卷**缓存；
//   - 指定卷 ⇒ 清空该卷（本地卷同样适用；secretdata 等外部卷还会重扫内存索引）。
func (c *FileClient) RefreshVolume(ctx context.Context, volName string) error {
	apiPath := "/api/volumes/refresh"
	if volName != "" {
		q := url.Values{}
		q.Set("volume", volName)
		apiPath += "?" + q.Encode()
	}
	var result struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := c.doJSON(ctx, "POST", apiPath, nil, &result); err != nil {
		return fmt.Errorf("卷刷新失败: %w", err)
	}
	if !result.Success {
		return fmt.Errorf("卷刷新失败: %s", result.Message)
	}
	return nil
}

// RefreshVolumeStatus 是异步刷新的状态快照（GET /api/volumes/refresh/status）。
type RefreshVolumeStatus struct {
	Success    bool   `json:"success"`
	Volume     string `json:"volume"`
	Running    bool   `json:"running"`
	Message    string `json:"message"`
	StatusCode int    `json:"status_code"`
	Error      string `json:"error"`
	StartedAt  string `json:"started_at"`
	EndedAt    string `json:"ended_at"`
	// Phase 是后端可选上报的重建阶段（`scanning` / `swapping`；空 = 未实现该能力）。
	Phase string `json:"phase"`
}

// RefreshVolumeAndWait 以**异步 + 轮询**方式刷新卷索引（大卷 > 5 分钟也不会被客户端误判失败）。
//
// 背景（2026-12-05）：`POST /api/volumes/refresh` 同步执行时，1451 容器的全量重扫 > 5 分钟，
// 客户端先超时（`Client.Timeout exceeded while awaiting headers`），用户看到「失败」而服务端仍在跑，
// 审计也不落。异步形态：服务端立即 202 并在后台执行，本方法轮询到 `running=false` 后返回最终结果。
//
//   - poll <= 0 ⇒ 默认 2s；ctx 需自带总超时（CLI 默认 2h）；
//   - 服务端最终状态码 >= 400 或带 error ⇒ 返回错误（不谎报成功）；
//   - 老服务端不支持 async ⇒ 仍返回 200 + 同步结果，本方法直接成功返回。
func (c *FileClient) RefreshVolumeAndWait(ctx context.Context, volName string, poll time.Duration) error {
	return c.RefreshVolumeAndWaitWithProgress(ctx, volName, poll, nil)
}

// RefreshVolumeAndWaitWithProgress 同 RefreshVolumeAndWait，但每次状态轮询后回调 onStatus
// （可为 nil）。用途：CLI 展示 `phase`（scanning/swapping）——把「慢」与「卡住」分开。
//
// 回调在**调用方 goroutine** 内执行，不得阻塞（CLI 只做一次相位变化打印）。
func (c *FileClient) RefreshVolumeAndWaitWithProgress(ctx context.Context, volName string, poll time.Duration,
	onStatus func(RefreshVolumeStatus)) error {
	if poll <= 0 {
		poll = 2 * time.Second
	}
	q := url.Values{}
	q.Set("volume", volName)
	q.Set("async", "true")
	var first struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := c.doJSON(ctx, "POST", "/api/volumes/refresh?"+q.Encode(), nil, &first); err != nil {
		return fmt.Errorf("卷刷新失败: %w", err)
	}
	if !first.Success {
		return fmt.Errorf("卷刷新失败: %s", first.Message)
	}
	for {
		st, err := c.refreshStatusOnce(ctx, volName)
		if err != nil {
			return err
		}
		if onStatus != nil {
			onStatus(st)
		}
		if !st.Running {
			return refreshFinalError(st)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("等待卷刷新完成: %w", ctx.Err())
		case <-time.After(poll):
		}
	}
}

// refreshStatusOnce 查一次刷新状态。
func (c *FileClient) refreshStatusOnce(ctx context.Context, volName string) (RefreshVolumeStatus, error) {
	var st RefreshVolumeStatus
	if err := c.doJSON(ctx, "GET", "/api/volumes/refresh/status?volume="+url.QueryEscape(volName), nil, &st); err != nil {
		return st, fmt.Errorf("查询刷新状态失败: %w", err)
	}
	return st, nil
}

// refreshFinalError 把最终状态转成错误（成功返回 nil）。
func refreshFinalError(st RefreshVolumeStatus) error {
	if st.Error != "" {
		return fmt.Errorf("卷刷新失败: %s", st.Error)
	}
	if st.StatusCode >= 400 {
		return fmt.Errorf("卷刷新失败: %s", st.Message)
	}
	return nil
}

// ChunkRepairRequest 是「只修复缺失分块」的请求（POST /api/volumes/{name}/repair-chunks）。
type ChunkRepairRequest struct {
	// Path 是卷内 rel（`jav/...` 或 `<owner>/user/...` 均可，服务端归一）。
	Path string `json:"path"`
	// Source 是本机源文件路径（**只读**：只取缺失块的区间）。
	Source string `json:"source"`
	// FromVolumeCopy 表示用**卷内同内容副本**作为源（无需外部源；与 Source/SourceURL/FromParity 互斥）。
	FromVolumeCopy bool `json:"from_volume_copy,omitempty"`

	// FromParity 表示从 erasure parity 自愈（无需外部源；与 Source/SourceURL 互斥）。
	FromParity bool `json:"from_parity,omitempty"`
	// SourceURL 是远端直链（本地无原件时用）：服务端须配置 `repair_source_allow_hosts`
	// 且只允许 https + 支持 Range（否则 400/500，绝不整文件下载）。与 Source 互斥。
	SourceURL string `json:"source_url,omitempty"`
	// BackupDir 是修复前的备份根目录（非 dry-run 时**必填**，否则服务端 400）。
	BackupDir string `json:"backup_dir,omitempty"`
	DryRun    bool   `json:"dry_run"`
}

// ChunkRepairReport 是修复结果（逐块序号）。
type ChunkRepairReport struct {
	Rel          string `json:"rel"`
	Container    string `json:"container"`
	SourcePath   string `json:"source_path"`
	BackupDir    string `json:"backup_dir,omitempty"`
	Missing      []int  `json:"missing"`
	Repaired     []int  `json:"repaired"`
	StillMissing []int  `json:"still_missing"`
	DryRun       bool   `json:"dry_run"`
}

// RepairChunks 只修复缺失的数据分块（读源文件对应区间 → 重算同名密文 → 只上传这些块）。
//
// 服务端语义：**先备份**（meta blob + 分块计划 + 容器清单）再写；无 backup_dir 且非 dry-run
// ⇒ 400；卷不支持该能力 ⇒ 501。
func (c *FileClient) RepairChunks(ctx context.Context, volName string, req ChunkRepairRequest) (ChunkRepairReport, error) {
	var out struct {
		Success bool              `json:"success"`
		Message string            `json:"message"`
		Error   string            `json:"error"`
		Report  ChunkRepairReport `json:"report"`
	}
	apiPath := "/api/volumes/" + url.PathEscape(volName) + "/repair-chunks"
	if err := c.doJSON(ctx, "POST", apiPath, req, &out); err != nil {
		return ChunkRepairReport{}, fmt.Errorf("修复分块失败: %w", err)
	}
	if !out.Success {
		msg := out.Message
		if out.Error != "" {
			msg = msg + ": " + out.Error
		}
		return ChunkRepairReport{}, fmt.Errorf("修复分块失败: %s", msg)
	}
	return out.Report, nil
}

// IssueListQuery 是 `GET /api/issues` 的过滤条件（空字段 = 不过滤）。
type IssueListQuery struct {
	Status string
	Kind   string
	Volume string
}

// IssueItem 是待处理事项（服务端 `issues.Item` 的只读视图）。
type IssueItem struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Volume      string `json:"volume"`
	Path        string `json:"path"`
	Detail      string `json:"detail"`
	Source      string `json:"source"`
	Status      string `json:"status"`
	Attempts    int    `json:"attempts"`
	Retryable   bool   `json:"retryable"`
	Occurrences int64  `json:"occurrences"`
	// LastError 是最近一次自动处理失败/不适用的原因（`needs_human` 时最关键的可操作信息）。
	LastError string `json:"last_error,omitempty"`
}

// IssueListResponse 是 `GET /api/issues` 的响应。
type IssueListResponse struct {
	Total  int            `json:"total"`
	Stats  map[string]int `json:"stats"`
	Items  []IssueItem    `json:"items"`
	Status string         `json:"status,omitempty"`
	Volume string         `json:"volume,omitempty"`
	Kind   string         `json:"kind,omitempty"`
}

// ListIssues 列出待处理事项（只读运维面）。
func (c *FileClient) ListIssues(ctx context.Context, q IssueListQuery) (*IssueListResponse, error) {
	v := url.Values{}
	if q.Status != "" {
		v.Set("status", q.Status)
	}
	if q.Kind != "" {
		v.Set("kind", q.Kind)
	}
	if q.Volume != "" {
		v.Set("volume", q.Volume)
	}
	apiPath := "/api/issues"
	if enc := v.Encode(); enc != "" {
		apiPath += "?" + enc
	}
	var out IssueListResponse
	if err := c.doJSON(ctx, "GET", apiPath, nil, &out); err != nil {
		return nil, fmt.Errorf("查询事项失败: %w", err)
	}
	return &out, nil
}

// ResolveIssue 标记事项为已处置（人工闭环；`note` 必填，写入审计）。
//
// 语义：只标记状态，**不改存储数据**；真正的修复仍由人工/自动修复完成。id 取自 `ListIssues`。
func (c *FileClient) ResolveIssue(ctx context.Context, id, note string) error {
	if id == "" {
		return fmt.Errorf("缺少事项 id")
	}
	if note == "" {
		return fmt.Errorf("缺少 note（必须写明人工处置方式，供审计）")
	}
	q := url.Values{}
	q.Set("id", id)
	q.Set("note", note)
	var out struct {
		OK bool `json:"ok"`
	}
	if err := c.doJSON(ctx, "POST", "/api/issues/resolve?"+q.Encode(), nil, &out); err != nil {
		return fmt.Errorf("标记事项失败: %w", err)
	}
	if !out.OK {
		return fmt.Errorf("标记事项失败（服务端未确认）")
	}
	return nil
}

// ReopenIssue 把事项**重新排队**（needs_human / resolved ⇒ 可重试）。
//
// 与 ResolveIssue 的区别：resolved 表示「问题已处置」；reopen 表示「能力已补齐，让它再跑一次」
// （真机 2026-12-07：运维配好自动修复后，此前转人工的缺块事项需要一键重排，而不是先谎报"已解决"）。
func (c *FileClient) ReopenIssue(ctx context.Context, id string, force bool) error {
	if id == "" {
		return fmt.Errorf("缺少事项 id")
	}
	q := url.Values{}
	q.Set("id", id)
	if force {
		q.Set("force", "1")
	}
	var out struct {
		OK bool `json:"ok"`
	}
	if err := c.doJSON(ctx, "POST", "/api/issues/reopen?"+q.Encode(), nil, &out); err != nil {
		return fmt.Errorf("重排事项失败: %w", err)
	}
	if !out.OK {
		return fmt.Errorf("重排事项失败（服务端未确认）")
	}
	return nil
}

// StrayReclaimReport 是「回收索引外 meta」的结果。
type StrayReclaimReport struct {
	DryRun        bool     `json:"dry_run"`
	Candidates    int      `json:"candidates"`
	Reclaimed     int      `json:"reclaimed"`
	ChunksDeleted int      `json:"chunks_deleted"`
	BytesFreed    int64    `json:"bytes_freed"`
	Items         []string `json:"items,omitempty"`
	Skipped       []string `json:"skipped,omitempty"`
}

// StrayReclaimState 是「触发索引外 meta 回收」的一次响应（异步）。
type StrayReclaimState struct {
	State     string             `json:"state"`
	Report    StrayReclaimReport `json:"report"`
	StartedAt string             `json:"started_at,omitempty"`
	EndedAt   string             `json:"ended_at,omitempty"`
}

// TriggerReclaimStrayMetas 触发回收（异步；`refresh=true` 即使已完成也重跑）。
func (c *FileClient) TriggerReclaimStrayMetas(ctx context.Context, volName, backupDir string, dryRun, refresh bool) (StrayReclaimState, error) {
	apiPath := "/api/volumes/" + url.PathEscape(volName) + "/reclaim-stray"
	if refresh {
		apiPath += "?refresh=1"
	}
	var out struct {
		Success   bool               `json:"success"`
		State     string             `json:"state"`
		Report    StrayReclaimReport `json:"report"`
		StartedAt string             `json:"started_at"`
		EndedAt   string             `json:"ended_at"`
	}
	reqBody := map[string]any{"backup_dir": backupDir, "dry_run": dryRun}
	if err := c.doJSON(ctx, http.MethodPost, apiPath, reqBody, &out); err != nil {
		return StrayReclaimState{}, err
	}
	return StrayReclaimState{State: out.State, Report: out.Report, StartedAt: out.StartedAt, EndedAt: out.EndedAt}, nil
}

// OrphanReclaimReport 是「回收孤儿块」的结果。
type OrphanReclaimReport struct {
	DryRun     bool     `json:"dry_run"`
	Candidates int      `json:"candidates"`
	Reclaimed  int      `json:"reclaimed"`
	Items      []string `json:"items,omitempty"`
	Skipped    []string `json:"skipped,omitempty"`
	Manifest   string   `json:"manifest,omitempty"`
}

// OrphanReclaimState 是「触发孤儿块回收」的一次响应（异步）。
type OrphanReclaimState struct {
	State     string              `json:"state"`
	Report    OrphanReclaimReport `json:"report"`
	StartedAt string              `json:"started_at,omitempty"`
	EndedAt   string              `json:"ended_at,omitempty"`
}

// TriggerReclaimOrphanChunks 触发孤儿块回收（异步；`refresh=true` 即使已完成也重跑）。
func (c *FileClient) TriggerReclaimOrphanChunks(ctx context.Context, volName, backupDir string, dryRun, refresh bool) (OrphanReclaimState, error) {
	apiPath := "/api/volumes/" + url.PathEscape(volName) + "/reclaim-orphans"
	if refresh {
		apiPath += "?refresh=1"
	}
	var out struct {
		Success   bool                `json:"success"`
		State     string              `json:"state"`
		Report    OrphanReclaimReport `json:"report"`
		StartedAt string              `json:"started_at"`
		EndedAt   string              `json:"ended_at"`
	}
	reqBody := map[string]any{"backup_dir": backupDir, "dry_run": dryRun}
	if err := c.doJSON(ctx, http.MethodPost, apiPath, reqBody, &out); err != nil {
		return OrphanReclaimState{}, err
	}
	return OrphanReclaimState{State: out.State, Report: out.Report, StartedAt: out.StartedAt, EndedAt: out.EndedAt}, nil
}

// VolumeGCState 是「触发卷 GC」的一次响应（异步：running ⇒ 后台跑，done ⇒ 有 deleted）。
type VolumeGCState struct {
	State     string `json:"state"`
	Deleted   int    `json:"deleted"`
	StartedAt string `json:"started_at,omitempty"`
	EndedAt   string `json:"ended_at,omitempty"`
}

// TriggerVolumeGC 触发一次卷内 GC（异步；`refresh=true` 即使已完成也重跑）。
//
// 必须异步：真机 1091 容器一次 GC 实测 5 分钟，同步响应会撞客户端 300s 超时。
func (c *FileClient) TriggerVolumeGC(ctx context.Context, volName string, refresh bool) (VolumeGCState, error) {
	apiPath := "/api/volumes/" + url.PathEscape(volName) + "/gc"
	if refresh {
		apiPath += "?refresh=1"
	}
	var out struct {
		Success   bool   `json:"success"`
		State     string `json:"state"`
		Deleted   int    `json:"deleted"`
		StartedAt string `json:"started_at"`
		EndedAt   string `json:"ended_at"`
	}
	if err := c.doJSON(ctx, http.MethodPost, apiPath, map[string]any{}, &out); err != nil {
		return VolumeGCState{}, err
	}
	return VolumeGCState{State: out.State, Deleted: out.Deleted, StartedAt: out.StartedAt, EndedAt: out.EndedAt}, nil
}
