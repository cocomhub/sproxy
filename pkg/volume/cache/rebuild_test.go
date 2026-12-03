// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// rebuildEnv 是一个可完全控制的缓存池测试底座：独立的盘根、独立的状态库路径、
// 以及为重建指定卷归属的 Volumes 列表。
type rebuildEnv struct {
	base      string
	root      string
	statePath string
	store     *cache.Store
	pool      *cache.Pool
}

// newRebuildEnv 构造单盘（1 MiB 上限）缓存池；volumes 是池服务的卷名集合。
func newRebuildEnv(t *testing.T, volumes ...string) *rebuildEnv {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "disk")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("MkdirAll(disk): %v", err)
	}
	statePath := filepath.Join(base, "meta", "pool.json")
	store, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: root, MaxBytes: testDiskMaxBytes}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: testEntryMaxBytes,
		Volumes:       volumes,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	return &rebuildEnv{base: base, root: root, statePath: statePath, store: store, pool: p}
}

// writeDisk 在盘根下写一个物理文件（父目录按需创建）。
func writeDisk(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("MkdirAll(%q): %v", filepath.Dir(full), err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile(%q): %v", full, err)
	}
}

// exists 报告路径是否存在。
func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err == nil {
		return true
	}
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	t.Fatalf("Lstat(%q): %v", path, err)
	return false
}

// TestRebuild_MarksUnverifiedNotClean 是核心安全语义：状态库缺失时，盘上的完整文件
// 只能登记为 unverified（远端核对后才可升 clean），绝不可冒充 clean。
func TestRebuild_MarksUnverifiedNotClean(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	writeDisk(t, env.root, "v/o/user/a", "data")

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	e, ok := env.pool.Lookup(ref)
	if !ok {
		t.Fatal("rebuilt entry must be visible")
	}
	if e.State != cache.StateUnverified {
		t.Fatalf("state=%v, want unverified (must not be clean)", e.State)
	}
	if !e.Rebuilt {
		t.Fatal("Rebuilt flag must be set for entries discovered by rebuild")
	}
	if e.Size != 4 || e.Storage != 0 {
		t.Fatalf("size/storage = %d/%d, want 4/0", e.Size, e.Storage)
	}
	if e.MTime < 1e12 {
		t.Fatalf("MTime must be nanoseconds, got %d", e.MTime)
	}
}

// TestRebuild_RemovesStagingFiles 覆盖中间文件清理：只删缓存自己在保留命名空间内
// 以 `.sproxy-staging.<nonce>.tmp` 结尾的普通文件，其余文件（含同目录下的其它 .tmp、
// 形状不符的文件）一律保留。
func TestRebuild_RemovesStagingFiles(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	leftover := ".sproxy-staging/o/user/a.sproxy-staging.0123456789abcdef.tmp"
	writeDisk(t, env.root, leftover, "half-written")
	// 共享/无关文件：形状不符的保留命名空间文件、普通 .tmp、以及完整条目。
	writeDisk(t, env.root, ".sproxy-staging/o/user/notes.txt", "keep")
	writeDisk(t, env.root, "v/o/user/keep.tmp", "keep")
	writeDisk(t, env.root, "v/o/user/a", "data")

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if exists(t, filepath.Join(env.root, filepath.FromSlash(leftover))) {
		t.Fatal("staging leftover must be removed")
	}
	for _, keep := range []string{".sproxy-staging/o/user/notes.txt", "v/o/user/keep.tmp", "v/o/user/a"} {
		if !exists(t, filepath.Join(env.root, filepath.FromSlash(keep))) {
			t.Fatalf("%q must be kept (only cache-owned staging files are removed)", keep)
		}
	}
	// 完整条目照常登记（清理与登记互不影响）。
	if _, ok := env.pool.Lookup(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}); !ok {
		t.Fatal("complete entry must be registered")
	}
}

// TestRebuild_ParsesPartEntries 覆盖部分条目的还原：`.sproxy-parts/<Path>.W<w>.<off>-<end>`
// 必须能解析回 Part 身份并登记为 unverified；无法解析的同命名空间文件跳过（不登记、不 panic）。
func TestRebuild_ParsesPartEntries(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	partRef := cache.EntryRef{
		Owner: "o", Volume: "v", Path: "o/user/a",
		Part: &cache.Part{Window: 2, Off: 4 << 20, End: 8 << 20},
	}
	writeDisk(t, env.root, partRef.LocalName(), "window-bytes")
	writeDisk(t, env.root, ".sproxy-parts/o/user/bogus.txt", "unparsable")

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	e, ok := env.pool.Lookup(partRef)
	if !ok {
		t.Fatalf("part entry %q must be registered", partRef.LocalName())
	}
	if e.State != cache.StateUnverified {
		t.Fatalf("part state=%v, want unverified", e.State)
	}
	if e.Part == nil || e.Part.Window != 2 || e.Part.Off != 4<<20 || e.Part.End != 8<<20 {
		t.Fatalf("part must be restored from physical name, got %+v", e.Part)
	}
	if e.Size != int64(len("window-bytes")) {
		t.Fatalf("part size=%d", e.Size)
	}
	// 无法解析的文件不得以任何身份进入状态库。
	if n := env.store.Len(); n != 1 {
		t.Fatalf("store len=%d, want 1 (unparsable part name must be skipped)", n)
	}
	if !exists(t, filepath.Join(env.root, filepath.FromSlash(".sproxy-parts/o/user/bogus.txt"))) {
		t.Fatal("unparsable part file must be left untouched")
	}
}

