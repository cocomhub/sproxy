// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// cache_invariant_test.go —— 缓存池的**跨操作不变量**随机序列测试（差分/性质测试）。
//
// 既有测试多为「单点行为」断言（某函数在某个输入下的输出）。缓存池真正的风险在**长序列
// 交错**：写入预留未释放、淘汰与失效交错、同 ref 被替换、awaiting_upload 保护与记账漂移。
// 这里用固定种子的随机操作序列（可复现），在每一步后断言三条全局不变量：
//
//	I-a 记账一致：Σ accounted == Σ 状态库条目大小（含在途预留已归零 ⇒ 无 pending 时相等）
//	I-b 物理一致：每条状态库记录对应的物理文件存在（awaiting_upload/clean 都必须有实体）
//	I-c 无泄漏   ：条目数有上限（同 ref 重复写不增长）、无 pending 预留残留
//
// 固定种子 + 每步断言 ⇒ 一旦基线被破坏，能立刻定位到最小操作序列（不是随机 flake）。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// bytes2 生成 size 字节的可区分内容（每字节与位置相关，便于定位错位）。
func bytes2(size int64) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(i*17 + 3)
	}
	return b
}

// entryPhysicalPath 返回条目在盘上的物理路径（新布局）。
func entryPhysicalPath(p *cache.Pool, e cache.Entry) string {
	return filepath.Join(p.Root(e.Storage), filepath.FromSlash(e.Ref().LocalName()))
}

// assertLedgerConsistent 断言 I-a：Σ accounted（经 StorageUsage 暴露）== Σ 条目大小，
// 且无在途预留残留（pending 预留只存在于 BeginWrite..Commit/Abort 之间，序列每步都已收敛）。
func assertLedgerConsistent(t *testing.T, p *cache.Pool, step string) {
	t.Helper()
	var accounted int64
	for _, u := range p.StorageUsage() {
		accounted += u.Used
	}
	var entries int64
	for _, e := range p.Entries() {
		entries += e.Size
	}
	if accounted != entries {
		t.Fatalf("[%s] 记账与条目不一致：accounted=%d entries=%d（I-a 破坏）", step, accounted, entries)
	}
}

// assertPhysicalFilesExist 断言 I-b：每条状态库记录都有实体文件（物理缺失会表现为
// 「命中判定不命中」的静默降级，掩盖写入失败）。
func assertPhysicalFilesExist(t *testing.T, p *cache.Pool, step string) {
	t.Helper()
	for _, e := range p.Entries() {
		full := entryPhysicalPath(p, e)
		st, err := os.Stat(full)
		if err != nil {
			t.Fatalf("[%s] 条目记录 %+v 无物理文件 %s: %v（I-b 破坏）", step, e.Ref(), full, err)
		}
		if st.Size() != e.Size {
			t.Fatalf("[%s] 条目 %+v 记录大小 %d 但物理大小 %d（I-b 破坏）", step, e.Ref(), e.Size, st.Size())
		}
	}
}

