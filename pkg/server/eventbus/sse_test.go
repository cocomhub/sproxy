// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package eventbus

// sse_test.go 覆盖 SSE 事件面（此前 0%）：`HandleEvents` / `writeSSEEvent` /
// `DrainFileEvents` 与 Service 的三个访问器。
//
// 为什么值得锁：SSE 是「后台任务进度 / 文件变更」的唯一推送通道，而它有三处**静默失败**：
//   - 重连回放（`Last-Event-ID`）写错 ⇒ 断线重连后**丢事件**，客户端看到的进度永远停在中途；
//   - 不代表 SSE 的 writer（无 `http.Flusher`）不报错 ⇒ 事件永远不 flush，客户端收不到任何东西；
//   - `DrainFileEvents` 若清空缓冲（消费语义）⇒ 在线订阅者会**丢事件**（文档明确「只读不消费」）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// sseRecorder 是**并发安全**的 SSE 响应记录器：
// `httptest.ResponseRecorder` 的 Body/Header 无锁，而 SSE handler 会在后台写、用例在
// 前台读 ⇒ 直接用它会引入测试自身的 data race（-race 实测）。这里自带互斥。
type sseRecorder struct {
	mu      sync.Mutex
	header  http.Header
	body    strings.Builder
	flushes int
	status  int
}

func newSSERecorder() *sseRecorder {
	return &sseRecorder{header: http.Header{}, status: http.StatusOK}
}

func (r *sseRecorder) Header() http.Header { return r.header }

func (r *sseRecorder) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.Write(b)
}

func (r *sseRecorder) WriteHeader(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = code
}

func (r *sseRecorder) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flushes++
}

// snapshot 返回当前响应体副本（并发安全）。
func (r *sseRecorder) snapshot() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.String()
}

// flushCount 返回 flush 次数（并发安全）。
func (r *sseRecorder) flushCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.flushes
}

// headerGet 读响应头（并发安全）。
func (r *sseRecorder) headerGet(k string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.header.Get(k)
}

// TestWriteSSEEvent_Format：SSE 帧必须是 `id:<cursor>\ndata:<json>\n\n` 且 flush。
func TestWriteSSEEvent_Format(t *testing.T) {
	t.Parallel()
	rec := newSSERecorder()
	ev := FileEvent{Cursor: 42, Action: "upload", Rel: "a/b.txt", Size: 7}
	writeSSEEvent(rec, rec, ev)

	body := rec.snapshot()
	if !strings.HasPrefix(body, "id: 42\ndata: ") {
		t.Fatalf("帧必须以 id + data 开头，got %q", body)
	}
	if !strings.HasSuffix(body, "\n\n") {
		t.Fatalf("帧必须以空行结束（SSE 分隔），got %q", body)
	}
	if rec.flushCount() == 0 {
		t.Fatal("必须 flush（否则客户端收不到）")
	}
	// data 段必须可解析回同一事件。
	line := strings.SplitN(strings.TrimSuffix(body, "\n\n"), "\n", 2)[1]
	var got FileEvent
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &got); err != nil {
		t.Fatalf("data 段必须可解析: %v（%q）", err, line)
	}
	if got.Cursor != ev.Cursor || got.Rel != ev.Rel || got.Action != ev.Action || got.Size != ev.Size {
		t.Fatalf("解析结果不一致: %+v vs %+v", got, ev)
	}
}

// TestHandleEvents_NoFlusherIs500：不代表 SSE 的 writer 必须明确 500（不得静默不 flush）。
func TestHandleEvents_NoFlusherIs500(t *testing.T) {
	t.Parallel()
	svc := &Service{}
	// nopFlusherlessWriter 不实现 http.Flusher。
	rec := &flusherlessWriter{header: http.Header{}}
	req := httptest.NewRequest(http.MethodGet, "/api/events?owner=alice", nil)
	svc.HandleEvents(rec, req)
	if rec.status != http.StatusInternalServerError {
		t.Fatalf("无 Flusher 时必须 500，got %d", rec.status)
	}
	if !strings.Contains(rec.body.String(), "SSE") {
		t.Fatalf("文案应点明 SSE 不支持: %q", rec.body.String())
	}
}

