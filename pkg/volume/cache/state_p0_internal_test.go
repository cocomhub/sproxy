// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// state_p0_internal_test.go 锁定 P0-1：状态库不再因体积/条数上限整库丢弃。
//
// 历史事故：`maxSnapshotBytes=64MiB` + 超大即返回空库 ⇒ 40 万条目（约 78 MiB）重启后
// Len=0 ⇒ awaiting_upload 被重建登记为 unverified+Rebuilt ⇒ 幽灵保护永久拒绝补传。
// 修复后的三条不变量：
//  1. 流式解码：超大文件、半截 JSON 都**保留已解出的条目**；
//  2. awaiting_upload 独立 side 文件：主库损坏时仍能完整恢复；
//  3. 主快照按盘分片：单文件规模与全池无关。

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// writeStreamedShard 把 n 条 clean 条目（盘 0，路径前缀 padding 字节）流式写入 path，
// 返回写出的字节数。刻意不经 Store，用于构造「超过旧 64 MiB 上限」的分片文件。
func writeStreamedShard(t *testing.T, path string, n, padding int) int64 {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create(%s): %v", path, err)
	}
	defer func() { _ = f.Close() }()
	w := bufio.NewWriterSize(f, 1<<20)
	var written int64
	write := func(s string) {
		m, werr := w.WriteString(s)
		if werr != nil {
			t.Fatalf("write: %v", werr)
		}
		written += int64(m)
	}
	// 分成两个路径段：单段上限 255 字节（storage.ValidSegmentName），不能用一个超长段。
	pad := make([]byte, padding/2)
	for i := range pad {
		pad[i] = 'p'
	}
	write(`{"version":3,"entries":[`)
	for i := range n {
		if i > 0 {
			write(",")
		}
		e := Entry{
			Owner: "o", Volume: "v",
			Path:    "o/user/" + string(pad) + "/" + string(pad) + "-" + strconv.Itoa(i),
			Size:    1,
			State:   StateClean,
			Storage: 0,
		}
		b, merr := json.Marshal(e)
		if merr != nil {
			t.Fatalf("marshal: %v", merr)
		}
		write(string(b))
	}
	write(`]}`)
	if ferr := w.Flush(); ferr != nil {
		t.Fatalf("flush: %v", ferr)
	}
	return written
}