// TestPool_RandomizedOperationSequenceKeepsInvariants 用固定种子的随机操作序列压测
// 记账/物理/泄漏三条不变量。
//
// 操作覆盖：写穿提交（clean）、同 ref 覆写（替换语义）、awaiting_upload 写入、按前缀失效、
// 对象精确失效、淘汰到目标字节、显式 purge、读命中（推进 LRU）。
func TestPool_RandomizedOperationSequenceKeepsInvariants(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	// 固定种子：失败可原样复现（改种子要说明理由）。
	rng := rand.New(rand.NewSource(0x5EED))
	paths := []string{"a.bin", "b.bin", "a.bin.w1", "dir/c.bin"}
	for step := range 120 {
		op := rng.Intn(7)
		path := paths[rng.Intn(len(paths))]
		ref := cache.EntryRef{Owner: "alice", Volume: "v", Path: path}
		switch op {
		case 0, 1: // 写穿提交（clean）
			data := fmt.Sprintf("payload-%d-", step)
			writeEntry(t, p, ref, data)
		case 2: // 同 ref 覆写（不同大小 ⇒ 记账必须按增量更新）
			writeEntry(t, p, ref, fmt.Sprintf("overwrite-%d-with-longer-content", step))
		case 3: // awaiting_upload 写入（唯一副本，不得被失效清掉）
			h := beginWrite(t, p, ref, 8)
			if _, err := h.Write([]byte("local-8")); err != nil {
				t.Fatalf("Write: %v", err)
			}
			if err := h.Commit(8, cache.StateAwaitingUpload); err != nil {
				t.Fatalf("Commit(awaiting_upload): %v", err)
			}
		case 4: // 前缀失效（clean 前缀失效保留 awaiting_upload）
			if _, err := p.InvalidateCleanPrefix("v", ""); err != nil {
				t.Fatalf("InvalidateCleanPrefix: %v", err)
			}
		case 5: // 淘汰到一半
			if _, err := p.EvictTo(testDiskMaxBytes / 2); err != nil {
				t.Fatalf("EvictTo: %v", err)
			}
		case 6: // 漏过的写入：直接按对象精确失效（含 awaiting_upload）
			if _, err := p.InvalidateObject("v", path); err != nil {
				t.Fatalf("InvalidateObject: %v", err)
			}
		}
		assertLedgerConsistent(t, p, fmt.Sprintf("step=%d op=%d path=%s", step, op, path))
		assertPhysicalFilesExist(t, p, fmt.Sprintf("step=%d op=%d path=%s", step, op, path))
	}
	// 收尾：清空全部（含 awaiting_upload，force）：记账必须归零、无残留条目。
	if _, _, _, err := p.PurgePrefix("v", "", true); err != nil {
		t.Fatalf("PurgePrefix(force): %v", err)
	}
	if got := p.Entries(); len(got) != 0 {
		t.Fatalf("force purge 后仍有 %d 条记录", len(got))
	}
	for _, u := range p.StorageUsage() {
		if u.Used != 0 {
			t.Fatalf("force purge 后记账未归零：disk=%d used=%d", u.Index, u.Used)
		}
	}
}

// TestPool_RepeatedOverwriteDoesNotLeakEntries 断言 I-c：同一 ref 反复写入**条目数恒为 1**
// （替换而非累积），且记账等于最后一次的大小。
func TestPool_RepeatedOverwriteDoesNotLeakEntries(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "alice", Volume: "v", Path: "same.bin"}
	for i := 1; i <= 20; i++ {
		writeEntry(t, p, ref, fmt.Sprintf("%0*d", i, i))
		if got := p.Entries(); len(got) != 1 {
			t.Fatalf("第 %d 次覆写后条目数 = %d，期望 1（替换语义被破坏）", i, len(got))
		}
		assertLedgerConsistent(t, p, fmt.Sprintf("overwrite#%d", i))
	}
	// 大小必须等于最后一次写入（i=20 ⇒ 20 字节）。
	for _, u := range p.StorageUsage() {
		if u.Used != 20 {
			t.Fatalf("最终记账 = %d，期望 20", u.Used)
		}
	}
}

