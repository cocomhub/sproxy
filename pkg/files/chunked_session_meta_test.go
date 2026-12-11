// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"testing"
	"time"
)

// TestChunkedUploadSession_Meta 钉住会话元信息快照的唯一实现（`UploadStore.ListSessions`
// 与测试替身 `mockserver.MockUploadStore.ListSessions` 都走它）：
// 计数从 bitmap 推导、MissingCount = Total - Received、ExpiresAt 用 UnixNano。
func TestChunkedUploadSession_Meta(t *testing.T) {
	t.Parallel()
	exp := time.Unix(1700000000, 123456789)
	s := &ChunkedUploadSession{
		UploadID: "u1", Filename: "a.bin", TotalSize: 12, ChunkSize: 4, TotalChunks: 3,
		ReceivedChunks: []bool{true, false, true},
		FileChecksum:   "sha256:aa", FileModTime: 42, ExpiresAt: exp, Completed: true,
	}
	m := s.Meta()
	if m.UploadID != "u1" || m.Filename != "a.bin" || m.TotalSize != 12 || m.ChunkSize != 4 ||
		m.TotalChunks != 3 || m.FileChecksum != "sha256:aa" || m.FileModTime != 42 || !m.Completed {
		t.Fatalf("字段拷贝不完整: %+v", m)
	}
	if m.ReceivedCount != 2 || m.MissingCount != 1 {
		t.Fatalf("计数错误: received=%d missing=%d（want 2/1）", m.ReceivedCount, m.MissingCount)
	}
	if m.ExpiresAt != exp.UnixNano() {
		t.Fatalf("ExpiresAt = %d, want %d（UnixNano）", m.ExpiresAt, exp.UnixNano())
	}
}
