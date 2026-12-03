// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// mustOpen 打开状态库，失败即终止（t.Helper() 便于定位调用点）。
func mustOpen(t *testing.T, path string) *cache.Store {
	t.Helper()
	s, err := cache.OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore(%q): %v", path, err)
	}
	return s
}

// mustPut 写入条目，失败即终止。
func mustPut(t *testing.T, s *cache.Store, e cache.Entry) {
	t.Helper()
	if err := s.Put(e); err != nil {
		t.Fatalf("Put(%+v): %v", e, err)
	}
}

// mustFlush 落盘，失败即终止。
func mustFlush(t *testing.T, s *cache.Store) {
	t.Helper()
	if err := s.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
}

// mustGet 读取条目，不存在即终止。
func mustGet(t *testing.T, s *cache.Store, ref cache.EntryRef) cache.Entry {
	t.Helper()
	e, ok := s.Get(ref)
	if !ok {
		t.Fatalf("Get(%+v): missing", ref)
	}
	return e
}

// TestStore_SaveLoadAndMergeAccess 锁定「Put → Flush → 重新打开 → Get」的最小往返。
func TestStore_SaveLoadAndMergeAccess(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "state.json")
	s := mustOpen(t, p)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	mustPut(t, s, cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 10, State: cache.StateClean, AccessAt: 100})
	mustFlush(t, s)

	s2 := mustOpen(t, p)
	e, ok := s2.Get(ref)
	if !ok || e.Size != 10 || e.State != cache.StateClean {
		t.Fatalf("got %+v ok=%v", e, ok)
	}
}

// TestStore_CorruptFileStartsEmpty 锁定损坏快照 ⇒ 空库 + 无错误（调用方走重建语义）。
func TestStore_CorruptFileStartsEmpty(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(p, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := mustOpen(t, p)
	if s.Len() != 0 {
		t.Fatalf("len=%d", s.Len())
	}
}

// TestStore_MissingFileStartsEmpty 锁定缺失快照 ⇒ 空库 + 无错误（首次启动）。
func TestStore_MissingFileStartsEmpty(t *testing.T) {
	t.Parallel()
	s := mustOpen(t, filepath.Join(t.TempDir(), "nope", "state.json"))
	if s.Len() != 0 {
		t.Fatalf("len=%d", s.Len())
	}
}

// TestStore_CompleteAndPartDoNotOverwrite 锁定键包含 Part 位点：完整条目与部分条目
// （以及不同窗口的部分条目）是不同身份，互不覆盖（含 Flush 后的重新载入）。
func TestStore_CompleteAndPartDoNotOverwrite(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "state.json")
	s := mustOpen(t, p)
	whole := cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 10}
	part1 := cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 4, Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20}}
	part2 := cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 5, Part: &cache.Part{Window: 1, Off: 4 << 20, End: 9 << 20}}
	for _, e := range []cache.Entry{whole, part1, part2} {
		mustPut(t, s, e)
	}
	mustFlush(t, s)

	s2 := mustOpen(t, p)
	if s2.Len() != 3 {
		t.Fatalf("len=%d, want 3", s2.Len())
	}
	for _, want := range []cache.Entry{whole, part1, part2} {
		got := mustGet(t, s2, cache.EntryRef{Owner: want.Owner, Volume: want.Volume, Path: want.Path, Part: want.Part})
		if got.Size != want.Size {
			t.Fatalf("entry %+v size = %d, want %d", want, got.Size, want.Size)
		}
	}
}

// TestStore_UpdateAccessIsMemoryOnlyUntilFlush 锁定 UpdateAccess 仅改内存、Flush 后
// 才落盘（对应设计「accessAt 内存聚合、周期合并落盘」）。
func TestStore_UpdateAccessIsMemoryOnlyUntilFlush(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "state.json")
	s := mustOpen(t, p)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	mustPut(t, s, cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 1, State: cache.StateClean, AccessAt: 100})
	mustFlush(t, s)

	s.UpdateAccess(ref, 200)
	if got := mustGet(t, s, ref); got.AccessAt != 200 {
		t.Fatalf("in-memory accessAt = %d, want 200", got.AccessAt)
	}

	// 未 Flush 前重新打开仍读到旧值。
	if got := mustGet(t, mustOpen(t, p), ref); got.AccessAt != 100 {
		t.Fatalf("on-disk accessAt = %d, want 100 before flush", got.AccessAt)
	}

	mustFlush(t, s)
	if got := mustGet(t, mustOpen(t, p), ref); got.AccessAt != 200 {
		t.Fatalf("on-disk accessAt = %d, want 200 after flush", got.AccessAt)
	}
}

