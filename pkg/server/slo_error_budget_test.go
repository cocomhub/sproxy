// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// slo_error_budget_test.go 覆盖 SLO **错误预算**（配置驱动）的端到端链路：
// 配置 → Registry 装配 → metricsMiddleware 观测 → /metrics 渲染。
//
// 与 slo_metrics_test.go 的分工：那里测 Apdex/p99 直方图（「现在好不好」），这里测
// 错误预算（「**还剩多少失败额度**」，即发布前置条件）。
//
// 断言重点：
//  1. 未配置 `slo.objectives` ⇒ /metrics 里**整组不出现**（可选能力，零成本）；
//  2. 配置非法（objective 越界 / window 无法解析 / 重名）⇒ 装配期返回 error（不静默降级）；
//  3. 观测链路（**走真实中间件链**）：5xx 计入失败、2xx/4xx 计入成功，每请求恰好一次；
//  4. 渲染口径：budget/remaining/ratio/burn_rate 与 pkg/server/slo 的 Snapshot 一致。

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/server/alerts"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/server/slo"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestNewSLORegistry_NotConfigured 未配置 ⇒ nil（nil Registry 是空操作，热路径零成本）。
func TestNewSLORegistry_NotConfigured(t *testing.T) {
	t.Parallel()
	r, err := newSLORegistry(&config.Config{})
	if err != nil {
		t.Fatalf("未配置不应报错: %v", err)
	}
	if r != nil {
		t.Fatal("未配置应返回 nil（nil Registry 是空操作，避免热路径判空）")
	}
	// nil 接收者调用必须安全。
	r.Observe(true)
	if r.Len() != 0 {
		t.Fatalf("nil Len 应为 0")
	}
}

// TestNewSLORegistry_Configured 已配置 ⇒ 可用 Registry，且条数与 name 一致。
func TestNewSLORegistry_Configured(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{SLO: config.SLOConfig{Objectives: []config.SLOObjective{
		{Name: "http_availability", Objective: 0.999, Window: "720h", Steps: 720},
		{Name: "upload_success", Objective: 0.99},
	}}}
	r, err := newSLORegistry(cfg)
	if err != nil {
		t.Fatalf("newSLORegistry: %v", err)
	}
	if r.Len() != 2 {
		t.Fatalf("Len = %d，期望 2", r.Len())
	}
	snaps := r.Snapshots()
	if len(snaps) != 2 || snaps[0].Name != "http_availability" || snaps[1].Name != "upload_success" {
		t.Fatalf("快照应按 name 升序返回两条，got %+v", snaps)
	}
}

// TestNewSLORegistry_InvalidConfigRejected 配置非法必须报错（不静默降级成「永不告警」）。
//
// 覆盖的是**装配层**的失败面（config→slo 转换 + slo.NewRegistry 的合法性判定）；
// config 包内的用例只测 duration 解析，两者互补不重复。
func TestNewSLORegistry_InvalidConfigRejected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  *config.Config
	}{
		{
			name: "objective 为 0",
			cfg: &config.Config{SLO: config.SLOConfig{Objectives: []config.SLOObjective{
				{Name: "http", Objective: 0},
			}}},
		},
		{
			name: "objective >= 1",
			cfg: &config.Config{SLO: config.SLOConfig{Objectives: []config.SLOObjective{
				{Name: "http", Objective: 1},
			}}},
		},
		{
			name: "缺 name",
			cfg: &config.Config{SLO: config.SLOConfig{Objectives: []config.SLOObjective{
				{Objective: 0.999},
			}}},
		},
		{
			name: "window 无法解析",
			cfg: &config.Config{SLO: config.SLOConfig{Objectives: []config.SLOObjective{
				{Name: "http", Objective: 0.999, Window: "30days"},
			}}},
		},
		{
			name: "重名",
			cfg: &config.Config{SLO: config.SLOConfig{Objectives: []config.SLOObjective{
				{Name: "http", Objective: 0.999},
				{Name: "http", Objective: 0.99},
			}}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := newSLORegistry(tc.cfg); err == nil {
				t.Fatal("应报错：配置错误必须装配期 fail-closed（配了但永不生效是 B4/B9 那类缺陷）")
			}
		})
	}
}

