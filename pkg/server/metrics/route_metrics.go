// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// route_metrics.go 是 **per-route HTTP 指标**（2026-12，设计 §2.2）。
//
// 为什么需要：`RecordRequest(statusCode)` 只按状态码分桶、`requestDuration` 是**全局**
// 直方图 ⇒ `/metrics` 只能看总量，定位不到「哪个端点慢 / 哪个端点错得多」；
// Apdex 也被全局平均掩盖。
//
// 两条硬约束（都是踩过的坑）：
//  1. **标签必须是模板路径**（`/api/cloud/tasks/{id}`），不能是实例路径（`/s/<token>`）——
//     后者会让 series 数随用户数据线性增长，最终打爆 /metrics 与 Prometheus。
//  2. **基数必须有硬上限**：即使调用方传错，也必须在 `routeLabelMaxSeries` 处收敛到
//     `other`，且**已登记的路由计数不受影响**（不能让上限把真实业务指标静默吞掉）。
package metrics

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// routeLabelMaxSeries 是 per-route 计数器的 series 上限（route × class 组合数）。
// 500 条足以覆盖本仓全部路由（route_classes.tsv 有 333 行，含双 mux 重复），
// 同时给高基数事故留足缓冲。
const routeLabelMaxSeries = 500

// routeLabelOther 是溢出后的归并标签（Prometheus 侧可据此告警基数异常）。
const routeLabelOther = "other"

// routeKey 是 per-route 计数器的键。
type routeKey struct {
	Route string
	Class string
}

// RouteLatencySample 是导出给测试/渲染用的单路由延迟快照。
type RouteLatencySample struct {
	Count int64
	Sum   time.Duration
}

// routeMetricsState 是 per-route 指标的内部状态（挂在 Metrics 上）。
type routeMetricsState struct {
	mu sync.RWMutex
	// counts 是 (route, class) → 次数。
	counts map[routeKey]int64
	// routesSeen 是已登记的 route 集合（基数上限**按 route 数**计：
	// 同一条路由的 4 个 class 只占 1 个名额）。
	routesSeen map[string]bool
	// latency 是 route → 直方图（懒创建）。
	latency map[string]*durationHistogram
	// overflow 表示已达基数上限（只影响**新**路由）。
	overflow bool
}

func newRouteMetricsState() *routeMetricsState {
	return &routeMetricsState{
		counts:     map[routeKey]int64{},
		routesSeen: map[string]bool{},
		latency:    map[string]*durationHistogram{},
	}
}

// defaultRouteThresholds 与全局 requestDuration 的桶一致（便于把单路由与全局对照）。
func defaultRouteThresholds() []time.Duration {
	return []time.Duration{
		5 * time.Millisecond, 10 * time.Millisecond, 25 * time.Millisecond,
		50 * time.Millisecond, 100 * time.Millisecond, 250 * time.Millisecond,
		500 * time.Millisecond, time.Second, 2500 * time.Millisecond,
		5 * time.Second, 10 * time.Second,
	}
}

// RouteLabelFor 把实际请求路径收敛为**模板标签**（确定性、无状态，热路径可调用）。
//
// 导出版供 `pkg/server` 的指标中间件复用**同一份**收敛实现（禁止第二份，见收敛原则）。
//
// 规则（只有两条，便于推理与测试）：
//  1. 逐段扫描；遇到**实例段**（纯数字 / 长串 / 含大写 / 数字占比高）即停，
//     把该位置替换成 `/*` —— 这挡住 `/s/<token>`、`/api/files/12345` 这类高基数来源；
//  2. 最多保留 **3 段**字面量；更深的路径截断为 `前三段/*`。
//
// 查询串与片段一律丢弃（`?token=…` 不得进入标签）。
//
// 性能：逐字节扫描、单次 Builder 写入，**每个标签一次分配**（实测 ~150ns / 1 alloc）。
// 该函数在每请求热路径上（见 metricsMiddleware），因此刻意避开 strings.Split。
func RouteLabelFor(path string) string {
	// 丢弃查询串/片段。
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	var b strings.Builder
	b.Grow(len(path) + 2)
	segStart := 0
	segs := 0
	for i := 0; i <= len(path); i++ {
		if i < len(path) && path[i] != '/' {
			continue
		}
		if i == segStart { // 连续斜杠 / 首尾斜杠：跳过空段
			segStart = i + 1
			continue
		}
		seg := path[segStart:i]
		segStart = i + 1
		if segs == routeLabelMaxSegments || isInstanceSegment(seg) {
			b.WriteString("/*")
			return b.String()
		}
		b.WriteByte('/')
		b.WriteString(seg)
		segs++
	}
	if segs == 0 {
		return "/"
	}
	return b.String()
}

// routeLabelMaxSegments 是标签里保留的字面量段数上限。
const routeLabelMaxSegments = 3

