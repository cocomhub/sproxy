// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

import (
	"encoding/json"
	"time"
)

// ledgerSumCacheName 是分片求和缓存（**非**账本数据，可随时删除重建）。
// 名称避开 shard./snap. 前缀，scanLocked 会忽略未知文件。
const ledgerSumCacheName = "shards.cache"

// shardSumJSON 是持久化形态（ns mtime，紧凑字段名）。
type shardSumJSON struct {
	Size  int64 `json:"s"`
	MTime int64 `json:"m"`
	Total int64 `json:"t"`
}

// loadShardSumCacheLocked 在**本进程首次** scan 时载入磁盘缓存；解析失败静默忽略
// （缓存只是加速层，权威仍是分片内容 + size/mtime 校验）。
func (l *Ledger) loadShardSumCacheLocked() {
	if l.sumCacheLoaded {
		return
	}
	l.sumCacheLoaded = true
	b, ok, err := l.store.readFile(ledgerSumCacheName)
	if err != nil || !ok {
		return
	}
	var m map[string]shardSumJSON
	if err := json.Unmarshal(b, &m); err != nil || len(m) == 0 {
		return
	}
	if l.shardSums == nil {
		l.shardSums = make(map[string]shardSum, len(m))
	}
	for name, v := range m {
		if _, exists := l.shardSums[name]; !exists {
			l.shardSums[name] = shardSum{size: v.Size, mtime: time.Unix(0, v.MTime), total: v.Total}
		}
	}
}

// saveShardSumCacheLocked 在扫描后持久化（仅 dirty 时写，避免每次 Total 都落盘）。
func (l *Ledger) saveShardSumCacheLocked() {
	if !l.sumsDirty {
		return
	}
	l.sumsDirty = false
	m := make(map[string]shardSumJSON, len(l.shardSums))
	for name, v := range l.shardSums {
		m[name] = shardSumJSON{Size: v.size, MTime: v.mtime.UnixNano(), Total: v.total}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	_ = l.store.writeAtomic(ledgerSumCacheName, b)
}
