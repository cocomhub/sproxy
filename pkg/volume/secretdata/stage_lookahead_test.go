// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"reflect"
	"testing"
	"time"
)

func TestLookAheadTracker_RepeatedBlocksInSameWindowDoNotGrowOrEnqueue(t *testing.T) {
	t.Parallel()
	tr := newLookAheadTracker(lookAheadConfig{MinLookAhead: 1, MaxLookAhead: 16, WindowBytes: 4 << 20})
	clock := time.Unix(100, 0)
	tr.now = func() time.Time { return clock }
	tr.setTotalWindows(10)

	first := tr.noteRead(0)
	if tr.lookAhead != 1 {
		t.Fatalf("首次读后 lookAhead=%d want 1", tr.lookAhead)
	}
	if !reflect.DeepEqual(first, []int{1}) {
		t.Fatalf("首次读入队=%v want [1]", first)
	}
	for i := range 15 {
		clock = clock.Add(5 * time.Millisecond)
		if got := tr.noteRead(0); len(got) != 0 {
			t.Fatalf("同窗口第 %d 次 blocklet 读仍入队 %v（应按窗口消费计速率）", i+2, got)
		}
	}
	if tr.lookAhead != 1 {
		t.Fatalf("同窗口重复读后 lookAhead=%d want 1", tr.lookAhead)
	}
}

func TestLookAheadTracker_NewWindowGrowsSmoothly(t *testing.T) {
	t.Parallel()
	tr := newLookAheadTracker(lookAheadConfig{MinLookAhead: 1, MaxLookAhead: 16, WindowBytes: 4 << 20})
	clock := time.Unix(100, 0)
	tr.now = func() time.Time { return clock }
	tr.setTotalWindows(100)

	tr.noteRead(0)
	clock = clock.Add(20 * time.Millisecond) // 快速消费一窗（50 窗/秒）
	got := tr.noteRead(1)
	if tr.lookAhead != 2 {
		t.Fatalf("消费一窗后 lookAhead=%d want 2（平滑 +1，不得瞬间拉满）", tr.lookAhead)
	}
	if !reflect.DeepEqual(got, []int{2, 3}) {
		t.Fatalf("入队=%v want [2 3]", got)
	}
	clock = clock.Add(20 * time.Millisecond)
	tr.noteRead(2)
	if tr.lookAhead != 3 {
		t.Fatalf("再消费一窗后 lookAhead=%d want 3", tr.lookAhead)
	}
}