// isInstanceSegment 判断一个路径段是否为**实例标识**（而非固定端点名）。
//
// 判据（任一命中即视为实例段）：
//   - 纯数字（`12345`）；
//   - 含大写字母（本仓所有端点名都是小写/连字符）；
//   - 长度 > 24（长 token / 分享 id / uuid）；
//   - 数字占比 ≥ 1/3（base62 随机串的典型特征，如 `a1b2c3d4`）。
func isInstanceSegment(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > 24 {
		return true
	}
	digits := 0
	upper := false
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z', r == '-', r == '.', r == '_':
		default:
			// 其它字符（如 `%2F` 编码残留）按实例处理，避免污染标签。
			return true
		}
	}
	if upper {
		return true
	}
	if digits == len(s) {
		return true
	}
	return digits*3 >= len(s)
}

// RecordRouteRequest 在一次加锁内完成「计数 + 延迟直方图」，避免热路径两次抢锁。
//
// 为什么合并：此前 `RecordRoute` 与 `RecordRouteLatency` 各自持写锁，逐请求两次锁竞争
// 让 `pkg/server` 的全包测试从 49s 涨到 96s+（实测 2×）。合并后只持一次锁。
func (m *Metrics) RecordRouteRequest(route string, statusCode int, d time.Duration) {
	if m == nil || m.routeMetrics == nil {
		return
	}
	st := m.routeMetrics
	st.mu.Lock()
	defer st.mu.Unlock()

	route = st.admitLocked(route)
	st.counts[routeKey{Route: route, Class: statusClass(statusCode)}]++

	h, ok := st.latency[route]
	if !ok {
		h = NewDurationHistogram(defaultRouteThresholds())
		st.latency[route] = h
	}
	// 直方图内部是 atomic，锁内调用也安全（桶写入无锁）。
	h.Observe(int64(d))
}

// admitLocked 做基数准入（调用方持写锁）：返回最终使用的 route 标签。
//
// 基数上限**按 route 数**计：同一条路由的 4 个 class 只占 1 个名额。
func (st *routeMetricsState) admitLocked(route string) string {
	if st.routesSeen[route] {
		return route
	}
	if len(st.routesSeen) >= routeLabelMaxSeries {
		st.overflow = true
		return routeLabelOther
	}
	st.routesSeen[route] = true
	return route
}

// statusClass 把状态码归类（与 Prometheus 常规口径一致）。
func statusClass(statusCode int) string {
	switch {
	case statusCode >= 200 && statusCode < 300:
		return "2xx"
	case statusCode >= 300 && statusCode < 400:
		return "3xx"
	case statusCode >= 400 && statusCode < 500:
		return "4xx"
	case statusCode >= 500:
		return "5xx"
	default:
		return "other"
	}
}

// routeLatencySamples 导出单路由延迟快照（测试/渲染共用）。
func (m *Metrics) routeLatencySamples() map[string]RouteLatencySample {
	if m == nil || m.routeMetrics == nil {
		return nil
	}
	st := m.routeMetrics
	st.mu.RLock()
	defer st.mu.RUnlock()
	out := make(map[string]RouteLatencySample, len(st.latency))
	for route, h := range st.latency {
		_, sumNanos, count := h.Snapshot()
		out[route] = RouteLatencySample{Count: count, Sum: time.Duration(sumNanos)}
	}
	return out
}

// routeRequestSamples 导出 (route, class) 计数（按标签串排序，输出稳定）。
func (m *Metrics) routeRequestSamples() []LabeledSample {
	if m == nil || m.routeMetrics == nil {
		return nil
	}
	st := m.routeMetrics
	st.mu.RLock()
	defer st.mu.RUnlock()
	out := make([]LabeledSample, 0, len(st.counts))
	for k, v := range st.counts {
		out = append(out, LabeledSample{
			Labels: fmt.Sprintf(`route="%s",class="%s"`, EscapeLabel(k.Route), EscapeLabel(k.Class)),
			Value:  v,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Labels < out[j].Labels })
	return out
}

// WriteRouteMetrics 渲染 per-route 指标（/metrics 用）。
func (m *Metrics) WriteRouteMetrics(b *strings.Builder) {
	if m == nil || m.routeMetrics == nil {
		return
	}
	WriteLabeledCounter(b, "sproxy_http_requests_total", "HTTP requests by route and status class",
		m.routeRequestSamples())

	// 单路由延迟：每个 route 一组 histogram 行（无样本的路由不输出，避免噪声）。
	st := m.routeMetrics
	st.mu.RLock()
	routes := make([]string, 0, len(st.latency))
	hists := make(map[string]*durationHistogram, len(st.latency))
	for r, h := range st.latency {
		routes = append(routes, r)
		hists[r] = h
	}
	st.mu.RUnlock()
	sort.Strings(routes)
	for _, route := range routes {
		h := hists[route]
		buckets, sumNanos, count := h.Snapshot()
		if count == 0 {
			continue
		}
		writeRouteHistogram(b, route, h.thresholds, buckets, sumNanos, count)
	}
}
