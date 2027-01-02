// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package eventbus

import (
	"fmt"
	"testing"
)

// TestEventRing_BufferFullKeepsRecentMonotonicReplay 环形缓冲满后必须真正淘汰最旧事件：
// 保留最近 eventRingCap 条且游标单调，Replay 才能补齐重连窗口（旧实现覆盖末槽 ⇒ 丢倒数
// 第二条、重放乱序）。
func TestEventRing_BufferFullKeepsRecentMonotonicReplay(t *testing.T) {
	t.Parallel()
	bus := NewEventBus()
	total := eventRingCap + 1
	for i := 1; i <= total; i++ {
		bus.OnFileEvent("upload", "alice", fmt.Sprintf("f%d.bin", i), int64(i))
	}
	evs, cursor, ok := bus.Replay("alice", 1)
	if !ok {
		t.Fatalf("Replay(1) 应可完整重放最近 %d 条（cursor=%d）", eventRingCap, cursor)
	}
	if cursor != uint64(total) {
		t.Fatalf("cursor = %d, want %d", cursor, total)
	}
	if len(evs) != eventRingCap {
		t.Fatalf("重放条数 = %d, want %d（最近窗口）", len(evs), eventRingCap)
	}
	for i, ev := range evs {
		want := uint64(i + 2)
		if ev.Cursor != want {
			t.Fatalf("evs[%d].Cursor = %d, want %d（缺最近条目/乱序）", i, ev.Cursor, want)
		}
	}
}