// TestStore_UpdateAccessMissingRefIsNoop 锁定更新不存在的条目不会凭空创建记录。
func TestStore_UpdateAccessMissingRefIsNoop(t *testing.T) {
	t.Parallel()
	s := mustOpen(t, filepath.Join(t.TempDir(), "state.json"))
	s.UpdateAccess(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}, 1)
	if s.Len() != 0 {
		t.Fatalf("len=%d, want 0", s.Len())
	}
}

// TestStore_Delete 锁定删除（内存 + Flush 后重新载入不复活）。
func TestStore_Delete(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "state.json")
	s := mustOpen(t, p)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	mustPut(t, s, cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 1, State: cache.StateClean})
	s.Delete(ref)
	if _, ok := s.Get(ref); ok {
		t.Fatal("entry should be deleted from memory")
	}
	if s.Len() != 0 {
		t.Fatalf("len=%d, want 0", s.Len())
	}
	mustFlush(t, s)
	if _, ok := mustOpen(t, p).Get(ref); ok {
		t.Fatal("entry resurrected after reopen")
	}
}

// TestStore_SnapshotReturnsIndependentCopies 锁定快照与 Get 不暴露内部 Part 指针
// （调用方改写不应污染状态库）。
func TestStore_SnapshotReturnsIndependentCopies(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "state.json")
	s := mustOpen(t, p)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a", Part: &cache.Part{Window: 2, Off: 8, End: 16}}
	mustPut(t, s, cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Part: &cache.Part{Window: 2, Off: 8, End: 16}, Size: 8, State: cache.StateUnverified})

	// 改写返回的 Part：状态库内部不应被污染。
	e := mustGet(t, s, ref)
	e.Part.End = 999
	if got := mustGet(t, s, ref); got.Part.End != 16 {
		t.Fatalf("stored Part mutated through returned copy: end=%d", got.Part.End)
	}

	snap := s.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("snapshot len=%d, want 1", len(snap))
	}
	snap[0].Part.Window = 7
	if got := mustGet(t, s, ref); got.Part.Window != 2 {
		t.Fatalf("snapshot leaked internal Part: window=%d", got.Part.Window)
	}
}

// TestStore_PutRejectsUnsafeRef 锁定 Put 校验条目身份（不安全路径不入库）。
func TestStore_PutRejectsUnsafeRef(t *testing.T) {
	t.Parallel()
	s := mustOpen(t, filepath.Join(t.TempDir(), "state.json"))
	for _, ref := range []cache.EntryRef{
		{Owner: "o", Volume: "v", Path: "../escape"},
		{Owner: "o", Volume: "v", Path: ""},
		{Owner: "", Volume: "v", Path: "o/user/a"},
	} {
		if err := s.Put(cache.Entry{Owner: ref.Owner, Volume: ref.Volume, Path: ref.Path, Part: ref.Part}); err == nil {
			t.Errorf("Put(%+v) should fail validation", ref)
		}
	}
	if s.Len() != 0 {
		t.Fatalf("len=%d, want 0", s.Len())
	}
}

// TestStore_FlushWritesAtomicFile 锁定 Flush 的落盘契约：清单（提交点）+ 分片 + awaiting_upload
// 侧文件均为同目录原子替换、0600，且不残留临时文件。
func TestStore_FlushWritesAtomicFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "state.json")
	s := mustOpen(t, p)
	mustPut(t, s, cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 1, State: cache.StateClean})
	mustFlush(t, s)

	for _, name := range []string{"state.json", "state.d/0.json", "state.awaiting_upload.json"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("flush 后缺少状态文件 %s: %v", name, err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("%s perm = %o, want 600", name, info.Mode().Perm())
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("flush 不应残留临时文件: %v", e.Name())
		}
	}
}

