// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/telemetry"
)

func doThroughMiddleware(h *Handlers, method, path, traceparent string) (*httptest.ResponseRecorder, *bytes.Buffer) {
	var out bytes.Buffer
	wrapped := h.requestLogMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 验证 ctx 里已有 SpanContext
		if _, ok := telemetry.FromContext(r.Context()); !ok {
			tFatalfAlive("no SpanContext in ctx")
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	}))
	req := httptest.NewRequest(method, path, nil)
	if traceparent != "" {
		req.Header.Set("Traceparent", traceparent)
	}
	rr := httptest.NewRecorder()
	wrapped.ServeHTTP(rr, req)
	return rr, &out
}

func tFatalfAlive(format string, args ...any) { panic(strings.TrimSpace("alive:" + format)) }

func TestRequestLog_NoHeader(t *testing.T) {
	h := &Handlers{}
	h.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	rr, _ := doThroughMiddleware(h, "GET", "/api/files", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	got := rr.Header().Get("Traceparent")
	if _, _, ok := telemetry.ParseTraceparent(got); !ok {
		t.Fatalf("response Traceparent = %q, invalid", got)
	}
}

func TestRequestLog_NoHeader_SelfGeneratedHasSpanContext(t *testing.T) {
	h := &Handlers{}
	h.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	var seen telemetry.SpanContext
	wrapped := h.requestLogMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sc, _ := telemetry.FromContext(r.Context())
		seen = sc
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest("GET", "/x", nil)
	rr := httptest.NewRecorder()
	wrapped.ServeHTTP(rr, req)
	if len(seen.TraceID) != 32 || len(seen.SpanID) != 16 {
		t.Fatalf("SpanContext = %+v, want 32/16", seen)
	}
}

func TestRequestLog_InheritTraceID(t *testing.T) {
	parent := telemetry.NewTraceparent(strings.Repeat("a", 32), strings.Repeat("b", 16))
	var seen telemetry.SpanContext
	h := &Handlers{}
	h.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	wrapped := h.requestLogMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = telemetry.FromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("Traceparent", parent)
	rr := httptest.NewRecorder()
	wrapped.ServeHTTP(rr, req)
	if seen.TraceID != strings.Repeat("a", 32) || len(seen.SpanID) != 16 || seen.SpanID == strings.Repeat("b", 16) {
		t.Fatalf("SpanContext = %+v, want inherited trace + new span", seen)
	}
}

// TestRequestLog_NoDuplicateTraceAttrs 验证"收到请求/请求完成"日志经 WithContextHandler
// 自动注入 trace_id/span_id 时不会重复（生产 logger 已用 WithContextHandler 包装，
// 中间件 ctx 又带 SpanContext，显式传参会导致每行出现两对 trace_id/span_id）。
func TestRequestLog_NoDuplicateTraceAttrs(t *testing.T) {
	var buf bytes.Buffer
	h := &Handlers{}
	h.logger = slog.New(telemetry.WithContextHandler(
		slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	wrapped := h.requestLogMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest("GET", "/api/files", nil)
	rr := httptest.NewRecorder()
	wrapped.ServeHTTP(rr, req)

	out := strings.TrimSpace(buf.String())
	if out == "" {
		t.Fatal("expected request log output")
	}
	for line := range strings.SplitSeq(out, "\n") {
		if n := strings.Count(line, "trace_id="); n > 1 {
			t.Fatalf("duplicate trace_id (%d) in line: %s", n, line)
		}
		if n := strings.Count(line, "span_id="); n > 1 {
			t.Fatalf("duplicate span_id (%d) in line: %s", n, line)
		}
	}
}

// fakeTracer 是测试用 telemetry.Tracer：写入固定 SpanContext，记录 end 调用。
type fakeTracer struct {
	started int
	ended   int
}

func (f *fakeTracer) StartSpan(ctx context.Context, name string) (context.Context, func()) {
	f.started++
	sc := telemetry.SpanContext{TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("2", 16)}
	ctx = context.WithValue(ctx, telemetry.SpanContextKey{}, sc)
	return ctx, func() { f.ended++ }
}

func (f *fakeTracer) Inject(ctx context.Context, c telemetry.Carrier) {
	if sc, ok := telemetry.FromContext(ctx); ok {
		c.Set("traceparent", telemetry.NewTraceparent(sc.TraceID, sc.SpanID))
	}
}

// TestRequestLog_TracerBridge 验证 requestlog 中间件接通 telemetry.Tracer 后：
//  1. 到达 handler 的 ctx 携带 fake tracer 写入的 SpanContext（TraceID/SpanID）；
//  2. 响应头 Traceparent 从该 SpanContext 回显（32/16 hex）；
//  3. end() 在请求完成后被调用一次（span 生命周期覆盖请求处理）。
func TestRequestLog_TracerBridge(t *testing.T) {
	ft := &fakeTracer{}
	h := &Handlers{tracer: ft}
	h.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	var seen telemetry.SpanContext
	wrapped := h.requestLogMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = telemetry.FromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest("GET", "/api/files", nil)
	rr := httptest.NewRecorder()
	wrapped.ServeHTTP(rr, req)

	if seen.TraceID != strings.Repeat("1", 32) || seen.SpanID != strings.Repeat("2", 16) {
		t.Fatalf("handler 看到的 SpanContext = %+v, want fake tracer 写入的 32/16", seen)
	}
	got := rr.Header().Get("Traceparent")
	if got != telemetry.NewTraceparent(strings.Repeat("1", 32), strings.Repeat("2", 16)) {
		t.Fatalf("响应 Traceparent = %q, want fake tracer 的 trace/span id", got)
	}
	if ft.started != 1 || ft.ended != 1 {
		t.Fatalf("fake tracer 调用次数 = started=%d ended=%d, want 1/1（span 生命周期覆盖请求）", ft.started, ft.ended)
	}
}

// TestRequestLog_TracerNil_BehavesAsBefore 验证 Tracer=nil（默认）时
// requestlog 行为不变：自生成 SpanContext（32/16 hex），响应投 Traceparent。
func TestRequestLog_TracerNil_BehavesAsBefore(t *testing.T) {
	h := &Handlers{}
	h.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	rr, _ := doThroughMiddleware(h, "GET", "/api/files", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	got := rr.Header().Get("Traceparent")
	if _, _, ok := telemetry.ParseTraceparent(got); !ok {
		t.Fatalf("响应 Traceparent = %q, invalid（Tracer=nil 应保持自生成行为）", got)
	}
}

// ---- panic 恢复中间件 ----

// TestRecoverMiddleware_PanicBecomes500 锁定：handler panic 必须变成 **500** 且
// 服务继续可用（此前无 recover + 未设 ErrorLog ⇒ 客户端拿到 EOF、/metrics 无 5xx）。
func TestRecoverMiddleware_PanicBecomes500(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/boom", func(w http.ResponseWriter, r *http.Request) { panic("boom") })
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })

	h := &Handlers{}
	h.metrics = metrics.NewMetrics()
	srv := &http.Server{Handler: h.recoverMiddleware(mux)}
	ts := httptest.NewServer(srv.Handler)
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/boom")
	if err != nil {
		t.Fatalf("panic 请求应返回 500 而不是断开连接：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("panic 请求状态码 = %d，期望 500", resp.StatusCode)
	}
	// 服务仍可用。
	okResp, err := http.Get(ts.URL + "/ok")
	if err != nil {
		t.Fatalf("panic 后服务不可用：%v", err)
	}
	defer okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("panic 后 /ok = %d，期望 200", okResp.StatusCode)
	}
}

// TestRecoverMiddleware_RecordsError 锁定：panic 必须被**记录**（否则崩溃现场无从查起）。
func TestRecoverMiddleware_RecordsError(t *testing.T) {
	t.Parallel()
	var buf safeLogBuffer
	mux := http.NewServeMux()
	mux.HandleFunc("/boom", func(w http.ResponseWriter, r *http.Request) { panic("boom-marker") })

	h := &Handlers{}
	h.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError}))
	ts := httptest.NewServer(h.recoverMiddleware(mux))
	t.Cleanup(ts.Close)

	if resp, err := http.Get(ts.URL + "/boom"); err == nil {
		_ = resp.Body.Close()
	}
	got := buf.String()
	if !strings.Contains(got, "boom-marker") {
		t.Fatalf("panic 未被记录（日志里找不到 panic 值）：%q", got)
	}
	if !strings.Contains(got, "goroutine") && !strings.Contains(got, "stack") {
		t.Fatalf("日志里应包含堆栈：%q", got)
	}
}

