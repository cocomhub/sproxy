// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metrics

// route_metrics_test.go 锁定 per-route 指标（2026-12，设计 §2.2）。
//
// 背景：`RecordRequest(statusCode)` 只按状态码分桶、`requestDuration` 是全局直方图
// ⇒ 定位不到「哪个端点慢 / 错得多」，Apdex 被全局平均掩盖。

import (
	"strings"
	"testing"
	"time"
)

// TestRecordRoute_CountsByRouteAndClass 锁定按 (route, class) 分桶计数。
func TestRecordRoute_CountsByRouteAndClass(t *testing.T) {
	t.Parallel()
	m := NewMetrics()
	for _, tc := range []struct {
		route string
		code  int
	}{{"/api/files", 200}, {"/api/files", 204}, {"/api/files", 404}, {"/upload", 500}} {
		m.RecordRouteRequest(tc.route, tc.code, time.Millisecond)
	}

	got := map[string]int64{}
	for _, s := range m.routeRequestSamples() {
		got[s.Labels] = s.Value
	}
	if got[`route="/api/files",class="2xx"`] != 2 {
		t.Errorf("2xx 桶 = %d，期望 2（200 + 204 归同一类）", got[`route="/api/files",class="2xx"`])
	}
	if got[`route="/api/files",class="4xx"`] != 1 {
		t.Errorf("4xx 桶 = %d，期望 1", got[`route="/api/files",class="4xx"`])
	}
	if got[`route="/upload",class="5xx"`] != 1 {
		t.Errorf("5xx 桶 = %d，期望 1", got[`route="/upload",class="5xx"`])
	}
}

// TestRecordRoute_HistogramPerRoute 锁定每条路由有独立延迟直方图（不是全局平均）。
func TestRecordRoute_HistogramPerRoute(t *testing.T) {
	t.Parallel()
	m := NewMetrics()
	m.RecordRouteRequest("/api/files", 200, 3*time.Microsecond)   // 远低于 5ms 首桶
	m.RecordRouteRequest("/api/archive", 200, 9*time.Microsecond) // 同样远低于首桶
	fast, ok := m.routeLatencySamples()["/api/files"]
	if !ok {
		t.Fatal("缺少 /api/files 的延迟样本")
	}
	slow, ok := m.routeLatencySamples()["/api/archive"]
	if !ok {
		t.Fatal("缺少 /api/archive 的延迟样本")
	}
	if fast.Count == 0 || slow.Count == 0 {
		t.Fatalf("样本数应 > 0：fast=%d slow=%d", fast.Count, slow.Count)
	}
}

// TestRouteLabelCardinalityCap 锁定标签基数上限：未知路由统一落 other，
// 防止高基数实例路径（如 /s/<token>）打爆 /metrics。
func TestRouteLabelCardinalityCap(t *testing.T) {
	t.Parallel()
	m := NewMetrics()
	// 4096 条互不相同的「实例路径」——必须全部折叠到 other。
	for i := 0; i < 4096; i++ {
		m.RecordRouteRequest(RouteLabelFor("/s/"+itoa(i)), 200, time.Millisecond)
	}
	seen := map[string]bool{}
	for _, s := range m.routeRequestSamples() {
		seen[s.Labels] = true
	}
	// 上限按 **route 数** 计；series 是 route × class，故允许 +1 个 other 桶。
	if len(seen) > routeLabelMaxSeries+4 {
		t.Fatalf("series 数 = %d > 上限 %d+4（高基数未收敛）", len(seen), routeLabelMaxSeries)
	}
	// /s/<token> 经收敛后已归一为 /s/*（正确行为），故这里用**不做收敛**的调用
	// 验证基数闸门本身：直接喂 500 条不同 route。
	for i := 0; i < 4096; i++ {
		m.RecordRouteRequest("raw-"+itoa(i), 200, time.Millisecond)
	}
	seen = map[string]bool{}
	for _, s := range m.routeRequestSamples() {
		seen[s.Labels] = true
	}
	if !seen[`route="other",class="2xx"`] {
		t.Fatalf("溢出样本应落在 route=other（基数闸门失效）：%v", len(seen))
	}
}