// TestStore_CorruptFileIsReplacedByFlush 锁定损坏快照以空库启动后，后续写入可正常
// 覆盖损坏文件（重建路径可用）。
func TestStore_CorruptFileIsReplacedByFlush(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(p, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := mustOpen(t, p)
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	mustPut(t, s, cache.Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 3, State: cache.StateUnverified})
	mustFlush(t, s)

	got := mustGet(t, mustOpen(t, p), ref)
	if got.Size != 3 || got.State != cache.StateUnverified {
		t.Fatalf("got %+v", got)
	}
}

// TestStore_FlushWithoutChangesDoesNotCreateFile 锁定无脏状态时 Flush 不落盘。
func TestStore_FlushWithoutChangesDoesNotCreateFile(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "state.json")
	mustFlush(t, mustOpen(t, p))
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("unchanged store should not write snapshot, stat err=%v", err)
	}
}

// TestStore_ConcurrentPutFlushKeepsNewestSnapshot 是多 goroutine 的 -race 用例：
// 每轮 Put 后立即 Flush，全部结束后**不再额外 Flush**，直接重新打开比对盘上快照——
// 用于命中「并发 Flush 乱序 rename 使旧快照覆盖新快照、dirty 被误清」的缺陷。
func TestStore_ConcurrentPutFlushKeepsNewestSnapshot(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "state.json")
	s := mustOpen(t, p)
	const workers, rounds = 12, 20
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := range rounds {
				path := "o/user/" + strconv.Itoa(w) + "-" + strconv.Itoa(i)
				ref := cache.EntryRef{Owner: "o", Volume: "v", Path: path}
				err := s.Put(cache.Entry{Owner: "o", Volume: "v", Path: path, Size: int64(w*rounds + i), State: cache.StateClean})
				if err != nil {
					t.Errorf("Put(%q): %v", path, err)
					return
				}
				if ferr := s.Flush(); ferr != nil {
					t.Errorf("Flush after Put(%q): %v", path, ferr)
					return
				}
				if _, ok := s.Get(ref); !ok {
					t.Errorf("Get(%q) after Put: missing", path)
					return
				}
				_ = s.Snapshot()
			}
		}(w)
	}
	wg.Wait()

	mem := s.Snapshot()
	if len(mem) != workers*rounds {
		t.Fatalf("memory len=%d, want %d", len(mem), workers*rounds)
	}
	disk := mustOpen(t, p) // 刻意不再 Flush：盘上快照必须已包含全部已完成的 Put
	if disk.Len() != len(mem) {
		t.Fatalf("disk len=%d, memory len=%d（并发 Flush 乱序丢失更新）", disk.Len(), len(mem))
	}
	for _, want := range mem {
		got, ok := disk.Get(cache.EntryRef{Owner: want.Owner, Volume: want.Volume, Path: want.Path})
		if !ok || got.Size != want.Size {
			t.Fatalf("disk snapshot stale: %s/%s/%s got=%+v ok=%v, want size=%d",
				want.Owner, want.Volume, want.Path, got, ok, want.Size)
		}
	}
}

// TestStore_LoadSkipsInvalidEntries 锁定载入时过滤非法身份（本地快照被篡改的纵深防御）。
func TestStore_LoadSkipsInvalidEntries(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "state.json")
	data := `{"version":1,"entries":[` +
		`{"Owner":"o","Volume":"v","Path":"o/user/a","Size":1,"State":"clean"},` +
		`{"Owner":"o","Volume":"v","Path":"../escape","Size":2,"State":"clean"},` +
		`{"Owner":"o","Volume":"v","Path":".sproxy-parts/o/user/a","Size":3,"State":"clean"}]}`
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	s := mustOpen(t, p)
	if s.Len() != 1 {
		t.Fatalf("len=%d, want 1 (invalid entries dropped)", s.Len())
	}
	if _, ok := s.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}); !ok {
		t.Fatal("valid entry missing")
	}
	if _, ok := s.Get(cache.EntryRef{Owner: "o", Volume: "v", Path: "../escape"}); ok {
		t.Fatal("invalid entry should be dropped")
	}
}