// TestRebuild_PrunesGhostRecords 覆盖「记录存在但物理缺失」：clean/unverified 记录被移除
// （自愈），awaiting_upload 记录同样移除（数据已不在，补传无从谈起），并重算每盘 Used 释放额度。
func TestRebuild_PrunesGhostRecords(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	// 先写入两条幽灵记录（物理均不存在）。
	for _, e := range []cache.Entry{
		{Owner: "o", Volume: "v", Path: "o/user/ghost-clean", Size: 400 << 10, State: cache.StateClean, Storage: 0},
		{Owner: "o", Volume: "v", Path: "o/user/ghost-local", Size: 300 << 10, State: cache.StateAwaitingUpload, Storage: 0},
	} {
		if err := env.store.Put(e); err != nil {
			t.Fatalf("Put(%q): %v", e.Path, err)
		}
	}
	// 盘上有一条真实的、状态库未记录的完整文件。
	writeDisk(t, env.root, "v/o/user/live", strings.Repeat("x", 100<<10))

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if n := env.store.Len(); n != 1 {
		t.Fatalf("store len=%d, want 1 (ghost records pruned)", n)
	}
	if _, ok := env.store.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/ghost-local"}); ok {
		t.Fatal("awaiting_upload ghost record must be pruned (no data to re-upload)")
	}
	// 记账必须以盘上真值重算（100 KiB），而不是残留的 700 KiB。
	if err := env.pool.Reserve(900 << 10); err != nil {
		t.Fatalf("accounting must be recomputed from disk truth: %v", err)
	}
	if err := env.pool.Reserve(1 << 20); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("live entry must still consume its bytes, err=%v", err)
	}
}

