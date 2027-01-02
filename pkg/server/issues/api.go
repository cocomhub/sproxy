// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package issues

// issues_api.go 是「待处理事项」的 **HTTP 面**（唯一实现）。
//
// 用户裁定 2026-11-10：「支持 **web ui 人工查看**有哪些还未成功，提供**详细失败原因**便于人工
// 接入处理」。因此本文件提供：
//   - `GET  /api/issues`          列出事项（可按 status/volume/kind/未解决 筛选）；
//   - `GET  /api/issues/detail`   单条详情（含 Detail/LastError/Resolve 历史，供人工判断）；
//   - `POST /api/issues/resolve`  人工处理完成后标记已解决（**记录说明**，留审计）；
//   - `POST /api/issues/scan`      立即触发一次存储审查（把"发现残留"从"等下次启动"变为可主动触发）。
//
// 设计约定：
//   - 路径参数用 **query**（`?id=`）——双 mux 注册不解析 path 变量，避免自造路由匹配器；
//   - 响应一律经 `internal/httpjson`（R54 硬禁裸写 JSON）；
//   - 分类由装配层决定（R38）：本包只声明「这条路由在两端分属哪个分类」。

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/audit"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/server/router"
)

// RoutePrefix 是本域路由组前缀（R38 门禁依赖该常量的字面量）。
const RoutePrefix = "/api"

// 事项操作的**业务语义审计动作**（R35-b：变更型路由必须留下业务审计）。
// 2026-12 接线审计发现这两条 POST 路由此前只登记了「审计」的措辞却没有实际埋点
// （handleResolve 的注释写着「记录说明，留审计」，但代码里没有任何审计调用）。
const (
	auditActionIssueResolve = "issue_resolve"
	auditActionIssueScan    = "issue_scan"
	auditActionIssueReopen  = "issue_reopen"
)

// API 是事项的 HTTP 接口层（持有 Center 与可选的**手动扫描**回调）。
//
// 并发语义：路由在 `RegisterRoutes` 期注册（此时 center 尚未就绪——它依赖卷装配结果），
// 随后由装配根 `SetCenter`/`SetScanner` 注入；请求期只读 ⇒ 用 RWMutex 保护这次**一次性发布**，
// 既避免 data race，也不必让装配根倒序依赖。
type API struct {
	mu      sync.RWMutex
	center  *Center
	scanner func(ctx context.Context) ScanStats
	// auditor 是业务审计记录回调（装配根注入；nil = 不记审计）。
	//
	// **窄函数签名**（照 pkg/server/verify.Deps 模板）：本包不定义审计事件类型，
	// 也不依赖装配根的 AuditEvent —— 否则会反向依赖 `pkg/server`（R6）。
	// 结果值复用 `pkg/audit.Result*`（跨包唯一来源，不在此另造）。
	auditor func(ctx context.Context, action, objectType, object, result, detail string)
}

// NewIssuesAPI 构造 HTTP 面（center 为 nil 时所有端点返回 503，便于"未装配"可观测）。
func NewIssuesAPI(center *Center) *API {
	return &API{center: center}
}

// SetAuditor 注入业务审计记录回调（装配根调用；nil = 不记审计）。
func (a *API) SetAuditor(fn func(ctx context.Context, action, objectType, object, result, detail string)) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.auditor = fn
	a.mu.Unlock()
}

// audit 在持有锁的快照上发审计（未注入 = 静默跳过）。
func (a *API) audit(ctx context.Context, action, objectType, object, result, detail string) {
	if a == nil {
		return
	}
	a.mu.RLock()
	fn := a.auditor
	a.mu.RUnlock()
	if fn != nil {
		fn(ctx, action, objectType, object, result, detail)
	}
}

// SetCenter 发布事项中枢（装配根在卷装配完成后调用）。
func (a *API) SetCenter(c *Center) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.center = c
	a.mu.Unlock()
}

// SetScanner 注入"立即扫描"实现（nil = 不支持，端点回 501）。
func (a *API) SetScanner(fn func(ctx context.Context) ScanStats) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.scanner = fn
	a.mu.Unlock()
}

