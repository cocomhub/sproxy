// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package eventbus

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/api"
	"github.com/cocomhub/sproxy/pkg/authn"
)

type FileEvent = api.FileEvent

// eventRing 是每 owner 的事件环形缓冲 + 订阅者集合。
// 游标单调递增（Last-Event-ID 重连回放用）；缓冲满时最旧事件被覆盖。
type eventRing struct {
	mu     sync.Mutex
	cursor uint64
	buf    []FileEvent // 环形缓冲（容量 eventRingCap）
	subs   map[chan FileEvent]struct{}
}

// eventRingCap 是每 owner 事件缓冲容量（足够覆盖重连窗口）。
const eventRingCap = 1000

// EventBus 是文件变更事件总线：OnFileEvent 从领域层接收，SSE handler 订阅。
// 每 owner 独立环形缓冲（租户隔离）+ 单调游标。
type EventBus struct {
	mu    sync.Mutex
	rings map[string]*eventRing
}

// NewEventBus 构造事件总线。
func NewEventBus() *EventBus {
	return &EventBus{rings: map[string]*eventRing{}}
}

// OnFileEvent 实现 files.EventListener，同时也是装配层直接发布任意动作事件的唯一入口
// （版本恢复/删除、分享创建等由 server 层 handler 产生的事件）。
//
// 为什么只留一个（2026-12 收敛）：此前 `OnFileEvent` 与 `Publish` 是**逐字同义**的两个
// 方法（都只调 `emit`）⇒ 违反「禁止无意义薄封装」。两条入口会让「同一事件从不同路径
// 进入」出现两套语义假设（例如只在其中一处加去重/采样时静默分叉）。
func (b *EventBus) OnFileEvent(action, owner, rel string, size int64) {
	// nil 安全（判据 16）：装配层 `h.eventBus()` 在事件面未装配时返回 nil，
	// 而发布点（版本恢复/分享创建/领域事件）遍布全仓 —— 不判 nil 就是 nil 解引用
	// panic（E2E 实测：`TestVersioning_FollowsUserVolume` 报 EOF，因为服务端崩了）。
	if b == nil {
		return
	}
	b.emit(action, owner, rel, size)
}

// emit 是 OnFileEvent 的发布核心：入环（满则覆盖最旧）+ 广播订阅者
// （慢消费断开）。游标单调递增（Last-Event-ID 重连回放依赖）。
func (b *EventBus) emit(action, owner, rel string, size int64) {
	if b == nil {
		return
	}
	r := b.ring(owner)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cursor++
	ev := FileEvent{Cursor: r.cursor, Action: action, Owner: owner, Rel: rel, Size: size}
	if len(r.buf) < eventRingCap {
		r.buf = append(r.buf, ev)
	} else {
		// 环形覆盖最旧（保留最近 eventRingCap 条）：整体前移淘汰 buf[0]，写入末位；
		// 旧实现直接覆盖末槽会丢掉倒数第二条且破坏游标单调（Replay 乱序/缺口）。
		copy(r.buf, r.buf[1:])
		r.buf[len(r.buf)-1] = ev
	}
	for ch := range r.subs {
		select {
		case ch <- ev:
		default:
			// 订阅者慢（chan 满）：断开该订阅（SSE 客户端可重连回放）。
			delete(r.subs, ch)
			close(ch)
		}
	}
}

// ring 返回 owner 的环形缓冲（懒建）。
func (b *EventBus) ring(owner string) *eventRing {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.rings[owner]
	if !ok {
		r = &eventRing{subs: map[chan FileEvent]struct{}{}}
		b.rings[owner] = r
	}
	return r
}

// Subscribe 注册 owner 的订阅者：返回事件 chan、当前游标、取消函数。
// chan 容量 64；慢消费被断开（不阻塞 publish）。
func (b *EventBus) Subscribe(owner string) (<-chan FileEvent, uint64, func()) {
	if b == nil {
		return nil, 0, func() {}
	}
	r := b.ring(owner)
	r.mu.Lock()
	defer r.mu.Unlock()
	ch := make(chan FileEvent, 64)
	r.subs[ch] = struct{}{}
	return ch, r.cursor, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, ok := r.subs[ch]; ok {
			delete(r.subs, ch)
			close(ch)
		}
	}
}

