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
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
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

	for round := range b.N {
		b.StopTimer()
		// 每轮的路径加轮次前缀：淘汰后同一路径的亲和必须已回收；若沿用同一路径，第二轮
		// 会因「亲和已释放 + 物理文件已删」走不同路径，使「写入段」成本失真（基准只应
		// 比较淘汰段，但种入也不该依赖上一轮残留）。
		prefix := "o/user/r" + strconv.Itoa(round) + "-file-"
		for i := range n {
			e := Entry{
				Owner: "o", Volume: "v",
				Path:     prefix + strconv.Itoa(i),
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

// BenchmarkCachedFSOpenReadHit 测**整文件本地命中**的打开成本（`OpenRead` + `Close`）：
// 命中路径曾先 `Pool.Lookup`（Lstat）再 `Pool.openEntry`（Open）两次解析盘根，深度 4 的
// 缓存条目上各约 75µs。当前实现按平台：Linux 为一次 `openat2`（含 fstat），其他 Unix 为
// 逐段 `openat`，**Windows/js 仍为 Lstat + Open 两次解析**（P2-2 拒绝符号链接 +
// 无 openat 等价物）——Windows 上本基准因此与旧实现同量级，Linux 上应明显更低。
// 口径：本地盘 IO，不含任何远端 RTT。
func BenchmarkCachedFSOpenReadHit(b *testing.B) {
	base := b.TempDir()
	store, err := OpenStore(filepath.Join(base, "state.json"))
	if err != nil {
		b.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(base, "disk"), MaxBytes: 1 << 30}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
		Volumes:       []string{"v"},
	})
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	p.StopFlusher()
	b.Cleanup(func() { _ = p.Close() })
	inner := syncpkg.NewLocalFS(filepath.Join(base, "remote"), nil)
	const remote = "alice/user/docs/hit.bin"
	if werr := inner.WriteFile(context.Background(), syncpkg.LogicalKey{}, remote,
		bytes.NewReader(bytes.Repeat([]byte("x"), 1024)), 1024, 0); werr != nil {
		b.Fatalf("seed remote: %v", werr)
	}
	cfs, cerr := NewCachedFS(inner, p, FSOptions{Volume: "v"})
	if cerr != nil {
		b.Fatalf("NewCachedFS: %v", cerr)
	}
	// 先冷读一次把整文件条目填进缓存（此后全部走命中路径）。
	rc, oerr := cfs.OpenRead(context.Background(), remote)
	if oerr != nil {
		b.Fatalf("warm OpenRead: %v", oerr)
	}
	if _, rerr := io.Copy(io.Discard, rc); rerr != nil {
		b.Fatalf("warm read: %v", rerr)
	}
	_ = rc.Close()
	if _, ok := p.Lookup(EntryRef{Owner: "alice", Volume: "v", Path: remote}); !ok {
		b.Fatal("前置：整文件条目未命中")
	}
	b.ResetTimer()
	for range b.N {
		h, herr := cfs.OpenRead(context.Background(), remote)
		if herr != nil {
			b.Fatalf("hit OpenRead: %v", herr)
		}
		if cerr := h.Close(); cerr != nil {
			b.Fatalf("hit Close: %v", cerr)
		}
	}
}

// wideFakeFS 是「大文件 + 只读区间」的远程 FS 桩：Stat 报告固定大小，区间读只提供测试
// 真正会消费的字节（部分条目命中时不会回源）。
type wideFakeFS struct {
	size int64
}

func (f *wideFakeFS) Stat(context.Context, string) (*syncpkg.Entry, error) {
	return &syncpkg.Entry{Name: "big.bin", Size: f.size}, nil
}

func (f *wideFakeFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(io.LimitReader(bytes.NewReader(nil), 0)), nil
}

func (f *wideFakeFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) { return nil, nil }
func (f *wideFakeFS) WriteFile(context.Context, syncpkg.LogicalKey, string, io.Reader, int64, int64) error {
	return nil
}
func (f *wideFakeFS) Rename(context.Context, string, string) error { return nil }
func (f *wideFakeFS) Delete(context.Context, string) error         { return nil }
func (f *wideFakeFS) MakeDir(context.Context, string) error        { return nil }

// BenchmarkOpenRangeReadFirstByte512Windows 测「**512 个对齐窗口全部已有部分条目**时区间读
// 的首字节延迟」：旧实现在构造读流前逐窗口 `Lookup`（512 次 Lstat）才能判定本地覆盖；
// 改为「整文件 O(1) 判定 + 缺失即回源/按需读窗口」后，首字节无需先扫全部窗口。
//
// **口径说明**：本基准用进程内桩 inner（`wideFakeFS`），数字**不含远端 Stat RTT**；真实
// 满窗命中还会按 `FSOptions.SizeCacheTTL` 打一次远端大小确认（首窗口），后续窗口复用缓存。
func BenchmarkOpenRangeReadFirstByte512Windows(b *testing.B) {
	const windows, remoteSize = 512, int64(512) * windowSize
	base := b.TempDir()
	store, err := OpenStore(filepath.Join(base, "state.json"))
	if err != nil {
		b.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(base, "disk"), MaxBytes: 1 << 40}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 30,
		Volumes:       []string{"v"},
	})
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	p.StopFlusher()
	b.Cleanup(func() { _ = p.Close() })
	const pathBig = "alice/user/videos/big.bin"
	seedPartEntries(b, p, pathBig, windows)
	cfs, cerr := NewCachedFS(&wideFakeFS{size: remoteSize}, p, FSOptions{Volume: "v"})
	if cerr != nil {
		b.Fatalf("NewCachedFS: %v", cerr)
	}
	b.ResetTimer()
	for range b.N {
		// 读整个 512 窗口区间但只消费首字节：首字节前不得扫描 512 个窗口。
		rc, rerr := cfs.OpenRangeRead(context.Background(), pathBig, 0, remoteSize)
		if rerr != nil {
			b.Fatalf("OpenRangeRead: %v", rerr)
		}
		var one [1]byte
		if _, rerr := io.ReadFull(rc, one[:]); rerr != nil {
			b.Fatalf("first byte: %v", rerr)
		}
		_ = rc.Close()
	}
}

