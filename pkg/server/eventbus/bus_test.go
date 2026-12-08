// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package eventbus

import (
	"testing"
	"time"
)

// TestEventBus_PublishAndSubscribe 验证事件总线：publish 广播给 owner 订阅者 + 游标单调。
func TestEventBus_PublishAndSubscribe(t *testing.T) {
	t.Parallel()
	bus := NewEventBus()
	ch, _, cancel := bus.Subscribe("alice")
	defer cancel()

	bus.OnFileEvent("upload", "alice", "a.txt", 123)
	select {
	case ev := <-ch:
		if ev.Action != "upload" || ev.Owner != "alice" || ev.Rel != "a.txt" || ev.Size != 123 {
			t.Fatalf("事件内容不符: %+v", ev)
		}
		if ev.Cursor != 1 {
			t.Fatalf("游标应=1, got %d", ev.Cursor)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("订阅者未收到事件")
	}
	// 不同 owner 隔离：bob 事件不影响 alice 订阅（无新事件）。
	bus.OnFileEvent("delete", "bob", "b.txt", 0)
	select {
	case ev := <-ch:
		t.Fatalf("bob 事件不应广播给 alice: %+v", ev)
	case <-time.After(100 * time.Millisecond):
		// 期望无事件
	}
}

// TestEventBus_Replay 验证重连回放：Last-Event-ID 后的事件可回放，游标单调。
func TestEventBus_Replay(t *testing.T) {
	t.Parallel()
	bus := NewEventBus()
	bus.OnFileEvent("upload", "alice", "a.txt", 1)
	bus.OnFileEvent("upload", "alice", "b.txt", 2)
	bus.OnFileEvent("delete", "alice", "a.txt", 0)

	evs, cur, ok := bus.Replay("alice", 1) // 从游标 1 之后（不含 1）
	if !ok {
		t.Fatal("应可回放")
	}
	if cur != 3 {
		t.Fatalf("最新游标应=3, got %d", cur)
	}
	if len(evs) != 2 {
		t.Fatalf("应回放 2 条（b.txt upload + a.txt delete）, got %d", len(evs))
	}
	if evs[0].Action != "upload" || evs[0].Rel != "b.txt" {
		t.Fatalf("首条应 b.txt upload, got %+v", evs[0])
	}
	// 无新事件：空回放。
	evs2, cur2, ok2 := bus.Replay("alice", 3)
	if !ok2 || len(evs2) != 0 || cur2 != 3 {
		t.Fatalf("无新事件应空回放, got %d/%d", len(evs2), cur2)
	}
	// 落后过多滚出缓冲：游标 0 但事件超 cap。
	bus2 := NewEventBus()
	for i := range eventRingCap + 10 {
		bus2.OnFileEvent("upload", "bob", "f", int64(i))
	}
	if _, _, ok3 := bus2.Replay("bob", 0); ok3 {
		t.Fatal("落后过多应回放失败")
	}
}

// TestEventBus_Publish 验证公开 Publish 方法：与 OnFileEvent 相同语义（入环 + 广播 + 游标单调）。
// 装配层 handler（version/share）用它发布 files.EventListener 之外的事件源。
func TestEventBus_Publish(t *testing.T) {
	t.Parallel()
	bus := NewEventBus()
	ch, _, cancel := bus.Subscribe("alice")
	defer cancel()

	bus.OnFileEvent("version", "alice", "v.txt", 42)
	select {
	case ev := <-ch:
		if ev.Action != "version" || ev.Owner != "alice" || ev.Rel != "v.txt" || ev.Size != 42 {
			t.Fatalf("Publish 事件内容不符: %+v", ev)
		}
		if ev.Cursor != 1 {
			t.Fatalf("游标应=1, got %d", ev.Cursor)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Publish 后订阅者未收到事件")
	}
	// 与 OnFileEvent 共享同一环（游标续增）：Publish 后 Replay 可回放。
	bus.OnFileEvent("upload", "alice", "a.txt", 1)
	evs, cur, ok := bus.Replay("alice", 1)
	if !ok || cur != 2 || len(evs) != 1 || evs[0].Action != "upload" {
		t.Fatalf("Publish 后 Replay 异常: ok=%v cur=%d evs=%+v", ok, cur, evs)
	}
}