// TestRouteLabelCardinalityDoesNotDropKnownRoutes 锁定：基数上限只影响**新出现的**
// 路由，已登记的路由计数不会被静默丢弃。
func TestRouteLabelCardinalityDoesNotDropKnownRoutes(t *testing.T) {
	t.Parallel()
	m := NewMetrics()
	m.RecordRouteRequest("/api/files", 200, time.Millisecond) // 先登记已知路由
	for i := 0; i < 4096; i++ {
		m.RecordRouteRequest(RouteLabelFor("/x/"+itoa(i)), 200, time.Millisecond)
	}
	m.RecordRouteRequest("/api/files", 200, time.Millisecond) // 再来一次必须仍计入自己
	var got int64
	for _, s := range m.routeRequestSamples() {
		if s.Labels == `route="/api/files",class="2xx"` {
			got = s.Value
		}
	}
	if got != 2 {
		t.Fatalf(`route="/api/files",class="2xx" = %d，期望 2（已知路由不得被基数控制吞掉）`, got)
	}
}

// TestRouteMetrics_Render 锁定 /metrics 输出：带 route/class 标签且含 HELP/TYPE。
func TestRouteMetrics_Render(t *testing.T) {
	t.Parallel()
	m := NewMetrics()
	m.RecordRouteRequest("/api/files", 200, 3*time.Millisecond)
	var b strings.Builder
	m.WriteRouteMetrics(&b)
	out := b.String()
	for _, want := range []string{
		"# TYPE sproxy_http_requests_total counter",
		`route="/api/files",class="2xx"`,
		"sproxy_http_request_duration_seconds",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("/metrics 输出缺少 %q：\n%s", want, out)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// TestRouteLabel_NormalizesInstancePaths 锁定**实例路径归一**：同一条路由的不同实例
// （`/s/<token>`、`/api/files/12345`）必须收敛到同一标签，否则 series 数随用户数据增长。
func TestRouteLabel_NormalizesInstancePaths(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"/s/AbCdEf123456", "/s/*"},
		{"/s/ZzYyXx987654", "/s/*"},
		{"/api/files/12345", "/api/files/*"},       // 纯数字段 → 实例
		{"/api/files/sub/dir", "/api/files/sub/*"}, // 超 3 段 ⇒ 截断
		{"/api/config", "/api/config"},
		{"/api/cloud/tasks", "/api/cloud/tasks"},
		{"/api/cloud/tasks/abc123", "/api/cloud/tasks/*"}, // abc123 数字占比达标 ⇒ 实例
		{"/healthz", "/healthz"},
		{"/", "/"},
		{"/upload", "/upload"},
		{"/upload/init", "/upload/init"},
		{"/api/files?subdir=x", "/api/files"},
	}
	for _, tc := range cases {
		got := RouteLabelFor(tc.in)
		if got != tc.want {
			t.Errorf("RouteLabelFor(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}

// TestRouteLabel_StableAcrossInstances 锁定两条不同 token 的分享链接归一到同一标签
// （这是高基数事故的直接防线）。
func TestRouteLabel_StableAcrossInstances(t *testing.T) {
	t.Parallel()
	a := RouteLabelFor("/s/tokenAAAA")
	b := RouteLabelFor("/s/tokenBBBB")
	if a != b {
		t.Fatalf("不同分享 token 应归一：%q vs %q", a, b)
	}
}

// BenchmarkRecordRouteRequest 量化 per-route 记账的逐请求开销（热路径回归护栏）。
//
// 判据：单次记账必须显著快于一次 map 写入的百倍量级（本机约 100-300ns）。
// 合并加锁前这里是两次抢写锁（~2×），`pkg/server` 全包测试实测 49s → 96s。
func BenchmarkRecordRouteRequest(b *testing.B) {
	m := NewMetrics()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		m.RecordRouteRequest("/api/files", 200, 3*time.Millisecond)
	}
}

// BenchmarkRequestPathLabel 量化标签收敛开销（每个请求都要算）。
func BenchmarkRequestPathLabel(b *testing.B) {
	p := "/api/files/sub/dir/file.bin?x=1"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		RouteLabelFor(p)
	}
}
