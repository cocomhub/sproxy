// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"sync/atomic"
	"testing"
)

// TestDeletePathsParallel_BoundsAndCoversAll 锁定：并发不超过 limit、所有路径都被执行。
func TestDeletePathsParallel_BoundsAndCoversAll(t *testing.T) {
	t.Parallel()
	const limit = 3
	paths := []string{"a", "b", "c", "d", "e", "f", "g"}
	var active, maxSeen, calls atomic.Int64
	started := make(chan struct{}, len(paths))
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		deletePathsParallel(paths, limit, func(string) {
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
			calls.Add(1)
		})
		close(done)
	}()
	for range limit {
		<-started
	}
	if got := maxSeen.Load(); got > limit {
		t.Fatalf("并发上限被突破：maxSeen=%d > %d", got, limit)
	}
	close(release)
	<-done
	if got := calls.Load(); got != int64(len(paths)) {
		t.Fatalf("必须尝试全部路径：calls=%d want %d", got, len(paths))
	}
}
