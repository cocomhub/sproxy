// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"encoding/json"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestAdminAPIWireShape 钉住缓存管理面三个契约的线上形状（服务端产出 ↔ CLI 解析的唯一事实源）。
// 重点：窗口条目的 `window`/`part_off`/`part_end` 是区分「同一密文 blob 的多个 4MiB 窗口」
// 的唯一手段，漏了它们 CLI 里几条会看起来完全一样。
func TestAdminAPIWireShape(t *testing.T) {
	t.Parallel()

	w, off, end := 2, int64(10), int64(20)
	e, err := json.Marshal(cache.CacheEntryView{
		Volume: "v", Path: "p", Owner: "o", Size: 5, State: "clean", Storage: 1,
		WindowPart: true, Window: &w, PartOff: &off, PartEnd: &end,
	})
	if err != nil {
		t.Fatalf("marshal entry: %v", err)
	}
	const wantEntry = `{"volume":"v","path":"p","owner":"o","size":5,"state":"clean","storage":1,` +
		`"access_at":0,"window_part":true,"window":2,"part_off":10,"part_end":20}`
	if string(e) != wantEntry {
		t.Fatalf("CacheEntryView 形状漂移：\n got=%s\nwant=%s", e, wantEntry)
	}

	pool, _ := json.Marshal(cache.CachePoolCreateResponse{Success: true, Name: "p1", Overlay: "a.json"})
	if string(pool) != `{"success":true,"name":"p1","overlay_file":"a.json"}` {
		t.Fatalf("CachePoolCreateResponse 形状 = %s", pool)
	}

	purge, _ := json.Marshal(cache.CachePurgeResponse{Success: true, Removed: 3, Bytes: 1024, Pending: 1})
	if string(purge) != `{"success":true,"removed":3,"bytes":1024,"pending":1}` {
		t.Fatalf("CachePurgeResponse 形状 = %s", purge)
	}
}