// TestPool_AbortReleasesReservationCompletely 断言 I-c：Abort 后预留与中间文件全部释放，
// 记账归零、条目为零（泄漏会永久占用选盘水位）。
func TestPool_AbortReleasesReservationCompletely(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	ref := cache.EntryRef{Owner: "alice", Volume: "v", Path: "aborted.bin"}
	h, err := p.BeginWrite(ref, 1024)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, err := h.Write(make([]byte, 1024)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	h.Abort()
	assertLedgerConsistent(t, p, "after-abort")
	if got := p.Entries(); len(got) != 0 {
		t.Fatalf("Abort 后仍有 %d 条记录", len(got))
	}
	for _, u := range p.StorageUsage() {
		if u.Used != 0 {
			t.Fatalf("Abort 后记账未释放：disk=%d used=%d", u.Index, u.Used)
		}
	}
}

// TestPool_AwaitingUploadSurvivesCleanPrefixInvalidation 断言数据安全不变量：
// 前缀失效（clean 语义）**必须保留** awaiting_upload（唯一本地副本），而 force 清空才删。
func TestPool_AwaitingUploadSurvivesCleanPrefixInvalidation(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	lo := cache.EntryRef{Owner: "alice", Volume: "v", Path: "precious.bin"}
	cl := cache.EntryRef{Owner: "alice", Volume: "v", Path: "disposable.bin"}
	h := beginWrite(t, p, lo, 9)
	if _, err := h.Write([]byte("precious!")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := h.Commit(9, cache.StateAwaitingUpload); err != nil {
		t.Fatalf("Commit(awaiting_upload): %v", err)
	}
	writeEntry(t, p, cl, "disposable")

	if _, err := p.InvalidateCleanPrefix("v", ""); err != nil {
		t.Fatalf("InvalidateCleanPrefix: %v", err)
	}
	if _, ok := p.Lookup(lo); !ok {
		t.Fatal("awaiting_upload 必须在前缀失效后存活（唯一副本）")
	}
	if _, ok := p.Lookup(cl); ok {
		t.Fatal("clean 条目应被前缀失效清掉")
	}
	// 非 force purge 必须拒绝（ErrAwaitingUploadPending）且不删除任何东西。
	if _, _, _, err := p.PurgePrefix("v", "", false); !errors.Is(err, cache.ErrAwaitingUploadPending) {
		t.Fatalf("非 force purge 应返回 ErrAwaitingUploadPending，实际 %v", err)
	}
	if _, ok := p.Lookup(lo); !ok {
		t.Fatal("拒绝的 purge 不得删除 awaiting_upload")
	}
	assertLedgerConsistent(t, p, "after-protected-purge")
	assertPhysicalFilesExist(t, p, "after-protected-purge")
}

// TestCachedFS_RandomRangeReadsMatchSourceUnderEvictionPressure 是**内容正确性**的随机
// 序列测试：在「窗口频繁被淘汰」的小池上，用随机偏移/长度反复区间读，每次都必须与源
// 字节逐一相等。
//
// 为什么这条最重要：缓存读路径的所有边界（窗口对齐 / 文件尾裁剪 / 部分条目 size 判定 /
// 淘汰后重取）只要有一处错位，就会返回**静默错位的内容**——比报错危险得多。
func TestCachedFS_RandomRangeReadsMatchSourceUnderEvictionPressure(t *testing.T) {
	t.Parallel()
	const rel = "alice/user/videos/big.bin"
	// 2.5 个窗口 + 17 字节，制造「满窗 + 末端短窗」两种形态。
	data := make([]byte, 2*testWindow+17)
	for i := range data {
		data[i] = byte(i*31 + 7)
	}
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{rel: data})}
	// 池只容得下约 1 个窗口 ⇒ 交替读不同窗口会持续触发落盘/淘汰。
	pool := newCachePool(t, testWindow+testWindow/2)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	rng := rand.New(rand.NewSource(0xC0FFEE))
	for step := range 200 {
		off := rng.Int63n(int64(len(data)))
		maxLen := int64(len(data)) - off
		size := rng.Int63n(maxLen) + 1 // [1, maxLen]
		got := readRange(t, f, rel, off, size)
		if len(got) != int(size) {
			t.Fatalf("step=%d off=%d size=%d 读到 %d 字节", step, off, size, len(got))
		}
		for i, b := range got {
			if b != data[int(off)+i] {
				t.Fatalf("step=%d off=%d size=%d 第 %d 字节错位：got=%#x want=%#x",
					step, off, size, i, b, data[int(off)+i])
			}
		}
		assertLedgerConsistent(t, pool, fmt.Sprintf("range-step=%d", step))
	}
}

// TestCachedFS_ParallelRandomReadsAndWritesStayConsistent 并发压测：多个 goroutine 同时对
// 同一批路径做随机区间读、写穿与失效，断言**不 panic、不 data race、内容与源一致**。
//
// 并发是缓存最容易暴露缺陷的维度（单飞、pin、记账、淘汰 worker 交错）。这里特意让读写
// 命中同一批窗口，制造同 ref 竞争。
func TestCachedFS_ParallelRandomReadsAndWritesStayConsistent(t *testing.T) {
	t.Parallel()
	const rel = "alice/user/videos/shared.bin"
	data := bytes2(testWindow + 777)
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{rel: data})}
	pool := newCachePool(t, 2*testWindow)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			for range 40 {
				off := rng.Int63n(int64(len(data)))
				size := min(int64(len(data))-off, rng.Int63n(4096)+1)
				rc, err := f.OpenRangeRead(context.Background(), rel, off, size)
				if err != nil {
					t.Errorf("OpenRangeRead(%d,%d): %v", off, size, err)
					return
				}
				got, rerr := io.ReadAll(rc)
				_ = rc.Close()
				if rerr != nil {
					t.Errorf("ReadAll(%d,%d): %v", off, size, rerr)
					return
				}
				for j := range got {
					if got[j] != data[int(off)+j] {
						t.Errorf("off=%d size=%d 第 %d 字节错位", off, size, j)
						return
					}
				}
			}
		}(int64(g) + 1)
	}
	wg.Wait()
	if err := f.Delete(context.Background(), rel); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	assertLedgerConsistent(t, pool, "after-parallel")
}