// Replay 返回 lastCursor 之后的事件（重连回放）。
// 返回 (事件列表, 最新游标, 是否在缓冲范围内)；落后过多滚出缓冲时 ok=false。
func (b *EventBus) Replay(owner string, lastCursor uint64) ([]FileEvent, uint64, bool) {
	if b == nil {
		return nil, 0, false
	}
	r := b.ring(owner)
	r.mu.Lock()
	defer r.mu.Unlock()
	if lastCursor >= r.cursor {
		return nil, r.cursor, true // 无新事件
	}
	if r.cursor-lastCursor > uint64(eventRingCap) {
		return nil, r.cursor, false // 落后过多，缓冲已滚出
	}
	var out []FileEvent
	for _, ev := range r.buf {
		if ev.Cursor > lastCursor {
			out = append(out, ev)
		}
	}
	return out, r.cursor, true
}

// eventsHandler 处理 GET /api/events?owner=<owner>——SSE 流。
// 支持 Last-Event-ID 头（重连回放）；事件格式：id:<cursor>\ndata:<json>\n\n。
func (s *Service) HandleEvents(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		http.Error(w, "事件流未装配", http.StatusServiceUnavailable)
		return
	}
	owner, ok := s.subscribedOwner(w, r)
	if !ok {
		return
	}
	fl, ok := requireSSEFlusher(w)
	if !ok {
		return
	}
	hdr := w.Header()
	hdr.Set(headerContentType, "text/event-stream")
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("Connection", "keep-alive")
	hdr.Set("X-Accel-Buffering", "no")

	bus := s.Bus()
	replayLastEventID(w, fl, r, owner, bus)

	ch, _, cancel := bus.Subscribe(owner)
	defer cancel()

	// 首帧注释行（SSE 心跳，保持连接活跃）。
	fmt.Fprintf(w, ": connected\n\n")
	fl.Flush()

	ctx := r.Context()
	for {
		select {
		case ev := <-ch:
			writeSSEEvent(w, fl, ev)
		case <-ctx.Done():
			return
		}
	}
}

// replayLastEventID 按 Last-Event-ID 头回放指定游标之后的历史事件（非法头忽略）。
func replayLastEventID(w http.ResponseWriter, fl http.Flusher, r *http.Request, owner string, bus *EventBus) {
	leid := r.Header.Get("Last-Event-ID")
	if leid == "" {
		return
	}
	last, err := strconv.ParseUint(leid, 10, 64)
	if err != nil {
		return
	}
	evs, _, ok := bus.Replay(owner, last)
	if !ok {
		return
	}
	for _, ev := range evs {
		writeSSEEvent(w, fl, ev)
	}
}

// requireSSEFlusher 断言 ResponseWriter 支持 Flush；不支持时写 500 并返回 false。
func requireSSEFlusher(w http.ResponseWriter) (http.Flusher, bool) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "SSE 不支持", http.StatusInternalServerError)
		return nil, false
	}
	return fl, true
}

// subscribedOwner 解析并授权 SSE 订阅 owner（失败已回包）。
func (s *Service) subscribedOwner(w http.ResponseWriter, r *http.Request) (string, bool) {
	actor := s.requestOwner(r)
	owner := r.URL.Query().Get("owner")
	if owner == "" {
		return actor, true
	}
	if !eventsOwnerAllowed(r, actor, owner) {
		http.Error(w, "无权订阅该 owner 的事件流", http.StatusForbidden)
		return "", false
	}
	return owner, true
}

// eventsOwnerAllowed 校验显式 owner 订阅权限：同 actor / admin / 匿名隧道桥接（actor 为空）放行。
func eventsOwnerAllowed(r *http.Request, actor, owner string) bool {
	if actor == "" || actor == owner {
		return true
	}
	if p := authn.PrincipalFrom(r.Context()); p != nil && p.Role == string(accesskey.RoleAdmin) {
		return true
	}
	return false
}

// writeSSEEvent 写一条 SSE 事件（id + data）。
func writeSSEEvent(w http.ResponseWriter, fl http.Flusher, ev FileEvent) {
	b, _ := json.Marshal(ev)
	fmt.Fprintf(w, "id: %d\ndata: %s\n\n", ev.Cursor, b)
	fl.Flush()
}

type Snapshot = api.FileEvent

// DrainFileEvents 拉取全部 owner ring 的事件快照（桥接/测试用；只读不消费）。
func (b *EventBus) DrainFileEvents() []Snapshot {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Snapshot
	for owner, ring := range b.rings {
		ring.mu.Lock()
		for _, ev := range ring.buf {
			out = append(out, Snapshot{Action: ev.Action, Owner: owner, Rel: ev.Rel, Size: ev.Size, Cursor: ev.Cursor})
		}
		ring.mu.Unlock()
	}
	return out
}