// TestRebuild_ReplacedRecordBecomesUnverified 覆盖「记录与物理不一致」：大小不符时以物理为准
// 改写为 unverified（旧状态不可信），并同步记账。
func TestRebuild_ReplacedRecordBecomesUnverified(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	if err := env.store.Put(cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/a", Size: 1, State: cache.StateClean, Storage: 0,
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	writeDisk(t, env.root, "v/o/user/a", "data")

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	e, ok := env.store.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"})
	if !ok {
		t.Fatal("record must survive rebuild")
	}
	if e.State != cache.StateUnverified {
		t.Fatalf("state=%v, want unverified (stale clean must not survive)", e.State)
	}
	if e.Size != 4 {
		t.Fatalf("size=%d, want 4 (physical truth)", e.Size)
	}
	if e.MTime < 1e12 {
		t.Fatalf("MTime must be refreshed from disk, got %d", e.MTime)
	}
	// 记账必须按物理大小（4 字节）。
	if err := env.pool.Reserve(int64(testDiskMaxBytes) - 4); err != nil {
		t.Fatalf("accounting must use physical size: %v", err)
	}
}

// TestRebuild_RetainsConsistentRecord 覆盖「记录与物理一致」：保留原记录与原状态
// （重建不是状态降级机器；只有不可信时才降为 unverified）。
func TestRebuild_RetainsConsistentRecord(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	writeDisk(t, env.root, "v/o/user/a", "data")
	info, err := os.Stat(filepath.Join(env.root, filepath.FromSlash("v/o/user/a")))
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if err := env.store.Put(cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/a", Size: 4,
		MTime: info.ModTime().UnixNano(), State: cache.StateClean, Storage: 0, AccessAt: 12345,
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	e, ok := env.store.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"})
	if !ok {
		t.Fatal("consistent record must be retained")
	}
	if e.State != cache.StateClean || e.AccessAt != 12345 || e.Rebuilt {
		t.Fatalf("consistent record must be untouched, got %+v", e)
	}
}

// TestRebuild_MultiVolumeNewLayoutDeterministic 覆盖布局 v1 的多卷归属：物理名首段即卷名，
// 同池两卷写同一相对路径互不覆盖、各自登记（无需启发式推断）。
func TestRebuild_MultiVolumeNewLayoutDeterministic(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v1", "v2")
	writeDisk(t, env.root, "v1/o/user/c", "seven77")
	writeDisk(t, env.root, "v2/o/user/c", "niner9999")

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	e1, ok := env.store.Get(cache.EntryRef{Owner: "o", Volume: "v1", Path: "o/user/c"})
	if !ok || e1.State != cache.StateUnverified || e1.Size != 7 {
		t.Fatalf("v1 entry = %+v ok=%v, want unverified size 7", e1, ok)
	}
	e2, ok := env.store.Get(cache.EntryRef{Owner: "o", Volume: "v2", Path: "o/user/c"})
	if !ok || e2.State != cache.StateUnverified || e2.Size != 9 {
		t.Fatalf("v2 entry = %+v ok=%v, want unverified size 9", e2, ok)
	}
	if n := env.store.Len(); n != 2 {
		t.Fatalf("store len=%d, want 2 (同路径两卷互不覆盖)", n)
	}
}

// TestRebuild_NoVolumesDeletesUnattributableFiles 覆盖装配遗漏（未配置 Volumes）：旧布局
// 文件无法归属（首段不是任何已知卷名）时一律不登记且**显式删除**——缓存盘根是专有目录，
// 无法归属的普通文件既不可读也不可补传，留着只会永久占盘（Important-5）。幽灵记录照常清理。
func TestRebuild_NoVolumesDeletesUnattributableFiles(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t) // 未给 Volumes
	env.store.SetLayout(0)
	writeDisk(t, env.root, "o/user/a", "data")
	if err := env.store.Put(cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/ghost", Size: 10, State: cache.StateClean, Storage: 0,
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if n := env.store.Len(); n != 0 {
		t.Fatalf("store len=%d, want 0 (new file unregistered, ghost pruned)", n)
	}
	if exists(t, filepath.Join(env.root, "o", "user", "a")) {
		t.Fatal("无法归属的普通文件必须被删除（否则成为永久占盘孤儿）")
	}
}

// TestRebuild_DeletesUnknownVolumePrefix 覆盖新布局下首段不是任何已知卷名的文件（旧布局
// 残留/未知卷）：按孤儿显式删除（与零卷口径一致：缓存盘根是专有目录，孤儿不留）。
func TestRebuild_DeletesUnknownVolumePrefix(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v1", "v2")
	env.store.SetLayout(0)
	writeDisk(t, env.root, "zzz/user/ambiguous", "data")

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if n := env.store.Len(); n != 0 {
		t.Fatalf("store len=%d, want 0（无法归属 ⇒ 不登记）", n)
	}
	if exists(t, filepath.Join(env.root, "zzz", "user", "ambiguous")) {
		t.Fatal("未知卷前缀的普通文件必须被删除（不留永久孤儿）")
	}
}

// TestRebuild_SkipsUnavailableDisk 覆盖盘根不可用（未挂载/根路径不是目录）：Open 把该盘排除
// 出池（标记不可用），重建不失败，该盘上的记录原样保留（无法判定真伪时不得清除用户数据
// 线索）。用「根路径处是普通文件」模拟——跨平台可复现，且 MkdirAll 也修不出目录。
func TestRebuild_SkipsUnavailableDisk(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	statePath := filepath.Join(base, "pool.json")
	store, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if perr := store.Put(cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/a", Size: 10, State: cache.StateAwaitingUpload, Storage: 1,
	}); perr != nil {
		t.Fatalf("Put: %v", perr)
	}
	blocked := filepath.Join(base, "not-mounted")
	if werr := os.WriteFile(blocked, []byte("not a directory"), 0o600); werr != nil {
		t.Fatalf("WriteFile(blocker): %v", werr)
	}
	p, err := cache.Open(cache.Config{
		Storages: []cache.Storage{
			{Index: 0, Root: filepath.Join(base, "disk-0"), MaxBytes: testDiskMaxBytes},
			{Index: 1, Root: blocked, MaxBytes: testDiskMaxBytes},
		},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: testEntryMaxBytes,
		Volumes:       []string{"v"},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	if got := p.Root(1); got != "" {
		t.Fatalf("不可用的盘不得注册根目录，Root(1) = %q", got)
	}

	if rerr := p.Rebuild(); rerr != nil {
		t.Fatalf("Rebuild must tolerate an unavailable disk: %v", rerr)
	}
	if _, ok := store.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}); !ok {
		t.Fatal("records on an unavailable disk must be retained")
	}
}

// TestRebuild_Idempotent 覆盖重复调用：启动重建只允许一次，第二次返回 ErrAlreadyBuilt
// （否则会删除运行期中在途的 staging 中间文件），首次结果保持不变。
func TestRebuild_Idempotent(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	writeDisk(t, env.root, "v/o/user/a", strings.Repeat("x", 300<<10))
	writeDisk(t, env.root, "v/o/user/b", strings.Repeat("y", 300<<10))

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("first Rebuild: %v", err)
	}
	if err := env.pool.Rebuild(); !errors.Is(err, cache.ErrAlreadyBuilt) {
		t.Fatalf("second Rebuild = %v, want ErrAlreadyBuilt（运行期二次重建会删在途 staging）", err)
	}
	if n := env.store.Len(); n != 2 {
		t.Fatalf("store len=%d, want 2", n)
	}
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	e, ok := env.store.Get(ref)
	if !ok || e.State != cache.StateUnverified {
		t.Fatalf("entry must stay unverified after repeated rebuilds, got %+v ok=%v", e, ok)
	}
	// 记账必须等于两文件之和（600 KiB）：剩 424 KiB 可分配，再多 1 字节即失败。
	// 若重复重建把记账翻倍（1.2 MiB）则前一个断言也会失败。
	if err := env.pool.Reserve(424 << 10); err != nil {
		t.Fatalf("accounting must not double count: %v", err)
	}
	if err := env.pool.Reserve(424<<10 + 1); !errors.Is(err, cache.ErrNoStorage) {
		t.Fatalf("accounting must equal the sum of entries, err=%v", err)
	}
}

