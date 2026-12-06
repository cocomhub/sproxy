// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"runtime"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestVolumeUsageCached_StaleServedWhileRefreshing 锁定 stale-while-revalidate：
// 过期但未超 maxStale ⇒ 立即返回旧值，且只触发一次后台刷新；刷新完成后读取新值。
func TestVolumeUsageCached_StaleServedWhileRefreshing(t *testing.T) {
	t.Parallel()
	h := &Handlers{}
	h.usage.PutAt("v", 10, true, time.Now().Add(-5*time.Second)) // ttl=2s ⇒ stale，maxStale=8s

	started := make(chan struct{})
	release := make(chan struct{})
	load := func() (int64, bool) {
		close(started)
		<-release
		return 20, true
	}
	v := volume.Volume{Name: "v"}
	begin := time.Now()
	if u, _ := h.volumeUsageCachedWith(v, 2*time.Second, load); u != 10 {
		t.Fatalf("过期未超 maxStale 应返回旧值 10，got %d", u)
	}
	if elapsed := time.Since(begin); elapsed > time.Second {
		t.Fatalf("旧值必须立即返回，实际耗时 %v", elapsed)
	}
	<-started // 后台刷新已启动
	close(release)

	for range 100000 {
		if u, known, fresh, _ := h.usage.Read("v", time.Hour, time.Hour); fresh && known && u == 20 {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("后台刷新未写回新值 20")
}
