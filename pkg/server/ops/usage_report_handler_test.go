// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

// usage_report_handler_test.go 补齐计量报告导出面（此前 `HandleReport` 9.7%、
// `Reports` 13.6%、`RenderUsageCSV` 0%、`RecordUsage` 0%）：
//
//   - 权限矩阵：显式 owner → 管理员可查任意 / 普通主体只可查自己；owner 空（全部）→ 仅管理员；
//   - 参数校验：from/to 缺省语义（from=2000-01-01，to=now）、非法日期/倒序 400、format 仅 csv|json；
//   - 未启用（Store 返回 nil）⇒ 400；无数据 ⇒ 200 + `reports: []`（非 null、非 404）；
//   - CSV 导出：头 + 每 kind 一行、kind 固定顺序（upload→download→其余按名排序）、RFC 4180 转义；
//   - Reports：显式 owner 无数据 → 空数组；全部 → 逐 owner（含 anonymous 兜底、跳过无数据者）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
)

// usageReportFixture 构造内存 UsageStore + 报告端点（alice/bob/anonymous 各有数据）。
type usageReportFixture struct {
	u *UsageReport
	s *UsageStore
}

func newUsageReportFixture(t *testing.T, listTenants func() []string) *usageReportFixture {
	t.Helper()
	st := NewUsageStore(nil, "", testLogger())
	day := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	st.RecordUsageAt("alice", usageKindUpload, 100, day)
	st.RecordUsageAt("alice", usageKindDownload, 40, day.Add(24*time.Hour))
	st.RecordUsageAt("alice", "requests", 3, day)
	st.RecordUsageAt("bob", usageKindUpload, 7, day)
	st.RecordUsageAt(storageAnonymous, usageKindDownload, 9, day)
	u := NewUsageReport(UsageReportDeps{
		Store:         func() *UsageStore { return st },
		IsAdmin:       func(actor string) bool { return actor == "root" },
		ListTenantIDs: listTenants,
		Now:           func() time.Time { return time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC) },
	})
	return &usageReportFixture{u: u, s: st}
}

const storageAnonymous = "anonymous"

// getReport 发一次 GET /api/usage/report（actor 为空 = 未认证；roleAdmin=true 注入 Principal.Role=admin）。
func (f *usageReportFixture) getReport(actor, query string, roleAdmin bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/usage/report"+query, nil)
	ctx := req.Context()
	if actor != "" {
		ctx = authn.WithActor(ctx, actor)
	}
	if roleAdmin {
		ctx = authn.WithPrincipal(ctx, &authn.Principal{Owner: actor, Role: "admin"})
	}
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	f.u.HandleReport(rec, req)
	return rec
}

