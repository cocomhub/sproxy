// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// slowListFS 在列举时注入延迟（模拟远端卷：每次列举是一次网络往返）。
type slowListFS struct {
	syncpkg.FS
	delay time.Duration
}

func (f *slowListFS) ListDir(ctx context.Context, relPath string) ([]syncpkg.Entry, error) {
	select {
	case <-time.After(f.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return f.FS.ListDir(ctx, relPath)
}

// TestGC_LockNotHeldDuringListing 锁定「GC 期间不得持写锁做网络列举」。
//
// 真机 2026-12-09：1091 容器的远端卷一次 GC **>15 分钟**仍是 running，且写路径被反复阻塞
// ——根因是 `gcReconfirmContainers` 对每个容器持写锁跑 `listInner`（网络 I/O）。
// 判据：列举总耗时 T 期间，外部 `s.mu.Lock()` 的等待必须远小于 T（旧实现会等满 T）。
func TestGC_LockNotHeldDuringListing(t *testing.T) {
	t.Parallel()
	const delay = 40 * time.Millisecond
	fs := &slowListFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), delay: delay}
	sfs, err := NewFS(fs, Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	body := bytes.Repeat([]byte("gc-lock-"), 300)
	for _, rel := range []string{"d1/a.bin", "d2/b.bin", "d3/c.bin"} {
		if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
			int64(len(body)), time.Now().Unix()); werr != nil {
			t.Fatalf("WriteFile %s: %v", rel, werr)
		}
	}

	var maxWait time.Duration
	var wg sync.WaitGroup
	wg.Go(func() {
		// 在 GC 运行期间反复尝试取写锁，记录单次最大等待。
		for range 60 {
			t0 := time.Now()
			sfs.mu.Lock()
			_ = sfs.writesInFlight // 锁内读一个字段（非空临界区，SA2001）
			sfs.mu.Unlock()
			if w := time.Since(t0); w > maxWait {
				maxWait = w
			}
			time.Sleep(2 * time.Millisecond)
		}
	})
	start := time.Now()
	if _, gerr := sfs.GC(ctx); gerr != nil {
		t.Fatalf("GC: %v", gerr)
	}
	elapsed := time.Since(start)
	wg.Wait()
	// 三个容器 × 40ms 列举 ≈ 120ms（并发后更短）。写锁单次等待必须远小于总耗时。
	if maxWait > delay/2 {
		t.Fatalf("GC 持写锁做了网络 I/O：单次锁等待 %v（列举延迟 %v，GC 总耗时 %v）", maxWait, delay, elapsed)
	}
}
