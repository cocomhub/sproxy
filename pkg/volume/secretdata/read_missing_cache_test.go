// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"testing"
	"time"
)

// TestMissingChunkCache_TTLAndFileClear 锁定缺失分块负缓存：命中/过期/按文件清除，
// 且清除按 `rel\x00` 前缀精确匹配（不让 foo 清掉 foobar）。
func TestMissingChunkCache_TTLAndFileClear(t *testing.T) {
	t.Parallel()
	s := &SecretdataFS{}
	s.markChunkMissing("a/b", 1)
	if !s.chunkMarkedMissing("a/b", 1) {
		t.Fatal("标记后应命中")
	}
	if s.chunkMarkedMissing("a/b", 2) {
		t.Fatal("不同 chunk 不得命中")
	}
	s.missingMu.Lock()
	s.missingChunks[missingChunkKey("a/b", 3)] = missingChunkMark{at: time.Now().Add(-missingChunkTTL - time.Second)}
	s.missingMu.Unlock()
	if s.chunkMarkedMissing("a/b", 3) {
		t.Fatal("超 TTL 必须回落")
	}
	s.markChunkMissing("a/b", 1)
	s.markChunkMissing("a/bc", 1)
	s.clearMissingFile("a/b")
	if s.chunkMarkedMissing("a/b", 1) {
		t.Fatal("按文件清除后不得命中")
	}
	if !s.chunkMarkedMissing("a/bc", 1) {
		t.Fatal("前缀清除不得误伤 a/bc")
	}
}