// TestRebuild_ClosedPool 覆盖关闭后再重建：返回 ErrPoolClosed（不静默成功）。
func TestRebuild_ClosedPool(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	if err := env.pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := env.pool.Rebuild(); !errors.Is(err, cache.ErrPoolClosed) {
		t.Fatalf("Rebuild after close = %v, want ErrPoolClosed", err)
	}
}

// TestRebuild_BatchesAndPause 覆盖分批让出的两条路径：配置 RebuildPause 时按批停顿，
// 未配置时只让出调度（runtime.Gosched）。两者都要求重建仍处理完全部文件。
func TestRebuild_BatchesAndPause(t *testing.T) {
	t.Parallel()
	for _, pause := range []time.Duration{0, time.Millisecond} {
		name := "gosched"
		if pause > 0 {
			name = "pause"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			root := filepath.Join(base, "disk")
			store, err := cache.OpenStore(filepath.Join(base, "pool.json"))
			if err != nil {
				t.Fatalf("OpenStore: %v", err)
			}
			p, oerr := cache.Open(cache.Config{
				Storages:      []cache.Storage{{Index: 0, Root: root, MaxBytes: testDiskMaxBytes}},
				Store:         store,
				Watermark:     1,
				MaxEntryBytes: testEntryMaxBytes,
				Volumes:       []string{"v"},
				RebuildPause:  pause,
			})
			if oerr != nil {
				t.Fatalf("Open: %v", oerr)
			}
			t.Cleanup(func() {
				if cerr := p.Close(); cerr != nil {
					t.Errorf("Close: %v", cerr)
				}
			})
			// 超过实现的分批大小（见 rebuild.go 的 rebuildBatchSize），确保跨批边界。
			const files = 300
			for i := range files {
				writeDisk(t, root, fmt.Sprintf("v/o/user/f%03d", i), "x")
			}
			if rerr := p.Rebuild(); rerr != nil {
				t.Fatalf("Rebuild: %v", rerr)
			}
			if n := store.Len(); n != files {
				t.Fatalf("store len=%d, want %d", n, files)
			}
		})
	}
}

// TestRebuild_DuplicateAcrossDisksCountsOnce 覆盖同一相对路径出现在两块盘上：只登记一次
// （先扫到的盘胜出），不产生重复记录、不报错。
func TestRebuild_DuplicateAcrossDisksCountsOnce(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	diskA := filepath.Join(base, "disk-a")
	diskB := filepath.Join(base, "disk-b")
	store, err := cache.OpenStore(filepath.Join(base, "pool.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, oerr := cache.Open(cache.Config{
		Storages: []cache.Storage{
			{Index: 0, Root: diskA, MaxBytes: testDiskMaxBytes},
			{Index: 1, Root: diskB, MaxBytes: testDiskMaxBytes},
		},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: testEntryMaxBytes,
		Volumes:       []string{"v"},
	})
	if oerr != nil {
		t.Fatalf("Open: %v", oerr)
	}
	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	writeDisk(t, diskA, "v/o/user/a", "aaaa")
	writeDisk(t, diskB, "v/o/user/a", "bbbbbb")

	if rerr := p.Rebuild(); rerr != nil {
		t.Fatalf("Rebuild: %v", rerr)
	}
	if n := store.Len(); n != 1 {
		t.Fatalf("store len=%d, want 1 (duplicate physical name counted once)", n)
	}
	e, ok := store.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"})
	if !ok {
		t.Fatal("entry must be registered")
	}
	if e.Storage != 0 {
		t.Fatalf("storage=%d, want 0 (first scanned disk wins)", e.Storage)
	}
	if e.Size != 4 {
		t.Fatalf("size=%d, want 4 (from the retained disk)", e.Size)
	}
}