// snapshot 读取当前 center/scanner（请求期各取一次，保证同一次请求内一致）。
// nil 接收者安全（handlers 外层有 a == nil 分支，但要求 Snapshot 本身不先 panic）。
func (a *API) Snapshot() (*Center, func(ctx context.Context) ScanStats) {
	if a == nil {
		return nil, nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.center, a.scanner
}

// Routes 返回本包拥有的全部路由（相对 `/api` 前缀 + 两端分类）。
//
// 分类说明：事项是**运维只读/审计面**（暴露失败原因与路径），故服务端走 `auth`（已认证即读）；
// 写操作（resolve/scan）标 `Mutating`，供集群只读副本的写面门拒绝。
func (a *API) Routes() []router.Route[http.HandlerFunc] {
	return []router.Route[http.HandlerFunc]{
		{Method: "GET", Path: "/issues", Server: router.ClassAuth, Local: router.ClassTunnel, H: a.handleList},
		{Method: "GET", Path: "/issues/stats", Server: router.ClassAuth, Local: router.ClassTunnel, H: a.handleStats},
		{Method: "GET", Path: "/issues/detail", Server: router.ClassAuth, Local: router.ClassTunnel, H: a.handleDetail},
		{Method: "POST", Path: "/issues/resolve", Server: router.ClassAuth, Local: router.ClassTunnel, Mutating: true, H: a.handleResolve},
		{Method: "POST", Path: "/issues/reopen", Server: router.ClassAuth, Local: router.ClassTunnel, Mutating: true, H: a.handleReopen},
		{Method: "POST", Path: "/issues/scan", Server: router.ClassAuth, Local: router.ClassTunnel, Mutating: true, H: a.handleScan},
	}
}

// issuesListView 是列表响应（含状态汇总，便于 UI 直接渲染概览）。
type issuesListView struct {
	// Total 是**过滤后**的匹配总数（不受分页影响）—— 前端据此算页数。
	Total  int            `json:"total"`
	Stats  map[string]int `json:"stats"`
	Items  []Item         `json:"items"`
	Status string         `json:"status,omitempty"`
	Volume string         `json:"volume,omitempty"`
	Kind   string         `json:"kind,omitempty"`
	Query  string         `json:"q,omitempty"`
	Offset int            `json:"offset"`
	Limit  int            `json:"limit"`
	// HasMore 表示后面还有（等于 offset+len(Items) < Total）。分页 UI 只需要它。
	HasMore bool `json:"has_more"`
}

func (a *API) handleList(w http.ResponseWriter, r *http.Request) {
	c, _ := a.Snapshot()
	if a == nil || c == nil || c.Manager() == nil {
		httpjson.SendError(w, http.StatusServiceUnavailable, "待处理事项未装配")
		return
	}
	q := r.URL.Query()
	f := ListFilter{
		Status: Status(strings.TrimSpace(q.Get("status"))),
		Kind:   Kind(strings.TrimSpace(q.Get("kind"))),
		Volume: strings.TrimSpace(q.Get("volume")),
	}
	if v := strings.TrimSpace(q.Get("unresolved")); v == "1" || strings.EqualFold(v, "true") {
		f.UnresolvedOnly = true
	}
	f.Query = strings.TrimSpace(q.Get("q"))
	matched := c.Manager().List(f)
	stats := map[string]int{}
	for st, n := range c.Manager().Stats() {
		stats[string(st)] = n
	}
	// 分页在**过滤之后**做（与 `/api/cloud/tasks?q=` 同一语义）：`total` 是匹配总数，
	// `has_more` 供分页 UI 判断。`limit=0` ⇒ 全部（向后兼容；CLI 的 `--limit` 是打印侧限制）。
	offset, limit, perr := parseOffsetLimit(q.Get("offset"), q.Get("limit"))
	if perr != nil {
		httpjson.SendError(w, http.StatusBadRequest, perr.Error())
		return
	}
	page := matched
	if offset > 0 || limit > 0 {
		start := min(offset, len(matched))
		end := len(matched)
		if limit > 0 && start+limit < end {
			end = start + limit
		}
		page = matched[start:end]
	}
	if page == nil {
		page = []Item{} // 空集合是 `[]` 不是 `null`（列表契约）
	}
	httpjson.Send(w, http.StatusOK, issuesListView{
		Total: len(matched), Stats: stats, Items: page,
		Status: string(f.Status), Volume: f.Volume, Kind: string(f.Kind),
		Query: f.Query, Offset: offset, Limit: limit,
		HasMore: offset+len(page) < len(matched),
	})
}

// parseOffsetLimit 解析分页参数（空 = 0；显式非法/负数报错；limit 上界防滥用）。
//
// 上界 1000：单次响应不该无界增长（事项 Detail 可能较长）。需要更多请翻页。
// `limit=0` 保留「全部」向后兼容语义（Web UI 导出全量显式发送 limit=0）。
func parseOffsetLimit(rawOffset, rawLimit string) (offset, limit int, err error) {
	const maxLimit = 1000
	if raw := strings.TrimSpace(rawOffset); raw != "" {
		v, perr := strconv.Atoi(raw)
		if perr != nil || v < 0 {
			return 0, 0, fmt.Errorf("offset 必须为非负整数（收到 %q）", rawOffset)
		}
		offset = v
	}
	if raw := strings.TrimSpace(rawLimit); raw != "" {
		v, perr := strconv.Atoi(raw)
		if perr != nil || v < 0 {
			return 0, 0, fmt.Errorf("limit 必须为非负整数（收到 %q）", rawLimit)
		}
		limit = min(v, maxLimit)
	}
	return offset, limit, nil
}

// handleStats 返回事项状态计数（供概览卡片）。
//
// 为什么单独一个端点（2026-12 接线审计）：`web/static/app.js` 的概览卡片一直请求
// `GET /api/issues/stats`（取 `{stats: {...}}` 渲染「待处理/需人工」两张卡），
// 但服务端**从未实现该端点** —— 调用恒 404，卡片永远显示 0（有未处理事项也看不到）。
// 直接改为拉 `/issues` 全量列表代价更大（可能上千条 item），故补一个只回计数的轻端点。
func (a *API) handleStats(w http.ResponseWriter, r *http.Request) {
	c, _ := a.Snapshot()
	if a == nil || c == nil || c.Manager() == nil {
		httpjson.SendError(w, http.StatusServiceUnavailable, "待处理事项未装配")
		return
	}
	stats := map[string]int{}
	for st, n := range c.Manager().Stats() {
		stats[string(st)] = n
	}
	httpjson.Send(w, http.StatusOK, map[string]any{"stats": stats})
}

func (a *API) handleDetail(w http.ResponseWriter, r *http.Request) {
	c, _ := a.Snapshot()
	if a == nil || c == nil || c.Manager() == nil {
		httpjson.SendError(w, http.StatusServiceUnavailable, "待处理事项未装配")
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		httpjson.SendError(w, http.StatusBadRequest, "缺少 id")
		return
	}
	it, ok := c.Manager().Get(id)
	if !ok {
		httpjson.SendError(w, http.StatusNotFound, "事项不存在")
		return
	}
	httpjson.Send(w, http.StatusOK, it)
}

func (a *API) handleResolve(w http.ResponseWriter, r *http.Request) {
	c, _ := a.Snapshot()
	if a == nil || c == nil || c.Manager() == nil {
		httpjson.SendError(w, http.StatusServiceUnavailable, "待处理事项未装配")
		return
	}
	q := r.URL.Query()
	id := strings.TrimSpace(q.Get("id"))
	if id == "" {
		httpjson.SendError(w, http.StatusBadRequest, "缺少 id")
		return
	}
	note := strings.TrimSpace(q.Get("note"))
	if note == "" {
		httpjson.SendError(w, http.StatusBadRequest, "缺少 note（必须写明人工处置方式，供审计）")
		return
	}
	if !c.Manager().Resolve(id, note) {
		a.audit(r.Context(), auditActionIssueResolve, "issue", id, string(audit.ResultError), "事项不存在")
		httpjson.SendError(w, http.StatusNotFound, "事项不存在")
		return
	}
	a.audit(r.Context(), auditActionIssueResolve, "issue", id, string(audit.ResultSuccess), note)
	httpjson.Send(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

// handleReopen 把事项重新排队（运维补齐能力后一键重试；语义上不是"已解决"）。
func (a *API) handleReopen(w http.ResponseWriter, r *http.Request) {
	c, _ := a.Snapshot()
	if a == nil || c == nil || c.Manager() == nil {
		httpjson.SendError(w, http.StatusServiceUnavailable, "待处理事项未装配")
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		httpjson.SendError(w, http.StatusBadRequest, "缺少 id")
		return
	}
	force := strings.EqualFold(r.URL.Query().Get("force"), "1") || strings.EqualFold(r.URL.Query().Get("force"), "true")
	if !c.Manager().Reopen(id, force) {
		a.audit(r.Context(), auditActionIssueReopen, "issue", id, string(audit.ResultError), "事项不存在")
		httpjson.SendError(w, http.StatusNotFound, "事项不存在")
		return
	}
	a.audit(r.Context(), auditActionIssueReopen, "issue", id, string(audit.ResultSuccess), "重新排队")
	httpjson.Send(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

// scanView 是手动扫描的响应。
type scanView struct {
	OK        bool      `json:"ok"`
	Volumes   int       `json:"volumes"`
	Skipped   int       `json:"skipped"`
	Nodes     int       `json:"nodes"`
	Reported  int       `json:"reported"`
	Truncated bool      `json:"truncated"`
	At        time.Time `json:"at"`
}

func (a *API) handleScan(w http.ResponseWriter, r *http.Request) {
	c, _ := a.Snapshot()
	if a == nil || c == nil || c.Manager() == nil {
		httpjson.SendError(w, http.StatusServiceUnavailable, "待处理事项未装配")
		return
	}
	_, scanner := a.Snapshot()
	if scanner == nil {
		httpjson.SendError(w, http.StatusNotImplemented, "本实例未装配存储审查目标（scanner 未注入）")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	st := scanner(ctx)
	a.audit(r.Context(), auditActionIssueScan, "issue", "manual-scan", string(audit.ResultSuccess),
		fmt.Sprintf("volumes=%d skipped=%d nodes=%d reported=%d truncated=%t",
			st.Volumes, st.Skipped, st.Nodes, st.Reported, st.Truncated))
	httpjson.Send(w, http.StatusOK, scanView{
		OK: true, Volumes: st.Volumes, Skipped: st.Skipped, Nodes: st.Nodes,
		Reported: st.Reported, Truncated: st.Truncated, At: time.Now().UTC(),
	})
}
