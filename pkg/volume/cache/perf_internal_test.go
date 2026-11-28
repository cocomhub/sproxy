// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// perf_internal_test.go 是缓存池热路径的**性能基准**（不是功能门禁）：
//
//   - BenchmarkSnapshotSort100k：状态库全表快照（克隆 + 排序）的成本——淘汰/核对/失效
//     候选都曾以它为基础，锁内全表克隆会直接放大命中读延迟。
//   - BenchmarkEvict200k：全池淘汰一轮的成本（候选汇总 + 排序 + 摘除 + 删除前复核）。
//
// 数据量可缩放：默认 100k/200k，缩小后按比例外推（见 -benchtime 与 n 参数）。
// 条目直接写状态库（不落物理文件），删除前复核对「文件不存在」是幂等空操作——
// 因此基准测的是**元数据路径**的成本，正是淘汰抖动的主因。

import (
	"path/filepath"
	"strconv"
	"testing"
)

// seedStoreEntries 往状态库写入 n 条 clean 条目（盘 0，体积 1 字节）。
func seedStoreEntries(b *testing.B, s *Store, n int) {
	b.Helper()
	for i := range n {
		e := Entry{
			Owner: "o", Volume: "v",
			Path:     "o/user/file-" + strconv.Itoa(i),
			Size:     1,
			State:    StateClean,
			Storage:  0,
			AccessAt: int64(i),
		}
		if err := s.Put(e); err != nil {
			b.Fatalf("Put(%d): %v", i, err)
		}
	}
}

// BenchmarkSnapshotSort100k 测 10 万条目的全表快照（克隆 + 稳定键排序）。
func BenchmarkSnapshotSort100k(b *testing.B) {
	s, err := OpenStore(filepath.Join(b.TempDir(), "snapshot.json"))
	if err != nil {
		b.Fatalf("OpenStore: %v", err)
	}
	seedStoreEntries(b, s, 100_000)
	b.ResetTimer()
	for range b.N {
		snap := s.Snapshot()
		if len(snap) != 100_000 {
			b.Fatalf("snapshot len=%d", len(snap))
		}
	}
}

// BenchmarkStoreKeys100k 测「仅取排序键」的成本（淘汰/核对候选的锁内取数面）。
func BenchmarkStoreKeys100k(b *testing.B) {
	s, err := OpenStore(filepath.Join(b.TempDir(), "snapshot.json"))
	if err != nil {
		b.Fatalf("OpenStore: %v", err)
	}
	seedStoreEntries(b, s, 100_000)
	b.ResetTimer()
	for range b.N {
		if got := len(s.Keys()); got != 100_000 {
			b.Fatalf("keys len=%d", got)
		}
	}
}

// BenchmarkEvict200k 测 20 万条目的一轮全池淘汰（EvictTo(0)）。
func BenchmarkEvict200k(b *testing.B) {
	const n = 200_000
	base := b.TempDir()
	store, err := OpenStore(filepath.Join(base, "snapshot.json"))
	if err != nil {
		b.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(base, "disk"), MaxBytes: 1 << 40}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
		Volumes:       []string{"v"},
	})
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	defer func() { _ = p.Close() }()
	p.StopFlusher()

	for range b.N {
		b.StopTimer()
		for i := range n {
			e := Entry{
				Owner: "o", Volume: "v",
				Path:     "o/user/file-" + strconv.Itoa(i),
				Size:     1,
				State:    StateClean,
				Storage:  0,
				AccessAt: int64(i),
			}
			if cerr := p.Commit(e); cerr != nil {
				b.Fatalf("Commit(%d): %v", i, cerr)
			}
		}
		if got := p.store.Len(); got != n {
			b.Fatalf("前置：种入条目数=%d, want %d", got, n)
		}
		b.StartTimer()
		res, eerr := p.EvictTo(0)
		if eerr != nil {
			b.Fatalf("EvictTo: %v", eerr)
		}
		if res.Entries != n {
			b.Fatalf("evicted entries=%d, want %d (store len=%d)", res.Entries, n, p.store.Len())
		}
	}
}

// BenchmarkEvictPartialFlush20k 是 EvictTo(0) 的**对照基准**：只淘汰约 10%（留大半条目），
// 且包含 200 个真实小文件与淘汰末尾的真实 Flush（EvictTo(0) 会在空表上落盘，掩盖 Snapshot/
// Flush 成本——审查明确指出该掩盖效应）。每轮在 StopTimer 内把被淘汰的 2000 条补回。
func BenchmarkEvictPartialFlush20k(b *testing.B) {
	const n, evictCount, realFiles = 20_000, 2_000, 200
	p, _, _ := newPerfPool(b, 0)
	seed := func(from, to int) {
		for i := from; i < to; i++ {
			e := Entry{Owner: "o", Volume: "v", Path: "o/user/f-" + strconv.Itoa(i),
				Size: 1, State: StateClean, Storage: 0, AccessAt: int64(i)}
			if err := p.Commit(e); err != nil {
				b.Fatalf("Commit(%d): %v", i, err)
			}
		}
	}
	// 落一小批真实文件（其余为元数据条目）：真实文件验证淘汰的物理删除路径。
	for i := range realFiles {
		ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/real-" + strconv.Itoa(i)}
		writeInternalCleanCleanup(b, p, ref, "x")
	}
	for range b.N {
		b.StopTimer()
		seed(0, n)
		b.StartTimer()
		// 目标 = 已用 - 10%：淘汰 2000 条、保留 18000 条（Flush 需真实序列化大半条目）。
		res, err := p.evictTo(0, int64(n-evictCount))
		if err != nil {
			b.Fatalf("evictTo: %v", err)
		}
		if res.Entries < evictCount {
			b.Fatalf("evicted=%d, 期望至少 %d", res.Entries, evictCount)
		}
	}
}

// writeInternalCleanCleanup 是 writeInternalClean 的基准版（b 而非 t）。
func writeInternalCleanCleanup(b *testing.B, p *Pool, ref EntryRef, data string) {
	b.Helper()
	h, err := p.BeginWrite(ref, int64(len(data)))
	if err != nil {
		b.Fatalf("BeginWrite: %v", err)
	}
	b.Cleanup(h.Abort)
	if _, werr := h.Write([]byte(data)); werr != nil {
		b.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(int64(len(data)), StateClean); cerr != nil {
		b.Fatalf("Commit: %v", cerr)
	}
}