// TestRecoverMiddleware_RepanicsAbortHandler 锁定 `http.ErrAbortHandler` 语义：
// 这是**故意**中断响应的哨兵（`pkg/files/read.go`、`s3` 两处），recover 必须放行，
// 否则流式下载的中断会被当成 500 而污染指标。
func TestRecoverMiddleware_RepanicsAbortHandler(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/abort", func(w http.ResponseWriter, r *http.Request) {
		panic(http.ErrAbortHandler)
	})
	h := &Handlers{}
	h.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	ts := httptest.NewServer(h.recoverMiddleware(mux))
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/abort")
	if err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("ErrAbortHandler 不应改写成 500（实际 %d）", resp.StatusCode)
		}
	}
	// 关键：连接被中断（client 侧 error）而不是拿到 500 body —— 与 net/http 原生语义一致。
}

// TestRecoverMiddleware_CountsExactlyOnce 锁定 panic 请求只记**一次** 5xx
// （recover 与 metrics 中间件都记账会翻倍，掩盖真实错误率）。
func TestRecoverMiddleware_CountsExactlyOnce(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/boom", func(w http.ResponseWriter, r *http.Request) { panic("boom") })
	h := &Handlers{}
	h.metrics = metrics.NewMetrics()
	h.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(h.handlerWithRecoverOnly(mux))
	t.Cleanup(srv.Close)

	for range 3 {
		if resp, err := http.Get(srv.URL + "/boom"); err == nil {
			_ = resp.Body.Close()
		}
	}
	if got := h.metrics.Requests5XX.Load(); got != 3 {
		t.Fatalf("requests_5xx = %d，期望 3（每次 panic 恰好记一次，不能翻倍）", got)
	}
}

