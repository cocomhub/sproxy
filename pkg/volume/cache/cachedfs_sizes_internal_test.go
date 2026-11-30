// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// cachedfs_sizes_internal_test.go 钉住 P2-1：I1 之后满窗部分条目命中需要一次远端大小
// 确认，连续窗口读（1 GB = 256 个 4 MiB 窗口）必须只 Stat 一次；写/删/失效会清掉该缓存。

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// sizeCountingFS 在 LocalFS 之上统计 Stat 次数（区间读用来的大小确认可数）。
type sizeCountingFS struct {
	*syncpkg.LocalFS
	stats atomic.Int64
}

func (f *sizeCountingFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	f.stats.Add(1)
	return f.LocalFS.Stat(ctx, p)
}

// TestCachedFS_RangeReadCoalescesRemoteSizeStat 连续窗口读只产生一次远端 Stat。
func TestCachedFS_RangeReadCoalescesRemoteSizeStat(t *testing.T) {
	t.Parallel()
	const remote = "alice/user/videos/big.bin"
	dir := t.TempDir()
	data := bytes.Repeat([]byte{0x5A}, int(3*windowSize))
	inner := &sizeCountingFS{LocalFS: syncpkg.NewLocalFS(filepath.Join(dir, "remote"), nil)}
	if err := inner.WriteFile(context.Background(), syncpkg.LogicalKey{}, remote,
		bytes.NewReader(data), int64(len(data)), 0); err != nil {
		t.Fatalf("seed remote: %v", err)
	}
	// 用**长 TTL** 构造（而非默认 2s）：本用例验证的是「TTL 内复用」，而默认 2s 在
	// -race 全包跑（重负载）下可能被后续读跨越 ⇒ 偶发重复 Stat（既有 flaky）。
	// 长 TTL 让判据只依赖「缓存是否复用」，不被机器负载左右（确定性）。
	_, cfs := panicTestEnvWith(t, inner, FSOptions{Volume: "v", SizeCacheTTL: time.Hour})

	// 第一个窗口：填充 + 1 次远端大小确认。
	if got := readRangeInternal(t, cfs, remote, 10, 100); !bytes.Equal(got, data[10:110]) {
		t.Fatal("首个窗口内容不符")
	}
	base := inner.stats.Load()
	if base == 0 {
		t.Fatal("首个窗口读应至少确认一次远端大小")
	}
	// 其余窗口（含跨窗口的大区间）：全部命中本地，大小缓存在 TTL 内复用。
	for i := range 9 {
		off := int64(i) * 1024
		if got := readRangeInternal(t, cfs, remote, off, 200); !bytes.Equal(got, data[off:off+200]) {
			t.Fatalf("第 %d 次窗口读内容不符", i)
		}
	}
	if got := inner.stats.Load(); got != base {
		t.Fatalf("TTL 内连续窗口读不得重复 Stat：base=%d now=%d", base, got)
	}
}

// TestCachedFS_RangeSizeCacheInvalidatedByWriteAndDelete 写/删/显式失效后缓存失效。
func TestCachedFS_RangeSizeCacheInvalidatedByWriteAndDelete(t *testing.T) {
	t.Parallel()
	const remote = "alice/user/docs/s.bin"
	dir := t.TempDir()
	inner := &sizeCountingFS{LocalFS: syncpkg.NewLocalFS(filepath.Join(dir, "remote"), nil)}
	if err := inner.WriteFile(context.Background(), syncpkg.LogicalKey{}, remote,
		strings.NewReader("0123456789"), 10, 0); err != nil {
		t.Fatalf("seed remote: %v", err)
	}
	_, cfs := panicTestEnv(t, inner)
	if got := readRangeInternal(t, cfs, remote, 0, 4); string(got) != "0123" {
		t.Fatalf("区间读 = %q", got)
	}
	if cfs.sizeCache.len() != 1 {
		t.Fatalf("大小缓存条目 = %d，期望 1", cfs.sizeCache.len())
	}
	// 写穿：对象大小可能已变 ⇒ 该路径的缓存必须清掉。
	if err := cfs.WriteFile(context.Background(), syncpkg.LogicalKey{}, remote,
		strings.NewReader("abc"), 3, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if cfs.sizeCache.len() != 0 {
		t.Fatalf("写穿后大小缓存必须清掉该路径：%d", cfs.sizeCache.len())
	}
	// 重新探测（写穿后整文件条目已覆盖区间读 ⇒ 走本地快路径、不再 Stat；这里直接经
	// 大小探测入口填充缓存）后再删除，同样清掉。
	if _, err := cfs.remoteRangeSize(context.Background(), remote); err != nil {
		t.Fatalf("remoteRangeSize: %v", err)
	}
	if cfs.sizeCache.len() != 1 {
		t.Fatalf("重探测后大小缓存条目 = %d，期望 1", cfs.sizeCache.len())
	}
	if err := cfs.Delete(context.Background(), remote); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if cfs.sizeCache.len() != 0 {
		t.Fatalf("删除后大小缓存必须清掉该路径：%d", cfs.sizeCache.len())
	}
}

// TestSizeCache_ExpiresAndCaps 锁定 TTL 过期与条目上限（无界增长防护）。
func TestSizeCache_ExpiresAndCaps(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	sc := newSizeCache(time.Second)
	sc.now = func() time.Time { return now }
	sc.put("o/user/a", 7)
	if size, ok := sc.get("o/user/a"); !ok || size != 7 {
		t.Fatalf("get = (%d,%v)", size, ok)
	}
	now = now.Add(2 * time.Second)
	if _, ok := sc.get("o/user/a"); ok {
		t.Fatal("过期项必须视为未命中")
	}
	if n := sc.len(); n != 0 {
		t.Fatalf("过期项应被顺带删除：len=%d", n)
	}
	for i := range sizeCacheMaxEntries + 10 {
		sc.put("o/user/f"+string(rune('a'+i%26))+string(rune('a'+i/26)), 1)
	}
	if n := sc.len(); n > sizeCacheMaxEntries {
		t.Fatalf("条目数上限失效：len=%d", n)
	}
}