// TestRebuild_SkipsUnsafeAndOddEntries 覆盖「跳过且原样保留」的各类物理名：
// 单段路径（无 owner）、保留前缀段（不可安全落盘）、位点非法的部分条目、
// 以及形状不符/非普通文件的 staging 命名空间内容。它们一律不登记、不删除。
func TestRebuild_SkipsUnsafeAndOddEntries(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	odd := []string{
		"README",                           // 单段路径：身份必须以 owner 为首段
		".sproxy-other/o/user/a",           // 保留前缀段：EntryRef.Validate 拒绝
		".sproxy-parts/v1/o/user/a.W0.9-3", // End <= Off：非法位点（新布局）
		".sproxy-staging/o/user/plain.txt", // 形状不符：不是本层创建的中间文件
	}
	for _, rel := range odd {
		writeDisk(t, env.root, rel, "x")
	}
	// 形状匹配但**不是普通文件**（目录）⇒ 不删除。
	if err := os.MkdirAll(filepath.Join(env.root, ".sproxy-staging", "o", "user", "d.sproxy-staging.0123456789abcdef.tmp"), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if n := env.store.Len(); n != 0 {
		t.Fatalf("store len=%d, want 0 (all odd names must be skipped)", n)
	}
	for _, rel := range odd {
		if !exists(t, filepath.Join(env.root, filepath.FromSlash(rel))) {
			t.Fatalf("%q must be left untouched", rel)
		}
	}
	dirKept := filepath.Join(env.root, ".sproxy-staging", "o", "user", "d.sproxy-staging.0123456789abcdef.tmp")
	if !exists(t, dirKept) {
		t.Fatal("non-regular file in staging namespace must not be removed")
	}
}

// TestRebuild_PrunesGhostRecordWhenPathIsNotRegularFile 覆盖任务 6 遗留的「幽灵记账」：
// Lookup 遇非普通文件（此处是目录）不自愈，重建必须把它纠正——记录被移除、记账释放。
func TestRebuild_PrunesGhostRecordWhenPathIsNotRegularFile(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	// 记录声称 o/user/a 是 500 KiB 的条目，但盘上该路径是**目录**。
	if err := env.store.Put(cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/a", Size: 500 << 10, State: cache.StateClean, Storage: 0,
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(env.root, "v", "o", "user", "a"), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if _, ok := env.store.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}); ok {
		t.Fatal("record pointing at a non-regular file must be pruned")
	}
	// 记账必须已释放：整盘额度重新可用。
	if rerr := env.pool.Reserve(testDiskMaxBytes); rerr != nil {
		t.Fatalf("accounting must be released for the pruned ghost record: %v", rerr)
	}
}

// TestRebuild_PartLocalNameRoundTrip 校验「解析与构造严格互逆」：EntryRef.LocalName 是全仓
// 唯一的物理名构造点，重建的解析必须能无损还原 Window/Off/End/Path（否则部分条目会在重建后
// 变成错键或丢失）。
func TestRebuild_PartLocalNameRoundTrip(t *testing.T) {
	t.Parallel()
	cases := []cache.Part{
		{Window: 0, Off: 0, End: 4 << 20},
		{Window: 3, Off: 12 << 20, End: 16 << 20},
		{Window: 1024, Off: 1, End: 2},
	}
	for _, part := range cases {
		ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/deep/a.bin", Part: &part}
		env := newRebuildEnv(t, "v")
		writeDisk(t, env.root, ref.LocalName(), "payload")
		if err := env.pool.Rebuild(); err != nil {
			t.Fatalf("Rebuild(%+v): %v", part, err)
		}
		e, ok := env.pool.Lookup(ref)
		if !ok {
			t.Fatalf("part %+v must be registered from %q", part, ref.LocalName())
		}
		if e.Part == nil {
			t.Fatalf("part identity must be restored, got %+v", e)
		}
		if *e.Part != part {
			t.Fatalf("round trip mismatch: constructed %+v, restored %+v", part, *e.Part)
		}
		if e.Path != ref.Path || e.Owner != ref.Owner || e.Volume != ref.Volume {
			t.Fatalf("identity mismatch: %+v", e)
		}
	}
}

// TestRebuild_MTimeMismatchDowngradesToUnverified 覆盖「大小相同但 mtime 变了」：文件被外部
// 替换成同样大小的另一份内容时，旧 clean 不可信 ⇒ 降为 unverified（mtime 是唯一可得证据）。
func TestRebuild_MTimeMismatchDowngradesToUnverified(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	writeDisk(t, env.root, "v/o/user/a", "data")
	info, err := os.Stat(filepath.Join(env.root, filepath.FromSlash("v/o/user/a")))
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perr := env.store.Put(cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/a", Size: 4,
		MTime: info.ModTime().UnixNano() - 1_000_000_000, // 一秒前的 mtime
		State: cache.StateClean, Storage: 0,
	}); perr != nil {
		t.Fatalf("Put: %v", perr)
	}

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	e, ok := env.store.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"})
	if !ok {
		t.Fatal("record must survive")
	}
	if e.State != cache.StateUnverified {
		t.Fatalf("state=%v, want unverified (mtime changed)", e.State)
	}
	if e.MTime != info.ModTime().UnixNano() {
		t.Fatalf("mtime must be refreshed from disk, got %d want %d", e.MTime, info.ModTime().UnixNano())
	}
}