// seedPartEntries 为 pathBig 的每个对齐窗口写入一条部分条目记录与物理文件：窗口 0 写满
// （基准只消费首字节，但读路径按窗口粒度整块读入），其余窗口只写 1 字节占位——它们的
// 记录大小足以覆盖，内容不会被本次基准读取。
func seedPartEntries(b *testing.B, p *Pool, pathBig string, windows int) {
	b.Helper()
	for i := range windows {
		win := Part{Window: i, Off: int64(i) * windowSize, End: int64(i+1) * windowSize}
		ref := EntryRef{Owner: "alice", Volume: "v", Path: pathBig, Part: &win}
		e := Entry{Owner: ref.Owner, Volume: ref.Volume, Path: ref.Path, Part: &win,
			Size: windowSize, State: StateClean, Storage: 0}
		if err := p.Commit(e); err != nil {
			b.Fatalf("Commit(part %d): %v", i, err)
		}
		full := filepath.Join(p.Root(0), filepath.FromSlash(ref.LocalName()))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			b.Fatalf("MkdirAll(part %d): %v", i, err)
		}
		data := []byte("x")
		if i == 0 {
			data = bytes.Repeat([]byte("x"), int(windowSize))
		}
		if err := os.WriteFile(full, data, 0o600); err != nil {
			b.Fatalf("WriteFile(part %d): %v", i, err)
		}
	}
}

// BenchmarkPassthroughInvalidateWithAbsentPath 测「直传成功后失效收尾」在**该对象没有任何
// 缓存条目**时的成本（池打满后直传是主流路径：策略拒绝 / 首写 / 容量预检失败）。
//
// 判据：文件级索引快路径必须让该收尾与池规模**无关**（不得退化为 O(条目数) 前缀遍历）。
// 实测（Windows 12th Gen i7-12700F，20 万条目）：快路径 135 ns/op、0 allocs；
// 变异（去掉 `keyCountForPath`，退化为两次全表前缀遍历）**52 ms/op、22 MB/op**——380000×。
func BenchmarkPassthroughInvalidateWithAbsentPath(b *testing.B) {
	s, err := OpenStore(filepath.Join(b.TempDir(), "snapshot.json"))
	if err != nil {
		b.Fatalf("OpenStore: %v", err)
	}
	seedStoreEntries(b, s, 200_000)
	p := &Pool{store: s}
	c := &CachedFS{opts: FSOptions{Volume: "v"}, sizeCache: newSizeCache(0)}
	c.Rebind(p, nil)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		c.invalidateAfterPassthrough("o/user/never-cached.bin")
	}
}
