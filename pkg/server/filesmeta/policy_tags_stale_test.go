// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

import (
	"context"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// TestUpdateMetaTags_StaleSizeRefuses 主文件大小与 sidecar 不一致（疑并发覆盖）时
// UpdateMetaTags 必须与 UpdateMetaExtra 同样拒绝，不得把标签写到陈旧基线。
func TestUpdateMetaTags_StaleSizeRefuses(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/t.txt", []byte("12345"))
	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/t.txt", map[string]any{"code": "T-1"}); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	// 模拟并发覆盖：主文件已变长，sidecar 仍是旧基线（size=5）。
	f.writeFile("user/t.txt", []byte("1234567890"))

	err := f.p.UpdateMetaTags(context.Background(), "alice", f.root, "user/t.txt", []string{"fav"})
	if err == nil {
		t.Fatal("大小不一致必须拒绝标签更新（不得写陈旧 sidecar）")
	}
	if !strings.Contains(err.Error(), "大小") {
		t.Fatalf("错误应说明大小不一致，得到 %v", err)
	}
	if tags := meta.EffectiveTags(f.readSidecar("user/t.txt")); len(tags) != 0 {
		t.Fatalf("拒绝后旧 sidecar 不应被写入标签，得到 %v", tags)
	}
}
