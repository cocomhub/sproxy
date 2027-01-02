// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

// usage_report.go 是计量报告（roadmap 11.10-⑩ 片 2）的**导出端点**（`GET /api/usage/report`）。
//
// 迁移史（Phase 6）：此前位于装配根 `pkg/server/usage_report.go`。导出端点的数据来源
// 就是本包的 `UsageStore`（日桶累计），权限/格式/校验逻辑只依赖「管理员判定 + 租户列举」
// 两个窄回调，故 HTTP 面归位到本包（`setupUsageReport` 装配仍留装配根）。
//
// 契约（逐字保留，判据 32）：
//   - 权限矩阵：显式 owner → 管理员可查任意 / 普通主体只可查自己（否则 403）；
//     owner 空（全部）→ 仅管理员可查（否则 403）；
//   - 错误处理：未启用（usage.enabled=false）→ 400；from/to 非法或缺失 → 400；
//     format 非法 → 400；无数据 → 200 + 空数组（报告语义不 404）。

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// 报告用的 kind 名（UsageStore 日桶 key）。
const (
	usageKindUpload   = "upload_bytes"
	usageKindDownload = "download_bytes"
)

// usageEarliestDate 是报告缺省 from（全范围查询的下界，早于任何现实数据）。
const usageEarliestDate = "2000-01-01"

// usageTimeLayoutDate 是 from/to 的日期格式。
const usageTimeLayoutDate = "2006-01-02"

// UsageReportResponse 是 GET /api/usage/report 的 JSON 响应体。
type UsageReportResponse struct {
	From    string         `json:"from"`
	To      string         `json:"to"`
	Reports []UsageSummary `json:"reports"`
}

// UsageReportDeps 是计量报告端点的窄能力。
type UsageReportDeps struct {
	// Store 返回用量台账（nil = 未启用 ⇒ 端点 400）。
	Store func() *UsageStore
	// IsAdmin 判定主体是否为管理员（装配层：credentialRing 账号级 Key.Role==admin）。
	IsAdmin func(actor string) bool
	// ListTenantIDs 返回全部租户 ID（空 = 磁盘扫描兜底；装配层提供）。
	ListTenantIDs func() []string
	// Now 返回当前时间（nil → time.Now；测试可注入）。
	Now func() time.Time
}

// UsageReport 是计量报告端点的载体。
type UsageReport struct{ d UsageReportDeps }

// NewUsageReport 构造计量报告端点载体。
func NewUsageReport(d UsageReportDeps) *UsageReport { return &UsageReport{d: d} }

func (u *UsageReport) store() *UsageStore {
	if u == nil || u.d.Store == nil {
		return nil
	}
	return u.d.Store()
}

func (u *UsageReport) isAdmin(actor string) bool {
	if u == nil || actor == "" || u.d.IsAdmin == nil {
		return false
	}
	return u.d.IsAdmin(actor)
}

func (u *UsageReport) now() time.Time {
	if u == nil || u.d.Now == nil {
		return time.Now()
	}
	return u.d.Now()
}

func (u *UsageReport) listTenantIDs() []string {
	if u == nil || u.d.ListTenantIDs == nil {
		return nil
	}
	return u.d.ListTenantIDs()
}

// allowedOwner 解析报告查询目标 owner 并做权限裁决：
//   - 显式 owner 非空 → 管理员可查任意；普通主体只可查自己（否则 403）；
//   - owner 空（全部）→ 仅管理员可查（否则 403）。
//
// 返回 (目标 owner, 是否全部, 是否放行)。
func (u *UsageReport) allowedOwner(r *http.Request) (owner string, all, ok bool) {
	rawActor := authn.ActorFrom(r.Context())
	actor := storage.NormalizeOwner(rawActor)
	reqOwner := strings.TrimSpace(r.URL.Query().Get("owner"))
	admin := u.isAdminRequest(r, rawActor)
	if reqOwner != "" {
		normReq := storage.NormalizeOwner(reqOwner)
		// 双方都按 anonymous 归一后比较（未认证 actor 空串 vs 显式 owner=anonymous）。
		if normReq == actor || admin {
			return normReq, false, true
		}
		return "", false, false
	}
	if admin {
		return "", true, true
	}
	return "", false, false
}

// isAdminRequest 判定请求主体管理员：Principal.Role=admin 权威优先，回落凭据环角色查询。
func (u *UsageReport) isAdminRequest(r *http.Request, actor string) bool {
	if p := authn.PrincipalFrom(r.Context()); p != nil && p.Role == string(accesskey.RoleAdmin) {
		return true
	}
	return u.isAdmin(actor)
}