// TestRebuild_RetainsRecordOnUnknownStorage 覆盖记录指向池外盘索引：无法判定真伪 ⇒ 原样保留
// （不得因「盘不在池中」而静默删除用户数据线索）。
func TestRebuild_RetainsRecordOnUnknownStorage(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	ghost := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/elsewhere"}
	if err := env.store.Put(cache.Entry{
		Owner: "o", Volume: "v", Path: ghost.Path, Size: 10, State: cache.StateClean, Storage: 7,
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if _, ok := env.store.Get(ghost); !ok {
		t.Fatal("record on an unknown storage index must be retained")
	}
}

// TestRebuild_PersistsSnapshot 校验重建结果**落到盘上**：重启后从同一快照重新打开，
// 仍能看到 unverified 条目与 Rebuilt 标记（否则重建只是内存假象，重启会再次全扫或丢条目）。
func TestRebuild_PersistsSnapshot(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	writeDisk(t, env.root, "v/o/user/a", "data")

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	reopened, err := cache.OpenStore(env.statePath)
	if err != nil {
		t.Fatalf("OpenStore(reopen): %v", err)
	}
	e, ok := reopened.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"})
	if !ok {
		t.Fatal("rebuilt entry must be persisted to the snapshot file")
	}
	if e.State != cache.StateUnverified || !e.Rebuilt || e.Size != 4 {
		t.Fatalf("persisted entry = %+v, want unverified/rebuilt/size 4", e)
	}
}

// TestRebuild_NewLayoutWholeAndPart 覆盖布局 v1 的物理名解析：完整条目 `<卷>/<路径>`、
// 部分条目 `.sproxy-parts/<卷>/<路径>.W...` 都能无损登记；多卷同路径互不覆盖。
func TestRebuild_NewLayoutWholeAndPart(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v1", "v2")
	whole1 := cache.EntryRef{Owner: "o", Volume: "v1", Path: "o/user/a"}
	whole2 := cache.EntryRef{Owner: "o", Volume: "v2", Path: "o/user/a"}
	part := cache.EntryRef{Owner: "o", Volume: "v1", Path: "o/user/a",
		Part: &cache.Part{Window: 1, Off: 4 << 20, End: 8 << 20}}
	writeDisk(t, env.root, whole1.LocalName(), "v1-bytes")
	writeDisk(t, env.root, whole2.LocalName(), "v2-bytes!!")
	writeDisk(t, env.root, part.LocalName(), "window")

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	for ref, want := range map[cache.EntryRef]int64{
		whole1: int64(len("v1-bytes")),
		whole2: int64(len("v2-bytes!!")),
		part:   int64(len("window")),
	} {
		e, ok := env.store.Get(ref)
		if !ok || e.State != cache.StateUnverified || e.Size != want {
			t.Fatalf("entry %+v = %+v ok=%v, want unverified size %d", ref, e, ok, want)
		}
	}
	if got, rerr := readCacheBytes(env, whole1); rerr != nil || string(got) != "v1-bytes" {
		t.Fatalf("v1 content = %q err=%v", got, rerr)
	}
	if got, rerr := readCacheBytes(env, whole2); rerr != nil || string(got) != "v2-bytes!!" {
		t.Fatalf("v2 content = %q err=%v", got, rerr)
	}
}

// readCacheBytes 读取条目在盘 0 上的物理内容（新布局名）。
func readCacheBytes(env *rebuildEnv, ref cache.EntryRef) ([]byte, error) {
	return os.ReadFile(filepath.Join(env.root, filepath.FromSlash(ref.LocalName())))
}

// TestRebuild_MigratesLegacyLayoutRecords 覆盖旧布局一次性迁移：状态库记录（clean 与
// awaiting_upload）对应的旧物理文件被搬到新布局路径，状态保持不变，清单记为 layout=1。
func TestRebuild_MigratesLegacyLayoutRecords(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	env.store.SetLayout(0)
	writeDisk(t, env.root, "o/user/clean", "data")
	writeDisk(t, env.root, "o/user/local", "keepme")
	if err := env.store.Put(cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/clean", Size: 4, State: cache.StateClean, Storage: 0,
	}); err != nil {
		t.Fatalf("Put(clean): %v", err)
	}
	if err := env.store.Put(cache.Entry{
		Owner: "o", Volume: "v", Path: "o/user/local", Size: 6, State: cache.StateAwaitingUpload, Storage: 0, LocalHash: "h",
	}); err != nil {
		t.Fatalf("Put(awaiting_upload): %v", err)
	}

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	for _, name := range []string{"clean", "local"} {
		if exists(t, filepath.Join(env.root, "o", "user", name)) {
			t.Fatalf("旧布局文件 %q 必须已被迁移", name)
		}
		if !exists(t, filepath.Join(env.root, "v", "o", "user", name)) {
			t.Fatalf("新布局文件 %q 必须存在", name)
		}
	}
	if e, ok := env.store.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/clean"}); !ok || e.State != cache.StateClean {
		t.Fatalf("clean 记录状态必须保持，got %+v ok=%v", e, ok)
	}
	e, ok := env.store.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/local"})
	if !ok || e.State != cache.StateAwaitingUpload || e.LegacyPath {
		t.Fatalf("awaiting_upload 记录必须保持且不标 LegacyPath，got %+v ok=%v", e, ok)
	}
	reopened, err := cache.OpenStore(env.statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if layout, known := reopened.Layout(); !known || layout != 1 {
		t.Fatalf("迁移后清单 layout=%d known=%v, want 1/true", layout, known)
	}
}

// TestRebuild_MigratesLegacyLayoutOrphans 覆盖旧布局孤儿迁移：盘上无记录的旧布局文件
// 按声明卷归属（单卷池直接归属），rename 到新路径并登记 unverified；部分条目同理。
func TestRebuild_MigratesLegacyLayoutOrphans(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	env.store.SetLayout(0)
	writeDisk(t, env.root, "o/user/a", "data")
	part := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/b",
		Part: &cache.Part{Window: 0, Off: 0, End: 4}}
	writeDisk(t, env.root, ".sproxy-parts/o/user/b.W0.0-4", "part")

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	whole := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if !exists(t, filepath.Join(env.root, filepath.FromSlash(whole.LocalName()))) {
		t.Fatal("旧布局完整条目必须迁移到新路径")
	}
	if e, ok := env.store.Get(whole); !ok || e.State != cache.StateUnverified {
		t.Fatalf("迁移后的孤儿必须登记 unverified，got %+v ok=%v", e, ok)
	}
	if !exists(t, filepath.Join(env.root, filepath.FromSlash(part.LocalName()))) {
		t.Fatal("旧布局部分条目必须迁移到新路径")
	}
	if e, ok := env.store.Get(part); !ok || e.State != cache.StateUnverified || e.Part == nil {
		t.Fatalf("迁移后的部分条目必须登记 unverified，got %+v ok=%v", e, ok)
	}
	if exists(t, filepath.Join(env.root, "o", "user", "a")) {
		t.Fatal("旧布局路径不得残留")
	}
}