// TestHandleReport_PermissionMatrix：显式 owner / 全部 + 普通/管理员/Principal 三态。
func TestHandleReport_PermissionMatrix(t *testing.T) {
	t.Parallel()
	f := newUsageReportFixture(t, func() []string { return []string{"alice", "bob"} })

	// 普通主体：只能查自己；查他人或「全部」⇒ 403；未认证 ⇒ 403。
	if rec := f.getReport("alice", "?owner=alice&from=2026-12-01&to=2026-12-31", false); rec.Code != http.StatusOK {
		t.Fatalf("普通主体查自己应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if rec := f.getReport("alice", "?owner=bob", false); rec.Code != http.StatusForbidden {
		t.Fatalf("普通主体查他人应 403，got %d", rec.Code)
	}
	if rec := f.getReport("alice", "", false); rec.Code != http.StatusForbidden {
		t.Fatalf("普通主体查全部应 403，got %d", rec.Code)
	}
	if rec := f.getReport("", "?owner=alice", false); rec.Code != http.StatusForbidden {
		t.Fatalf("未认证应 403，got %d", rec.Code)
	}

	// 管理员（IsAdmin 回调）：可查任意 owner 与全部。
	rec := f.getReport("root", "?owner=alice&from=2026-12-01&to=2026-12-31", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("管理员查指定 owner 应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	var resp UsageReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应: %v (%s)", err, rec.Body.String())
	}
	if len(resp.Reports) != 1 || resp.Reports[0].Owner != "alice" {
		t.Fatalf("指定 owner 应只回一条 alice: %+v", resp.Reports)
	}
	sum := resp.Reports[0]
	if sum.Days != 2 || sum.Kinds[usageKindUpload] != 100 || sum.Kinds[usageKindDownload] != 40 || sum.Kinds["requests"] != 3 {
		t.Fatalf("汇总值不符: %+v", sum)
	}
	if resp.From != "2026-12-01" || resp.To != "2026-12-31" {
		t.Fatalf("回显 from/to 不符: %+v", resp)
	}

	// 管理员查全部：含 alice/bob/anonymous 三条（跳过无数据 owner）。
	rec = f.getReport("root", "?from=2026-12-01&to=2026-12-31", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("管理员查全部应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if len(resp.Reports) != 3 {
		t.Fatalf("全部应含 alice/bob/anonymous 三条，got %+v", resp.Reports)
	}
	owners := map[string]bool{}
	for _, r := range resp.Reports {
		owners[r.Owner] = true
	}
	for _, want := range []string{"alice", "bob", "anonymous"} {
		if !owners[want] {
			t.Fatalf("全部报告缺 owner 汇总: %q（got %v）", want, owners)
		}
	}

	// Principal.Role=admin（不依赖 IsAdmin 回调）可查全部。
	pf := newUsageReportFixture(t, nil)
	rec = pf.getReport("token-user", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("Principal admin 查全部应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleReport_DefaultsValidationAndEmpty：缺省 from/to、非法参数 400、未启用 400、无数据空数组。
func TestHandleReport_DefaultsValidationAndEmpty(t *testing.T) {
	t.Parallel()
	f := newUsageReportFixture(t, func() []string { return []string{"alice"} })

	// 缺省 from/to：from=2000-01-01，to=Now() 的日期。
	rec := f.getReport("alice", "?owner=alice", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("缺省范围应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	var resp UsageReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if resp.From != usageEarliestDate || resp.To != "2027-01-02" {
		t.Fatalf("缺省 from/to 不符: from=%q to=%q", resp.From, resp.To)
	}

	// 非法日期 / 倒序 / format 非法 ⇒ 400。
	badQueries := []string{
		"?owner=alice&from=2026/12/01",
		"?owner=alice&to=not-a-date",
		"?owner=alice&from=2026-12-31&to=2026-12-01",
		"?owner=alice&format=xml",
	}
	for _, q := range badQueries {
		if r := f.getReport("alice", q, false); r.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，got %d（%s）", q, r.Code, r.Body.String())
		}
	}

	// 显式 owner 无数据 ⇒ 200 + reports 是空数组（非 null）。
	rec = f.getReport("alice", "?owner=alice&from=2020-01-01&to=2020-01-02", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("无数据应 200，got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"reports":[]`) {
		t.Fatalf("无数据 reports 必须序列化为 []（非 null）: %s", rec.Body.String())
	}

	// 未启用（Store 返回 nil / nil 接收者）⇒ 400。
	off := NewUsageReport(UsageReportDeps{Store: func() *UsageStore { return nil }})
	req := httptest.NewRequest(http.MethodGet, "/api/usage/report", nil)
	rr := httptest.NewRecorder()
	off.HandleReport(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("未启用应 400，got %d", rr.Code)
	}
	var nilU *UsageReport
	rr2 := httptest.NewRecorder()
	nilU.HandleReport(rr2, req)
	if rr2.Code != http.StatusBadRequest {
		t.Fatalf("nil 载体应 400，got %d", rr2.Code)
	}
}

// TestHandleReport_CSVOutput：CSV 头/行/Kind 顺序/转义/Content-Disposition。
func TestHandleReport_CSVOutput(t *testing.T) {
	t.Parallel()
	f := newUsageReportFixture(t, func() []string { return []string{"alice"} })
	rec := f.getReport("root", "?owner=alice&from=2026-12-01&to=2026-12-31&format=csv", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("csv 应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Fatalf("CSV Content-Type=%q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "usage-report.csv") {
		t.Fatalf("CSV Content-Disposition=%q", cd)
	}
	lines := strings.Split(strings.TrimSuffix(rec.Body.String(), "\r\n"), "\r\n")
	want := []string{
		"owner,from,to,days,kind,value",
		"alice,2026-12-01,2026-12-31,2,upload_bytes,100",
		"alice,2026-12-01,2026-12-31,2,download_bytes,40",
		"alice,2026-12-01,2026-12-31,2,requests,3",
	}
	if len(lines) != len(want) {
		t.Fatalf("CSV 行数=%d want %d: %q", len(lines), len(want), lines)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("CSV 第 %d 行=%q want %q", i, lines[i], want[i])
		}
	}
}

// TestRenderUsageCSV_DeterministicAndEscaped：额外 kind 按名排序（可 diff），字段转义（RFC 4180）。
func TestRenderUsageCSV_DeterministicAndEscaped(t *testing.T) {
	t.Parallel()
	reps := []UsageSummary{{
		Owner: `a,b"c`, From: "2026-01-01", To: "2026-01-02", Days: 2,
		Kinds: UsageDay{
			usageKindUpload:   1,
			usageKindDownload: 2,
			"zz_kind":         3,
			"aa_kind":         4,
			"mm_kind":         5,
		},
	}}
	want := "owner,from,to,days,kind,value\r\n" +
		`"a,b""c",2026-01-01,2026-01-02,2,upload_bytes,1` + "\r\n" +
		`"a,b""c",2026-01-01,2026-01-02,2,download_bytes,2` + "\r\n" +
		`"a,b""c",2026-01-01,2026-01-02,2,aa_kind,4` + "\r\n" +
		`"a,b""c",2026-01-01,2026-01-02,2,mm_kind,5` + "\r\n" +
		`"a,b""c",2026-01-01,2026-01-02,2,zz_kind,3` + "\r\n"
	// 多次渲染必须字节一致（额外 kind 的 map 迭代顺序不得泄漏到 CSV）。
	for i := range 40 {
		if got := RenderUsageCSV(reps); got != want {
			t.Fatalf("第 %d 次渲染不确定/不符（额外 kind 应排序）:\ngot:  %q\nwant: %q", i, got, want)
		}
	}
	// 空报告：仅表头。
	if got := RenderUsageCSV(nil); got != "owner,from,to,days,kind,value\r\n" {
		t.Fatalf("空报告应仅表头，got %q", got)
	}
}

// TestUsageReport_ReportsAndNilSafe：Reports 各分支 + nil 安全访问器 + RecordUsage 包装。
func TestUsageReport_ReportsAndNilSafe(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)

	// 全部查询：ListTenantIDs 为 nil ⇒ 回落 anonymous（且去重不多补一次）。
	{
		st := NewUsageStore(nil, "", testLogger())
		st.RecordUsageAt("anonymous", usageKindUpload, 11, day)
		u := NewUsageReport(UsageReportDeps{Store: func() *UsageStore { return st }, ListTenantIDs: nil})
		got := u.Reports("", true, "2026-12-01", "2026-12-31")
		if len(got) != 1 || got[0].Owner != "anonymous" || got[0].Kinds[usageKindUpload] != 11 {
			t.Fatalf("nil ListTenantIDs 应回落 anonymous: %+v", got)
		}
	}
	// 全部查询：无任何数据 ⇒ 空切片（非 nil 的返回契约不影响断言，但必须长度 0）。
	{
		u := NewUsageReport(UsageReportDeps{Store: func() *UsageStore { return NewUsageStore(nil, "", testLogger()) }})
		if got := u.Reports("", true, "2026-01-01", "2026-01-02"); len(got) != 0 {
			t.Fatalf("无数据全部查询应空，got %+v", got)
		}
	}
	// store 未装配 ⇒ 空切片。
	{
		u := NewUsageReport(UsageReportDeps{})
		if got := u.Reports("alice", false, "2026-01-01", "2026-01-02"); len(got) != 0 {
			t.Fatalf("store 未装配应空，got %+v", got)
		}
	}
	// nil 安全访问器 + RecordUsage（当前时间）写入今日桶。
	{
		var nilU *UsageReport
		if nilU.store() != nil || nilU.isAdmin("x") || nilU.listTenantIDs() != nil {
			t.Fatal("nil 载体访问器应返回零值")
		}
		if nilU.now().IsZero() {
			t.Fatal("nil 载体 now 应返回 time.Now（非零）")
		}
		st := NewUsageStore(nil, "", testLogger())
		st.RecordUsage("alice", usageKindUpload, 13)
		today := time.Now().Format(timeLayoutDate)
		if d := st.Daily("alice", today); d[usageKindUpload] != 13 {
			t.Fatalf("RecordUsage 应写入今日桶: %+v", d)
		}
	}
}
