// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/client"
)

// TestAppendChunkedMetaExtra 锁定：分块上传（>阈值 / --chunked）必须携带 meta_extra。
// 回归背景（2026-12-10）：此前只走 plain 路径 ⇒ 大文件显式 --meta-extra 被静默丢弃。
func TestAppendChunkedMetaExtra(t *testing.T) {
	t.Parallel()
	base := []client.ChunkedOption{client.WithChunkedResume(true)}
	if got := appendChunkedMetaExtra(base, nil); len(got) != len(base) {
		t.Fatalf("无 extra 不应追加选项：%d", len(got))
	}
	if got := appendChunkedMetaExtra(base, map[string]any{}); len(got) != len(base) {
		t.Fatalf("空 extra 不应追加选项：%d", len(got))
	}
	got := appendChunkedMetaExtra(base, map[string]any{"code": "EXAMPLE-001"})
	if len(got) != len(base)+1 {
		t.Fatalf("非空 extra 必须追加 meta_extra 选项：%d", len(got))
	}
}
