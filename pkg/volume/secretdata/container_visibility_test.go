// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// container_visibility_test.go 钉住「新容器宽限期内跳过写后断言」（2026-12-06）：
// 真机实测 `testdata/t3.txt`（4 字节）被报「缺 2 个分块」，随后 meta/checksum 正常——
// 容器是由**更早的失败写**创建的，成功写在可见性窗口内做断言 ⇒ 误报 needs_human 事项。

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

func TestNoteRecentContainer_GraceWindow(t *testing.T) {
	t.Parallel()
	s := &SecretdataFS{}
	s.mu.Lock()
	s.noteRecentContainerLocked("c1")
	// 幂等：重复登记保留最早时间。
	first := s.recentContainers["c1"]
	s.noteRecentContainerLocked("c1")
	if !s.recentContainers["c1"].Equal(first) {
		t.Fatal("重复登记不应刷新时间（保留最早创建时刻）")
	}
	if !s.inContainerVisibilityWindow("c1") {
		t.Fatal("刚创建的容器应在宽限期内")
	}
	// 人为把时间推到宽限期外 ⇒ 不再跳过断言。
	s.recentContainers["c1"] = time.Now().Add(-containerVisibilityGrace - time.Second)
	if s.inContainerVisibilityWindow("c1") {
		t.Fatal("超过宽限期后不应再跳过")
	}
	// 未登记过的容器（装配期已有）⇒ 不跳过（保持既有行为）。
	if s.inContainerVisibilityWindow("legacy") {
		t.Fatal("未登记的容器不应视为窗口内")
	}
	s.mu.Unlock()
}

func TestNoteRecentContainer_BoundedGrowth(t *testing.T) {
	t.Parallel()
	s := &SecretdataFS{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range recentContainerCap + 10 {
		s.noteRecentContainerLocked("c" + itoa(i))
	}
	if len(s.recentContainers) > recentContainerCap {
		t.Fatalf("记账表必须受上限约束，实际 %d", len(s.recentContainers))
	}
}

// visCountingListFS 统计 ListDir 次数（用「是否列举」精确判定断言有没有执行）。
type visCountingListFS struct {
	syncpkg.FS
	lists atomic.Int64
}

func (c *visCountingListFS) ListDir(ctx context.Context, rel string) ([]syncpkg.Entry, error) {
	c.lists.Add(1)
	return c.FS.ListDir(ctx, rel)
}

// TestAssertEntryChunksPresent_SkipsFreshContainer 宽限期内容器 ⇒ **完全不列举**（跳过断言）。
func TestAssertEntryChunksPresent_SkipsFreshContainer(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "ctr"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "ctr", "m"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write meta blob: %v", err)
	}
	inner := &visCountingListFS{FS: syncpkg.NewLocalFS(root, nil)}
	s := &SecretdataFS{inner: inner, secret: convTestSecret, convergent: true,
		opts: Options{Algorithm: testAlgo, VolumeName: "v1", IssueReporter: rep}}
	// 容器登记为「刚创建」⇒ 断言应跳过（**不列举**、不报事项）。
	s.mu.Lock()
	s.noteRecentContainerLocked("ctr")
	s.mu.Unlock()
	e := &metaEntry{metaName: "m", dirSeg: "ctr",
		meta: &shardseal.Meta{Chunks: []shardseal.ChunkInfo{{Index: 0, FileName: "c1", OrigSize: 1}}}}
	s.assertEntryChunksPresent(context.Background(), writeCtx{container: "ctr", rel: "a/x.bin"}, e)
	if got := inner.lists.Load(); got != 0 {
		t.Fatalf("宽限期内不得列举容器（实际 %d 次）", got)
	}
	if got := rep.snapshot(); len(got) != 0 {
		t.Fatalf("宽限期内不得登记缺块事项：%+v", got)
	}

	// 对照：把时间推到宽限期外 ⇒ 断言会执行（列举 >0），并登记缺块事项。
	s.mu.Lock()
	s.recentContainers["ctr"] = time.Now().Add(-containerVisibilityGrace - time.Second)
	s.mu.Unlock()
	s.presenceRetryDisabled = true // 实例级禁用退避（避免 7s 等待）；不得改包级变量（AGENTS 7b）
	s.assertEntryChunksPresent(context.Background(), writeCtx{container: "ctr", rel: "a/x.bin"}, e)
	if inner.lists.Load() == 0 {
		t.Fatal("宽限期外必须执行断言（列举容器）")
	}
	if got := rep.snapshot(); len(got) == 0 {
		t.Fatal("宽限期外确认缺块应登记事项")
	}
}