// TestRebuild_MigrateLegacyDeletesUnattributable 覆盖旧布局无法归属的孤儿：多卷池无记录时
// 旧路径无法唯一推断归属 ⇒ 显式删除（缓存盘根是专有目录）。
func TestRebuild_MigrateLegacyDeletesUnattributable(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v1", "v2")
	env.store.SetLayout(0)
	writeDisk(t, env.root, "zzz/user/ambiguous", "data")

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if exists(t, filepath.Join(env.root, "zzz", "user", "ambiguous")) {
		t.Fatal("无法归属的旧布局孤儿必须被删除")
	}
	if n := env.store.Len(); n != 0 {
		t.Fatalf("store len=%d, want 0", n)
	}
}

// TestRebuild_AwaitingUploadRenameFailureKeepsLegacyPath 覆盖 awaiting_upload 迁移失败：rename 失败
// 时**保留旧文件**并标记 LegacyPath，读路径双路径兜底可读；clean 迁移失败则丢弃记录。
func TestRebuild_AwaitingUploadRenameFailureKeepsLegacyPath(t *testing.T) {
	t.Parallel()
	env := newRebuildEnv(t, "v")
	env.store.SetLayout(0)
	writeDisk(t, env.root, "o/user/local", "keepme")
	// 阻断新路径的父目录（v/o/user 是普通文件 ⇒ MkdirAll/rename 失败，跨平台确定）。
	writeDisk(t, env.root, "v/o/user", "blocker")
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/local"}
	if err := env.store.Put(cache.Entry{
		Owner: "o", Volume: "v", Path: ref.Path, Size: 6, State: cache.StateAwaitingUpload, Storage: 0, LocalHash: "h",
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	cleanRef := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/clean"}
	writeDisk(t, env.root, "o/user/clean", "data")
	if err := env.store.Put(cache.Entry{
		Owner: "o", Volume: "v", Path: cleanRef.Path, Size: 4, State: cache.StateClean, Storage: 0,
	}); err != nil {
		t.Fatalf("Put(clean): %v", err)
	}

	if err := env.pool.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if !exists(t, filepath.Join(env.root, "o", "user", "local")) {
		t.Fatal("awaiting_upload 迁移失败必须保留旧文件（唯一副本）")
	}
	e, ok := env.store.Get(ref)
	if !ok || !e.LegacyPath || e.State != cache.StateAwaitingUpload {
		t.Fatalf("awaiting_upload 记录必须保留并标记 LegacyPath，got %+v ok=%v", e, ok)
	}
	if _, ok := env.pool.Lookup(ref); !ok {
		t.Fatal("LegacyPath 条目读路径必须双路径兜底命中")
	}
	// clean 迁移失败 ⇒ 丢弃记录（可重建）。
	if _, ok := env.store.Get(cleanRef); ok {
		t.Fatal("clean 迁移失败必须丢弃记录（可重建缓存）")
	}
}

// TestRebuild_LegacyMigrationIdempotentAcrossRestart 覆盖迁移幂等：首次迁移写 layout=1，
// 重启后不再重复迁移、条目与物理文件保持新布局。
func TestRebuild_LegacyMigrationIdempotentAcrossRestart(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "disk")
	statePath := filepath.Join(base, "meta", "pool.json")
	store, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	cfg := cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: root, MaxBytes: testDiskMaxBytes}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: testEntryMaxBytes,
		Volumes:       []string{"v"},
	}
	p1, err := cache.Open(cfg)
	if err != nil {
		t.Fatalf("Open p1: %v", err)
	}
	store.SetLayout(0)
	writeDisk(t, root, "o/user/a", "data")
	if perr := store.Put(cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 4,
		State: cache.StateAwaitingUpload, Storage: 0, LocalHash: "h"}); perr != nil {
		t.Fatalf("Put: %v", perr)
	}
	if rerr := p1.Rebuild(); rerr != nil {
		t.Fatalf("Rebuild p1: %v", rerr)
	}
	if cerr := p1.Close(); cerr != nil {
		t.Fatalf("Close p1: %v", cerr)
	}
	reopened, err := cache.OpenStore(statePath)
	if err != nil {
		t.Fatalf("OpenStore(reopen): %v", err)
	}
	if layout, known := reopened.Layout(); !known || layout != 1 {
		t.Fatalf("layout=%d known=%v, want 1/true", layout, known)
	}
	p2, err := cache.Open(cache.Config{
		Storages:      cfg.Storages,
		Store:         reopened,
		Watermark:     1,
		MaxEntryBytes: testEntryMaxBytes,
		Volumes:       []string{"v"},
	})
	if err != nil {
		t.Fatalf("Open p2: %v", err)
	}
	t.Cleanup(func() { _ = p2.Close() })
	if err := p2.Rebuild(); err != nil {
		t.Fatalf("Rebuild p2: %v", err)
	}
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	e, ok := reopened.Get(ref)
	if !ok || e.State != cache.StateAwaitingUpload {
		t.Fatalf("重启后条目必须保持 awaiting_upload，got %+v ok=%v", e, ok)
	}
	if !exists(t, filepath.Join(root, filepath.FromSlash(ref.LocalName()))) {
		t.Fatal("新布局文件必须在重启后仍存在")
	}
	if exists(t, filepath.Join(root, "o", "user", "a")) {
		t.Fatal("旧布局文件不得复活")
	}
}