// HandleReport 处理 GET /api/usage/report（主 mux 经 authMiddleware 保护；
// localMux 隧道内层裸注册——隧道加密即认证，owner 自查询语义与主面一致）。
func (u *UsageReport) HandleReport(w http.ResponseWriter, r *http.Request) {
	if u.store() == nil {
		http.Error(w, "usage 未启用", http.StatusBadRequest)
		return
	}

	owner, all, ok := u.allowedOwner(r)
	if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	// from/to：可省略（缺省全范围——报告语义宽松）；提供时必须 YYYY-MM-DD 且 from<=to。
	from := r.URL.Query().Get("from")
	to := r.URL.Query().Get("to")
	if from == "" {
		from = usageEarliestDate
	}
	if to == "" {
		to = u.now().Format(usageTimeLayoutDate)
	}
	fromT, ferr := time.Parse(usageTimeLayoutDate, from)
	toT, terr := time.Parse(usageTimeLayoutDate, to)
	if ferr != nil || terr != nil || fromT.After(toT) {
		http.Error(w, "from/to 非法：需为 YYYY-MM-DD 且 from<=to", http.StatusBadRequest)
		return
	}

	// format：默认 json；仅 csv|json。
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "csv" {
		http.Error(w, "format 仅支持 csv|json", http.StatusBadRequest)
		return
	}

	reports := u.Reports(owner, all, from, to)
	if format == "csv" {
		w.Header().Set(httpx.HeaderContentType, "text/csv; charset=utf-8")
		w.Header().Set(httpx.HeaderContentDisposition, httpx.ContentDisposition("usage-report.csv"))
		_, _ = w.Write([]byte(RenderUsageCSV(reports)))
		return
	}
	httpjson.Send(w, http.StatusOK, UsageReportResponse{From: from, To: to, Reports: reports})
}

// Reports 按目标 owner 汇总报告：显式 owner → 单条；全部 → 磁盘扫描租户
// （与 verify/mirror 同源：listTenantIDs + anonymous 兜底）逐 owner 汇总。
// 无数据返回空切片（报告语义，非 404）。
func (u *UsageReport) Reports(owner string, all bool, from, to string) []UsageSummary {
	st := u.store()
	if st == nil {
		return []UsageSummary{}
	}
	if !all {
		sum := st.Summary(owner, from, to)
		if len(sum.Kinds) == 0 {
			return []UsageSummary{}
		}
		return []UsageSummary{sum}
	}
	owners := u.listTenantIDs()
	if len(owners) == 0 {
		owners = []string{storage.AnonymousOwner}
	}
	if !slices.Contains(owners, storage.AnonymousOwner) {
		owners = append(owners, storage.AnonymousOwner)
	}
	var out []UsageSummary
	for _, o := range owners {
		sum := st.Summary(o, from, to)
		if len(sum.Kinds) == 0 {
			continue
		}
		out = append(out, sum)
	}
	if len(out) == 0 {
		return []UsageSummary{}
	}
	return out
}

// RenderUsageCSV 把报告渲染为 CSV（RFC 4180：逗号/引号/换行经 UsageCSVEscape）。
// 每 kind 一行：owner,from,to,days,kind,value（kind 固定顺序 upload→download→其余
// 按 kind 名排序，输出稳定便于 diff）。
func RenderUsageCSV(reports []UsageSummary) string {
	var b strings.Builder
	b.WriteString("owner,from,to,days,kind,value\r\n")
	for _, rep := range reports {
		kindOrder := make([]string, 0, len(rep.Kinds))
		if _, ok := rep.Kinds[usageKindUpload]; ok {
			kindOrder = append(kindOrder, usageKindUpload)
		}
		if _, ok := rep.Kinds[usageKindDownload]; ok {
			kindOrder = append(kindOrder, usageKindDownload)
		}
		// 其余 kind 按名排序：map 迭代顺序随机，不排序会让导出 CSV 每次不同（无法 diff/对账）。
		var extras []string
		for k := range rep.Kinds {
			if k != usageKindUpload && k != usageKindDownload {
				extras = append(extras, k)
			}
		}
		slices.Sort(extras)
		kindOrder = append(kindOrder, extras...)
		for _, k := range kindOrder {
			fmt.Fprintf(&b, "%s,%s,%s,%d,%s,%d\r\n",
				UsageCSVEscape(rep.Owner), UsageCSVEscape(rep.From), UsageCSVEscape(rep.To),
				rep.Days, UsageCSVEscape(k), rep.Kinds[k])
		}
	}
	return b.String()
}