// TestStore_LoadsFileAboveLegacyByteLimit 锁定「体积上限已移除」：>64 MiB 的状态分片
// 照常载入全部条目（旧实现会整库丢弃）。
func TestStore_LoadsFileAboveLegacyByteLimit(t *testing.T) {
	// 该用例要真实写出 ~70 MiB 文件，属于 IO 密集的回归证据；串行执行避免并行放大磁盘抖动。
	// sproxy:serial: 需要真实写出超过 64 MiB 的状态文件以复现旧上限，占用较大磁盘带宽
	dir := t.TempDir()
	const entries = 150_000
	shard := "state.d/0.json"
	if err := os.MkdirAll(filepath.Join(dir, "state.d"), 0o700); err != nil {
		t.Fatalf("MkdirAll(shard dir): %v", err)
	}
	written := writeStreamedShard(t, filepath.Join(dir, shard), entries, 380)
	if written <= 64<<20 {
		t.Fatalf("前置：测试分片必须超过旧上限 64 MiB，实际 %d 字节", written)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"),
		[]byte(`{"version":3,"locals_complete":true,"shards":["`+shard+`"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if got := s.Len(); got != entries {
		t.Fatalf("超 64 MiB 的状态分片必须完整载入：Len=%d, want %d", got, entries)
	}
}

// TestStore_KeepsDecodedEntriesOnTruncatedJSON 锁定「JSON 中途损坏保留已解出条目」：
// 只丢掉损坏点之后的条目，绝不整库清空。
func TestStore_KeepsDecodedEntriesOnTruncatedJSON(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	body := `{"version":3,"entries":[` +
		`{"Owner":"o","Volume":"v","Path":"o/user/a","Size":1,"State":"clean","Storage":0},` +
		`{"Owner":"o","Volume":"v","Path":"o/user/b","Size":2,"State":"clean","Storage":0},` +
		`{"Owner":"o","Volume":"v","Path":"o/user/c"` // 半截条目
	if err := os.MkdirAll(filepath.Join(dir, "state.d"), 0o700); err != nil {
		t.Fatalf("MkdirAll(shard dir): %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.d", "0.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"version":3,"locals_complete":true,"shards":["state.d/0.json"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if got := s.Len(); got != 2 {
		t.Fatalf("损坏点之前的条目必须保留：Len=%d, want 2", got)
	}
}

// TestDecodeEntryFile_EntryLimitKeepsPartial 锁定条数上限：达到上限后停止读取并置
// truncated，已解出的条目完整保留（不是整库丢弃）。
func TestDecodeEntryFile_EntryLimitKeepsPartial(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.json")
	body := `{"version":3,"shards":[],"entries":[` +
		`{"Owner":"o","Volume":"v","Path":"o/user/a","Size":1,"State":"clean","Storage":0},` +
		`{"Owner":"o","Volume":"v","Path":"o/user/b","Size":2,"State":"clean","Storage":0},` +
		`{"Owner":"o","Volume":"v","Path":"o/user/c","Size":3,"State":"clean","Storage":0}]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	data, derr := decodeEntryFile(f, 2)
	if derr != nil {
		t.Fatalf("decodeEntryFile: %v", derr)
	}
	if len(data.entries) != 2 || !data.truncated {
		t.Fatalf("条数上限命中时必须保留已解出条目：len=%d truncated=%v", len(data.entries), data.truncated)
	}
}

// TestStore_AwaitingUploadSideFileSurvivesCorruptMain 锁定「主库损坏、awaiting_upload 完好」时
// awaiting_upload 完整恢复（无论主库多大/损坏，唯一本地副本的补传依据永不丢失）。
func TestStore_AwaitingUploadSideFileSurvivesCorruptMain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	s := openStoreForTest(t, path)
	clean := Entry{Owner: "o", Volume: "v", Path: "o/user/clean", Size: 4, State: StateClean}
	local := Entry{Owner: "o", Volume: "v", Path: "o/user/local", Size: 5,
		State: StateAwaitingUpload, LocalHash: "abc123", RemoteExisted: true}
	if err := s.Put(clean); err != nil {
		t.Fatalf("Put(clean): %v", err)
	}
	if err := s.Put(local); err != nil {
		t.Fatalf("Put(local): %v", err)
	}
	flushStoreForTest(t, s)

	// 破坏主清单与分片（模拟截断/写坏），awaiting_upload 侧文件保持完好。
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.d", "0.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	s2 := openStoreForTest(t, path)
	got, ok := s2.Get(local.Ref())
	if !ok || got.State != StateAwaitingUpload || got.LocalHash != "abc123" || !got.RemoteExisted {
		t.Fatalf("主库损坏后 awaiting_upload 必须完整恢复：%+v ok=%v", got, ok)
	}
	if s2.Len() != 1 {
		t.Fatalf("只应恢复 awaiting_upload 侧文件条目：Len=%d", s2.Len())
	}
}

// TestStore_FlushShardsByStorage 锁定主快照按盘分片：每块盘一个 `<pool>.s<N>.json`，
// 清单列出全部分片，各自只含本盘条目。
func TestStore_FlushShardsByStorage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	s := openStoreForTest(t, path)
	for _, e := range []Entry{
		{Owner: "o", Volume: "v", Path: "o/user/a", Size: 1, State: StateClean, Storage: 0},
		{Owner: "o", Volume: "v", Path: "o/user/b", Size: 2, State: StateClean, Storage: 1},
		{Owner: "o", Volume: "v", Path: "o/user/c", Size: 3, State: StateClean, Storage: 1},
	} {
		if err := s.Put(e); err != nil {
			t.Fatalf("Put(%s): %v", e.Path, err)
		}
	}
	flushStoreForTest(t, s)

	var man stateManifest
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &man); err != nil {
		t.Fatalf("清单解析: %v (body=%s)", err, raw)
	}
	if man.Version != stateSnapshotVersion || len(man.Shards) != 2 {
		t.Fatalf("清单 = %+v, want version=%d 且 2 个分片", man, stateSnapshotVersion)
	}
	counts := map[int]int{}
	for _, name := range man.Shards {
		b, rerr := os.ReadFile(filepath.Join(dir, name))
		if rerr != nil {
			t.Fatalf("分片 %s 缺失: %v", name, rerr)
		}
		var snap snapshotFile
		if jerr := json.Unmarshal(b, &snap); jerr != nil {
			t.Fatalf("分片 %s 解析: %v", name, jerr)
		}
		for _, e := range snap.Entries {
			counts[e.Storage]++
		}
	}
	if counts[0] != 1 || counts[1] != 2 {
		t.Fatalf("分片内容按盘切分错误：%v", counts)
	}
	// 重新打开合并分片后条目完整。
	if got := openStoreForTest(t, path).Len(); got != 3 {
		t.Fatalf("重新载入合并分片：Len=%d, want 3", got)
	}
}

// openStoreForTest 打开本包内部测试用的状态库（失败即终止）。
func openStoreForTest(t *testing.T, path string) *Store {
	t.Helper()
	s, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore(%q): %v", path, err)
	}
	return s
}

// flushStoreForTest 落盘状态库（失败即终止）。
func flushStoreForTest(t *testing.T, s *Store) {
	t.Helper()
	if err := s.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
}