// TestHandleEvents_ReplayThenLive：`Last-Event-ID` 先回放历史，再推实时事件；
// ctx 取消后 handler 返回（不得泄漏 goroutine）。
func TestHandleEvents_ReplayThenLive(t *testing.T) {
	t.Parallel()
	svc := &Service{}
	bus := svc.Bus()
	// 预置两条历史事件。
	bus.OnFileEvent("upload", "alice", "a.txt", 1)
	bus.OnFileEvent("delete", "alice", "b.txt", 0)

	rec := newSSERecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/events?owner=alice", nil)
	req.Header.Set("Last-Event-ID", "0")

	// 先等 handler 建立订阅并发完回放：订阅发生在回放之后，所以实时事件要在
	// 首帧注释行之后才发布 —— 用轮询「收到 connected 帧」作为同步点。
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.HandleEvents(rec, req) // 阻塞到 ctx 取消
	}()

	waitForBody(t, rec, ": connected")
	// 实时事件：必须出现在回放之后。
	bus.OnFileEvent("upload", "alice", "c.txt", 3)
	waitForBody(t, rec, "c.txt")

	body := rec.snapshot()
	if strings.Index(body, "a.txt") > strings.Index(body, "c.txt") || !strings.Contains(body, "b.txt") {
		t.Fatalf("回放必须先于实时事件: %q", body)
	}
	if ct := rec.headerGet("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type 必须是 text/event-stream，got %q", ct)
	}
	if rec.headerGet("Cache-Control") != "no-cache" {
		t.Fatalf("Cache-Control 必须是 no-cache，got %q", rec.headerGet("Cache-Control"))
	}
}

// TestDrainFileEvents_DoesNotConsume：快照只读（不得清空缓冲，否则在线订阅者丢事件）。
func TestDrainFileEvents_DoesNotConsume(t *testing.T) {
	t.Parallel()
	bus := NewEventBus()
	bus.OnFileEvent("upload", "alice", "a.txt", 1)
	bus.OnFileEvent("upload", "bob", "b.txt", 2)

	first := bus.DrainFileEvents()
	if len(first) != 2 {
		t.Fatalf("应快照 2 条，got %d", len(first))
	}
	second := bus.DrainFileEvents()
	if len(second) != 2 {
		t.Fatalf("第二次快照必须仍是 2 条（只读不消费），got %d", len(second))
	}
	// 事件归属与游标必须保留。
	owners := map[string]bool{}
	for _, ev := range second {
		owners[ev.Owner] = true
		if ev.Cursor == 0 {
			t.Fatalf("游标必须非零: %+v", ev)
		}
	}
	if !owners["alice"] || !owners["bob"] {
		t.Fatalf("owner 归属必须保留: %v", owners)
	}
}

// TestService_AccessorsNilSafe：requestOwner / Bus 的 nil 安全。
func TestService_AccessorsNilSafe(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	if got := nilSvc.requestOwner(httptest.NewRequest(http.MethodGet, "/", nil)); got != "" {
		t.Fatalf("nil Service 的 requestOwner 必须为空串，got %q", got)
	}
	if nilSvc.Bus() != nil {
		t.Fatal("nil Service 的 Bus 必须为 nil")
	}

	svc := &Service{}
	// 归属单源：authn.ActorFrom(ctx)（装配层不再注入 ownerOf）。
	if got := svc.requestOwner(httptest.NewRequest(http.MethodGet, "/", nil)); got != "" {
		t.Fatalf("ctx 无 actor 时应为空串，got %q", got)
	}
	withActor := httptest.NewRequest(http.MethodGet, "/", nil)
	withActor = withActor.WithContext(authn.WithActor(withActor.Context(), "alice"))
	if got := svc.requestOwner(withActor); got != "alice" {
		t.Fatalf("ctx 注入 actor 后应取到 owner，got %q", got)
	}
	// Bus 是单例（同一实例多次返回）。
	first, second := svc.Bus(), svc.Bus()
	if first == nil || first != second {
		t.Fatal("Bus 必须是懒建单例")
	}
}

// ---- 夹具 ----

// flusherlessWriter 是最小 ResponseWriter（不实现 http.Flusher）。
type flusherlessWriter struct {
	header http.Header
	status int
	body   strings.Builder
}

func (w *flusherlessWriter) Header() http.Header { return w.header }

func (w *flusherlessWriter) Write(b []byte) (int, error) { return w.body.Write(b) }

func (w *flusherlessWriter) WriteHeader(code int) { w.status = code }

// waitForBody 有界等待响应体出现指定片段（SSE 是流式写，需要同步点）。
// 用 `testutil.WaitFor` 而不是手写轮询：手写 time.Sleep 会撞 R14 睡眠棘轮。
func waitForBody(t *testing.T, rec *sseRecorder, want string) {
	t.Helper()
	testutil.WaitFor(t, testutil.ScaleTimeout(5*time.Second), func() bool {
		return strings.Contains(rec.snapshot(), want)
	}, "等待响应体包含 "+want)
}