// TestRebuild_PrunesEmptyDirs 锁定启动重建**回收历史空目录**（含 `.sproxy-staging` /
// `.sproxy-parts` 子树里的空壳）。
//
// 为什么必须放在重建里：删除路径已经会清空父目录（prune.go），但**历史残留**（本修复前产生）
// 永远不会再被访问到 ⇒ 只能靠一次全盘扫描收敛。重建期 `rebuilding=true`，池拒绝一切写入，
// 因此「目录为空」的判断在此刻是**确定**的（运行期做不到，并发写入会误删刚建的目录）。
func TestRebuild_PrunesEmptyDirs(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	root := p.Root(0)
	// 造历史残留：多层空目录（模拟被删条目留下的壳）+ 一个真实条目。
	for _, rel := range []string{
		"v/s/c1/c2/c3",
		".sproxy-parts/v/s/c1/c2/c3",
		".sproxy-staging/v/s/c1/c2/c3",
	} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(rel)), 0o700); err != nil {
			t.Fatalf("MkdirAll %s: %v", rel, err)
		}
	}
	// staging 下**形如中间文件**的目录（外部误放/非本层创建）必须在重建后保留。
	oddDir := filepath.Join(root, filepath.FromSlash(".sproxy-staging/v/o/user/d.sproxy-staging.0123456789abcdef.tmp"))
	if err := os.MkdirAll(oddDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	keep := cache.EntryRef{Owner: "v", Volume: "v", Path: "v/user/keep"}
	writeEntry(t, p, keep, "payload")

	if err := p.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	// 三个命名空间里的**容器路径链**空壳都回收（删除路径只清自己经过的链路，历史残留
	// 只能靠全盘扫描；staging 生产实测曾累积 33 个）。
	for _, rel := range []string{
		"v/s/c1/c2/c3",
		".sproxy-parts/v/s/c1/c2/c3",
		".sproxy-staging/v/s/c1/c2/c3",
	} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("历史空目录应被回收：%s（err=%v）", rel, err)
		}
	}
	// 但 staging 下**形如中间文件**的目录必须保留（不是本层创建的，既有语义是原样保留）。
	odd := filepath.Join(root, filepath.FromSlash(".sproxy-staging/v/o/user/d.sproxy-staging.0123456789abcdef.tmp"))
	if _, err := os.Stat(odd); err != nil {
		t.Fatalf("staging 下形如中间文件的目录必须保留：%v", err)
	}
	// 有内容的目录及其上级必须保留，条目必须仍在。
	// 条目物理名 = `<卷名>/<Path>` ⇒ 实际落 `v/v/user/keep`（故有内容的目录是 `v/v/user`）。
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash("v/v/user"))); err != nil {
		t.Fatalf("有内容的目录不得删除：%v", err)
	}
	if _, ok := p.Lookup(keep); !ok {
		t.Fatal("条目必须仍在")
	}
	// 命名空间根与卷段本身保留（结构锚点）。
	for _, rel := range []string{"v", ".sproxy-parts", ".sproxy-staging"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("%s 必须保留：%v", rel, err)
		}
	}
}