// handlerWithRecoverOnly 复刻真实链路顺序（recover 外层 + metrics 内层）。
func (h *Handlers) handlerWithRecoverOnly(next http.Handler) http.Handler {
	return h.recoverMiddleware(h.metricsMiddleware(next))
}

// safeLogBuffer 是并发安全的日志缓冲（recover 在服务端 goroutine 写，测试 goroutine 读）。
type safeLogBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *safeLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestRequestLogDecision 锁定「请求完成」日志降噪的**判定函数**（设计 §2.3）。
//
// 为什么测判定函数而不是测端到端日志：端到端要把「慢」造出来，只能 sleep（R14 门禁禁止
// 新增固定等待）或依赖计时精度（Windows 上测得 0 会让用例假绿/假红）。判定函数是纯函数，
// 直接给合成耗时即可精确覆盖全部分支。
func TestRequestLogDecision(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.Logging.SlowRequestThreshold = 100 * time.Millisecond
	var ptr atomic.Pointer[Config]
	ptr.Store(cfg)

	zero := Default()
	zero.Logging.SlowRequestThreshold = 0
	var zeroPtr atomic.Pointer[Config]
	zeroPtr.Store(zero)

	cases := []struct {
		name    string
		status  int
		elapsed time.Duration
		ptr     *atomic.Pointer[Config]
		want    bool
	}{
		{"2xx 快 ⇒ Debug", 200, time.Millisecond, &ptr, false},
		{"2xx 慢 ⇒ Info", 200, 100 * time.Millisecond, &ptr, true},
		{"2xx 远慢 ⇒ Info", 200, 5 * time.Second, &ptr, true},
		{"4xx 快 ⇒ Debug（客户端问题靠指标看）", 404, time.Millisecond, &ptr, false},
		{"4xx 慢 ⇒ Info", 401, 2 * time.Second, &ptr, true},
		{"5xx 必须 Info（无论多快）", 500, 0, &ptr, true},
		{"503 必须 Info", 503, time.Microsecond, &ptr, true},
		{"阈值 0 = 关闭 ⇒ 2xx 慢也只 Debug", 200, time.Hour, &zeroPtr, false},
		{"阈值 0 但 5xx 仍 Info", 500, 0, &zeroPtr, true},
		{"nil cfgPtr 不 panic", 200, time.Hour, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := statusNeedsInfo(tc.status) || isSlowRequest(tc.ptr, tc.elapsed)
			if got != tc.want {
				t.Fatalf("status=%d elapsed=%s ⇒ Info=%v，期望 %v", tc.status, tc.elapsed, got, tc.want)
			}
		})
	}
}