// TestStore_InvalidSnapshotFile 锁定结构合法但版本不符的快照也按损坏处理（空库）。
func TestStore_InvalidSnapshotFile(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(p, []byte(`{"version":99,"entries":[{"Owner":"o","Volume":"v","Path":"o/user/a"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := mustOpen(t, p); s.Len() != 0 {
		t.Fatalf("len=%d, want 0 for incompatible version", s.Len())
	}
}

// TestStore_LegacyV1SnapshotIsMigrated 锁定旧版单文件快照（version:1，条目直接内联）的
// 兼容读取：首次启动照常载入，随后 Flush 写出 v2 分片结构。
func TestStore_LegacyV1SnapshotIsMigrated(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "state.json")
	data := `{"version":1,"entries":[` +
		`{"Owner":"o","Volume":"v","Path":"o/user/a","Size":7,"State":"clean","Storage":0},` +
		`{"Owner":"o","Volume":"v","Path":"o/user/b","Size":8,"State":"awaiting_upload","Storage":0}]}`
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	s := mustOpen(t, p)
	if s.Len() != 2 {
		t.Fatalf("旧版快照必须完整载入：Len=%d, want 2", s.Len())
	}
	mustPut(t, s, cache.Entry{Owner: "o", Volume: "v", Path: "o/user/c", Size: 9, State: cache.StateClean})
	mustFlush(t, s)
	var man struct {
		Version int      `json:"version"`
		Shards  []string `json:"shards"`
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &man); err != nil {
		t.Fatalf("v2 清单解析: %v (body=%s)", err, raw)
	}
	if man.Version != 3 || len(man.Shards) != 1 ||
		man.Shards[0] != "state.d/0.json" {
		t.Fatalf("迁移后应写当前版本清单并含分片子目录：%+v", man)
	}
	if s2 := mustOpen(t, p); s2.Len() != 3 {
		t.Fatalf("迁移后重新载入：Len=%d, want 3", s2.Len())
	}
}

// TestStore_SideFileNameIsAwaitingUpload 锁定 awaiting_upload 侧文件的**文件名**。
//
// 侧文件保存「唯一本地副本」的完整键集（缺席项会被降为 unverified）。文件名不匹配 ⇒
// 启动时读不到 ⇒ 保守合并（把可 clean 的条目降级），虽不丢数据但会反复重核对。
// 2026-12-03 状态更名时同步改为 `<base>.awaiting_upload.json`，此条防止再漂移。
func TestStore_SideFileNameIsAwaitingUpload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := cache.OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	// 写一条 awaiting_upload 条目再落盘：侧文件只在存在「唯一副本」时才写（空集时跳过写入），
	// 这里正是要覆盖它的**文件名**，所以必须有内容。
	ref := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if perr := store.Put(cache.Entry{
		Owner: ref.Owner, Volume: ref.Volume, Path: ref.Path,
		Size: 1, State: cache.StateAwaitingUpload, AccessAt: 1,
	}); perr != nil {
		t.Fatalf("Put: %v", perr)
	}
	if ferr := store.Flush(); ferr != nil {
		t.Fatalf("Flush: %v", ferr)
	}
	names, rerr := os.ReadDir(dir)
	if rerr != nil {
		t.Fatalf("ReadDir: %v", rerr)
	}
	var found bool
	for _, n := range names {
		if n.Name() == "state.awaiting_upload.json" {
			found = true
		}
		if n.Name() == "state.localonly.json" {
			t.Fatalf("不得再产生旧侧文件名：%s", n.Name())
		}
	}
	if !found {
		var got []string
		for _, n := range names {
			got = append(got, n.Name())
		}
		t.Fatalf("缺少 state.awaiting_upload.json，目录内容：%v", got)
	}
}
