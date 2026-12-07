// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"errors"
	"sync/atomic"
	"testing"
)

// TestTagWriteParallel_BoundsConcurrency 锁定并发上限：limit=2 时任何时刻最多 2 个任务在跑。
func TestTagWriteParallel_BoundsConcurrency(t *testing.T) {
	t.Parallel()
	const limit = 2
	var active, maxSeen atomic.Int64
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- tagWriteParallel([]string{"a", "b", "c", "d"}, limit, func(string) error {
			n := active.Add(1)
			defer active.Add(-1)
			for {
				m := maxSeen.Load()
				if n <= m || maxSeen.CompareAndSwap(m, n) {
					break
				}
			}
			started <- struct{}{}
			<-release
			return nil
		})
	}()
	<-started
	<-started
	if got := maxSeen.Load(); got > limit {
		t.Fatalf("并发上限被突破：maxSeen=%d > %d", got, limit)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("tagWriteParallel: %v", err)
	}
}

// TestTagWriteParallel_StopsOnFirstError 锁定出错语义：返回首个错误，limit=1 时不再启动后续任务。
func TestTagWriteParallel_StopsOnFirstError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	var calls atomic.Int64
	err := tagWriteParallel([]string{"a", "bad", "c", "d"}, 1, func(k string) error {
		calls.Add(1)
		if k == "bad" {
			return boom
		}
		return nil
	})
	if !errors.Is(err, boom) {
		t.Fatalf("应返回首个错误 boom，got %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("出错后不应启动新任务：calls=%d，want 2", got)
	}
}

// TestDedupeTagKeys 锁定去重保持首次出现顺序。
func TestDedupeTagKeys(t *testing.T) {
	t.Parallel()
	got := dedupeTagKeys([]string{"b", "a", "b", "c", "a"})
	want := []string{"b", "a", "c"}
	if len(got) != len(want) {
		t.Fatalf("dedupe = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("dedupe = %v, want %v", got, want)
		}
	}
}

// TestParallelExists_BoundsAndAggregates 锁定存在性探测：并发不超上限、所有项都执行、
// 任一项 false 汇总为 false。
func TestParallelExists_BoundsAndAggregates(t *testing.T) {
	t.Parallel()
	const limit = 3
	const n = 8
	var active, maxSeen, calls atomic.Int64
	started := make(chan struct{}, n)
	release := make(chan struct{})
	done := make(chan bool, 1)
	go func() {
		done <- parallelExists(n, limit, func(i int) bool {
			nn := active.Add(1)
			defer active.Add(-1)
			for {
				m := maxSeen.Load()
				if nn <= m || maxSeen.CompareAndSwap(m, nn) {
					break
				}
			}
			calls.Add(1)
			started <- struct{}{}
			<-release
			return i != 5 // 有一项不存在
		})
	}()
	for range limit {
		<-started
	}
	if got := maxSeen.Load(); got > limit {
		t.Fatalf("并发上限被突破：maxSeen=%d > %d", got, limit)
	}
	close(release)
	if ok := <-done; ok {
		t.Fatal("存在 false 时必须汇总为 false")
	}
	if got := calls.Load(); got != n {
		t.Fatalf("所有项都必须执行：calls=%d，want %d", got, n)
	}
}
