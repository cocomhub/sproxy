// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// TestMetaUpdate_MissingMainFileRefuses 主文件已不存在时（sidecar 残留）不得盲写 Extra/Tags：
// 必须拒绝，否则留下永远无内容的孤儿 sidecar（后续读/重建均无意义）。
func TestMetaUpdate_MissingMainFileRefuses(t *testing.T) {
	t.Parallel()
	f := newFixture(t, New(Deps{}))
	f.writeFile("user/gone.txt", []byte("12345"))
	if err := f.p.WriteMeta(context.Background(), "alice", f.root, "user/gone.txt", map[string]any{"code": "T-1"}); err != nil {
		t.Fatalf("WriteMeta: %v", err)
	}
	full := filepath.Join(f.dir, filepath.FromSlash("user/gone.txt"))
	if err := os.Remove(full); err != nil {
		t.Fatalf("Remove main: %v", err)
	}

	if err := f.p.UpdateMetaExtra(context.Background(), "alice", f.root, "user/gone.txt", map[string]any{"added": "x"}); err == nil {
		t.Fatal("主文件不存在时 UpdateMetaExtra 必须拒绝")
	} else if !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("错误应说明主文件不存在，得到 %v", err)
	}
	if err := f.p.UpdateMetaTags(context.Background(), "alice", f.root, "user/gone.txt", []string{"fav"}); err == nil {
		t.Fatal("主文件不存在时 UpdateMetaTags 必须拒绝")
	} else if !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("错误应说明主文件不存在，得到 %v", err)
	}
	fm := f.readSidecar("user/gone.txt")
	if _, ok := fm.Extra["added"]; ok {
		t.Fatalf("拒绝后不得写入新增 extra: %v", fm.Extra)
	}
	if tags := meta.EffectiveTags(fm); len(tags) != 0 {
		t.Fatalf("拒绝后不得写入 tags: %v", tags)
	}
}