// TestRequestLogIntegration_QuietForFast2xx 端到端确认「快 2xx 不打 Info」
// （分支已由上面的判定函数用例覆盖；这里只验证接线正确）。
func TestRequestLogIntegration_QuietForFast2xx(t *testing.T) {
	t.Parallel()
	var buf safeLogBuffer
	h := &Handlers{}
	h.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg := Default()
	cfg.Logging.SlowRequestThreshold = time.Hour // 保证不会满足「慢」
	var ptr atomic.Pointer[Config]
	ptr.Store(cfg)
	h.cfgPtr = &ptr

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h.requestLogMiddleware(inner).ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodGet, "/api/files", nil))

	if strings.Contains(buf.String(), "请求完成") {
		t.Fatalf("快 2xx 不应打 Info：%q", buf.String())
	}
}

// TestRequestLogIntegration_5xxAlwaysLogged 端到端确认 5xx 一定打 Info。
func TestRequestLogIntegration_5xxAlwaysLogged(t *testing.T) {
	t.Parallel()
	var buf safeLogBuffer
	h := &Handlers{}
	h.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg := Default()
	cfg.Logging.SlowRequestThreshold = time.Hour
	var ptr atomic.Pointer[Config]
	ptr.Store(cfg)
	h.cfgPtr = &ptr

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	h.requestLogMiddleware(inner).ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodGet, "/api/files", nil))

	if !strings.Contains(buf.String(), "请求完成") {
		t.Fatalf("5xx 必须打 Info：%q", buf.String())
	}
}

// TestRequestLog_SlowThresholdThroughRealChain 走**真实装配链**（RegisterRoutes 的
// h.Handler()）验证 `logging.slow_request_threshold` 生效：把阈值设为 1ns，
// 任意请求都应产生 Info「请求完成」（这正是设计 §2.3 的「慢请求仍然可见」）。
func TestRequestLog_SlowThresholdThroughRealChain(t *testing.T) {
	t.Parallel()
	var buf safeLogBuffer
	url, cfgPtr, h := newTestServerWithAllRoutesAndHandlers(t, func(c *Config) {
		c.Logging.SlowRequestThreshold = time.Nanosecond
	})
	_ = cfgPtr
	h.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	resp, err := http.Get(url + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = resp.Body.Close()

	if !strings.Contains(buf.String(), "请求完成") {
		t.Fatalf("slow_request_threshold=1ns 时任意请求都应有 Info 行，实际日志：%q", buf.String())
	}
}