// TestMetricsMiddleware_ObservesSLOThroughRealChain 走**真实中间件链**断言观测口径：
// 5xx 记失败、2xx/4xx 记成功，且每请求恰好一次。
//
// 为什么必须走链而不是直接调 Registry.Observe：判据（`statusCode < 500`）写在
// metricsMiddleware 里，直接调 Registry 就绕开了被测代码——变异（把判据反过来）
// 不会被发现（本仓已有此类假绿前例）。
func TestMetricsMiddleware_ObservesSLOThroughRealChain(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/notfound", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) })
	mux.HandleFunc("/boom", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })

	reg, err := slo.NewRegistry([]slo.Policy{{Name: "http", Objective: 0.5, Window: time.Hour, Steps: 60}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	h := &Handlers{metrics: metrics.NewMetrics(), sloRegistry: reg}
	h.logger = slog.New(slog.DiscardHandler)
	ts := httptest.NewServer(h.metricsMiddleware(mux))
	t.Cleanup(ts.Close)

	client := &http.Client{Transport: netutil.IsolatedTransport()}
	t.Cleanup(client.CloseIdleConnections)
	for _, path := range []string{"/ok", "/notfound", "/boom"} {
		resp, gerr := client.Get(ts.URL + path)
		if gerr != nil {
			t.Fatalf("GET %s: %v", path, gerr)
		}
		_ = resp.Body.Close()
	}

	testutil.WaitFor(t, testutil.ScaleTimeout(2*time.Second), func() bool {
		snap, ok := reg.SnapshotOf("http")
		return ok && snap.Total == 3
	}, "metricsMiddleware 应记录 3 次 SLO 观测（每请求恰好一次）")

	snap, _ := reg.SnapshotOf("http")
	if snap.Bad != 1 {
		t.Fatalf("只有 5xx 计失败（1 次），got Bad=%d（4xx 属客户端问题，不计服务端失败）", snap.Bad)
	}
}

// TestRenderErrorBudgetMetrics_NotConfiguredEmitsNothing 未配置 ⇒ 整组不输出
// （与 gauge 语义一致：指标不存在 = 未启用该能力）。
func TestRenderErrorBudgetMetrics_NotConfiguredEmitsNothing(t *testing.T) {
	t.Parallel()
	h := &Handlers{} // sloRegistry 为 nil
	var b strings.Builder
	h.renderErrorBudgetMetrics(&b)
	if out := b.String(); out != "" {
		t.Fatalf("未配置 SLO 时不应输出任何指标，got %q", out)
	}
}

// TestRenderErrorBudgetMetrics_EmitsAllSeries 已配置 ⇒ 输出 7 个指标族、每族一条 series，
// 且数值与 Snapshot 一致（10 次观测、2 失败 ⇒ 允许 5、剩 3、ratio 0.6、burn 0.4）。
func TestRenderErrorBudgetMetrics_EmitsAllSeries(t *testing.T) {
	t.Parallel()
	r, err := slo.NewRegistry([]slo.Policy{
		{Name: "http", Objective: 0.5, Window: time.Hour, Steps: 60},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	for range 8 {
		r.Observe(true)
	}
	for range 2 {
		r.Observe(false)
	}
	h := &Handlers{sloRegistry: r}
	var b strings.Builder
	h.renderErrorBudgetMetrics(&b)
	out := b.String()

	wantLines := []string{
		`# TYPE sproxy_slo_requests_total counter`,
		`sproxy_slo_requests_total{slo="http"} 10`,
		`# TYPE sproxy_slo_failed_total counter`,
		`sproxy_slo_failed_total{slo="http"} 2`,
		`# TYPE sproxy_slo_error_budget_total gauge`,
		`sproxy_slo_error_budget_total{slo="http"} 5`,
		`# TYPE sproxy_slo_error_budget_remaining gauge`,
		`sproxy_slo_error_budget_remaining{slo="http"} 3`,
		`# TYPE sproxy_slo_error_budget_ratio gauge`,
		`sproxy_slo_error_budget_ratio{slo="http"} 0.6`,
		`# TYPE sproxy_slo_burn_rate gauge`,
		`sproxy_slo_burn_rate{slo="http"} 0.4`,
		`# TYPE sproxy_slo_objective gauge`,
		`sproxy_slo_objective{slo="http"} 0.5`,
	}
	for _, want := range wantLines {
		if !strings.Contains(out, want) {
			t.Errorf("输出缺 %q\n完整输出:\n%s", want, out)
		}
	}
}

// TestRenderErrorBudgetMetrics_EscapesLabelName SLO name 含引号/反斜杠时必须转义
// （否则畸形文本会让整次抓取失败——与 EscapeLabel 的既有约束同源）。
func TestRenderErrorBudgetMetrics_EscapesLabelName(t *testing.T) {
	t.Parallel()
	r, err := slo.NewRegistry([]slo.Policy{
		{Name: `weird"name\with`, Objective: 0.9, Window: time.Hour, Steps: 60},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	r.Observe(true)
	h := &Handlers{sloRegistry: r}
	var b strings.Builder
	h.renderErrorBudgetMetrics(&b)
	out := b.String()
	if !strings.Contains(out, `slo="weird\"name\\with"`) {
		t.Fatalf("标签值应被转义（反斜杠/引号），got:\n%s", out)
	}
}

// TestErrorBudget_ExhaustedIsVisibleWhenBurnedOut 预算烧穿时 remaining=0（不为负）、
// burn_rate > 1 —— 这是「该停止发布」的可观测信号。
func TestErrorBudget_ExhaustedIsVisibleWhenBurnedOut(t *testing.T) {
	t.Parallel()
	r, err := slo.NewRegistry([]slo.Policy{
		{Name: "http", Objective: 0.9, Window: time.Hour, Steps: 60},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	// 100 次观测、50 次失败：允许 10 次 ⇒ 烧穿到 0，burn = 5。
	for range 50 {
		r.Observe(true)
	}
	for range 50 {
		r.Observe(false)
	}
	snap, ok := r.SnapshotOf("http")
	if !ok {
		t.Fatal("应能查到 http")
	}
	if !snap.Exhausted() {
		t.Fatalf("应判定为预算耗尽，got %+v", snap)
	}
	if snap.Remaining != 0 {
		t.Fatalf("剩余预算应钳到 0（不为负），got %d", snap.Remaining)
	}
	if snap.BurnRate < 4.99 || snap.BurnRate > 5.01 {
		t.Fatalf("burn_rate 应约 5.0（50%% 失败 / 10%% 允许），got %v", snap.BurnRate)
	}

	h := &Handlers{sloRegistry: r}
	var b strings.Builder
	h.renderErrorBudgetMetrics(&b)
	out := b.String()
	if !strings.Contains(out, `sproxy_slo_error_budget_remaining{slo="http"} 0`) {
		t.Errorf("剩余预算应为 0，输出:\n%s", out)
	}
	if !strings.Contains(out, `sproxy_slo_burn_rate{slo="http"} 5`) {
		t.Errorf("burn_rate 应为 5，输出:\n%s", out)
	}
}

// TestWireSLOAlertBudget 装配层把 SLO 预算接到告警引擎（配置了 objectives 才接）。
//
// 这条锁「两条能力真的连上了」：slo 包与 alerts 包各自的单测都不覆盖接线，
// 而「两个包都测过、之间没接」正是本仓反复出现的缺陷形态（B4/B9/B12 同族）。
func TestWireSLOAlertBudget(t *testing.T) {
	t.Parallel()
	newH := func(sloN int, withEngine bool) *Handlers {
		policies := make([]slo.Policy, 0, sloN)
		for i := range sloN {
			policies = append(policies, slo.Policy{Name: "s" + string(rune('a'+i)), Objective: 0.5, Window: time.Hour, Steps: 60})
		}
		reg, err := slo.NewRegistry(policies)
		if err != nil {
			t.Fatalf("NewRegistry: %v", err)
		}
		h := &Handlers{sloRegistry: reg}
		if withEngine {
			h.alertEngine = alerts.NewFromConfig(config.AlertConfig{
				Enabled: true,
				Rules:   []config.AlertRule{{Source: config.SourceSLOErrorBudget, Threshold: 5, Channels: []string{"wecom"}}},
			}, slog.New(slog.DiscardHandler))
		}
		return h
	}

	// 未配置 SLO ⇒ 不注入 reader（nil 保持零成本）。
	if h := newH(0, true); h != nil {
		h.wireSLOAlertBudget() // 不得 panic
	}
	// 有 SLO 但无告警引擎 ⇒ 不 panic。
	if h := newH(1, false); h != nil {
		h.wireSLOAlertBudget()
	}
	// 两者齐备 ⇒ reader 注入成功且返回映射后的快照。
	h := newH(2, true)
	t.Cleanup(h.alertEngine.Close)
	h.wireSLOAlertBudget()
	h.sloRegistry.Observe(true)
	h.sloRegistry.Observe(false)
	if h.alertEngine == nil {
		t.Fatal("应装配告警引擎")
	}
	// 通过 checkSLOBudgets 的可见行为验证注入生效：burn rate 高 ⇒ 触发告警。
	// 这里只断言「reader 已被设置」——具体判定由 alerts 包用例覆盖。
	if !h.alertEngine.HasSLOReader() {
		t.Fatal("配置了 slo.objectives 时应注入 SLO reader（否则预算告警永不触发）")
	}
}
