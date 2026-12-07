// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestProbeVolumesOrdered_BoundsConcurrencyAndPreservesOrder 锁定：
// 并发不超过上限，命中项按 view 顺序返回（rmdir 默认卷优先依赖此顺序）。
func TestProbeVolumesOrdered_BoundsConcurrencyAndPreservesOrder(t *testing.T) {
	t.Parallel()
	view := make([]volume.Volume, 12)
	for i := range view {
		view[i].Name = string(rune('a' + i))
	}
	var active, maxSeen atomic.Int64
	started := make(chan struct{}, len(view))
	release := make(chan struct{})
	done := make(chan []rmTarget, 1)
	go func() {
		done <- probeVolumesOrdered(view, func(v volume.Volume) (rmTarget, bool) {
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
			return rmTarget{volName: v.Name}, true // 全部命中
		})
	}()
	for range rmdirProbeConcurrency {
		<-started
	}
	if got := maxSeen.Load(); got > rmdirProbeConcurrency {
		t.Fatalf("并发上限被突破：maxSeen=%d > %d", got, rmdirProbeConcurrency)
	}
	close(release)
	targets := <-done
	if len(targets) != len(view) {
		t.Fatalf("命中数=%d，want %d", len(targets), len(view))
	}
	for i := range view {
		if targets[i].volName != view[i].Name {
			t.Fatalf("顺序被破坏：targets[%d]=%q，want %q", i, targets[i].volName, view[i].Name)
		}
	}
}

// TestProbeVolumesOrdered_SkipsMisses 锁定未命中卷被丢弃。
func TestProbeVolumesOrdered_SkipsMisses(t *testing.T) {
	t.Parallel()
	view := []volume.Volume{{Name: "a"}, {Name: "b"}, {Name: "c"}}
	got := probeVolumesOrdered(view, func(v volume.Volume) (rmTarget, bool) {
		if v.Name == "b" {
			return rmTarget{}, false
		}
		return rmTarget{volName: v.Name}, true
	})
	if len(got) != 2 || got[0].volName != "a" || got[1].volName != "c" {
		t.Fatalf("probeVolumesOrdered = %+v，want [a c]", got)
	}
}
