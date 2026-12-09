// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package audit

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

type rangeCountingFS struct {
	syncpkg.FS
	calls atomic.Int64
}

func (f *rangeCountingFS) OpenRangeRead(ctx context.Context, p string, off, n int64) (io.ReadCloser, error) {
	f.calls.Add(1)
	rr := syncpkg.AssertRangeReader(f.FS)
	if rr == nil {
		return nil, fmt.Errorf("underlying FS has no RangeReader")
	}
	return rr.OpenRangeRead(ctx, p, off, n)
}

// TestListColdCached_SkipsUnchangedSegmentProbes 锁定：冷段 size/mtime 未变时第二次列举
// 不再做首/尾区间探测；内容变化（size 变）后必须重新探测。
func TestListColdCached_SkipsUnchangedSegmentProbes(t *testing.T) {
	t.Parallel()
	dir, fs, _ := writeColdTree(t)
	cfs := &rangeCountingFS{FS: fs}
	cache := NewColdMetaCache(8)
	ctx := context.Background()

	if _, err := ListColdCached(ctx, cfs, "", cache); err != nil {
		t.Fatalf("first ListColdCached: %v", err)
	}
	first := cfs.calls.Load()
	if first == 0 {
		t.Fatal("首次列举应做首/尾区间探测")
	}
	if _, err := ListColdCached(ctx, cfs, "", cache); err != nil {
		t.Fatalf("second ListColdCached: %v", err)
	}
	if got := cfs.calls.Load(); got != first {
		t.Fatalf("未变化冷段不应重新探测：first=%d second=%d", first, got)
	}

	// 改一个段的内容（size/mtime 变化）⇒ 该段必须重新探测。
	p := filepath.Join(dir, filepath.FromSlash("audit-archive/20261019/audit.log.2"))
	if err := os.WriteFile(p, []byte("changed\n"), 0o600); err != nil {
		t.Fatalf("write changed segment: %v", err)
	}
	if _, err := ListColdCached(ctx, cfs, "", cache); err != nil {
		t.Fatalf("third ListColdCached: %v", err)
	}
	if got := cfs.calls.Load(); got <= first {
		t.Fatalf("内容变化后应重新探测：first=%d third=%d", first, got)
	}
}
