// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package checksum

// ops_contract_test.go 钉住 `pkg/checksum` 的**两套键空间契约**与**两个实现的等价性**
// （此前 `DeletePrefixInVolume` / `SetManyInVolume` / `DeleteInVolume` / `SplitVolumeKey` /
// `SnapshotLegacy` / `SetMany` / `Rename` / `DeletePrefix` / `GetAll` / `Len` 全为 0 覆盖）。
//
// 为什么必须钉：
//   1. **旧键（无卷）与卷维度键（`<vol>\x00<rel>`）并存**是迁移兼容设计 —— 旧键操作
//      （`DeletePrefix`/`Rename`）**不得**误伤卷维度键（反之亦然），否则「删目录」会
//      留下另一卷的陈旧 checksum（脏读 → 误判秒传）。
//   2. 同一接口有**两个实现**（本地 `ChecksumStore` / 集群 `StateBackedChecksumStore`），
//      漂移不会报错，只会让「本地正常 / 集群丢条目」。

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// ── 内存替身 StateStore（集群实现用） ────────────────────────────────────

type memState struct{ kv map[string][]byte }

func newMemState() *memState { return &memState{kv: map[string][]byte{}} }

func (m *memState) Get(_ context.Context, key string) ([]byte, error) {
	v, ok := m.kv[key]
	if !ok {
		return nil, state.ErrKeyNotFound
	}
	return v, nil
}

func (m *memState) Put(_ context.Context, key string, data []byte) error {
	m.kv[key] = append([]byte(nil), data...)
	return nil
}

func (m *memState) Delete(_ context.Context, key string) error {
	delete(m.kv, key)
	return nil
}

func (m *memState) List(_ context.Context, prefix string) ([]string, error) {
	var out []string
	for k := range m.kv {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			out = append(out, k)
		}
	}
	return out, nil
}

func (m *memState) CAS(_ context.Context, key string, old, new []byte) error {
	cur, ok := m.kv[key]
	if len(old) == 0 {
		if ok {
			return errors.New("exists")
		}
	} else if string(cur) != string(old) {
		return errors.New("conflict")
	}
	m.kv[key] = append([]byte(nil), new...)
	return nil
}

// newLocalStore 构造磁盘本地台账（Root 必须登记关闭，R60）。
func newLocalStore(t *testing.T) *ChecksumStore {
	t.Helper()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	cs := NewChecksumStore(root, "meta/checksums.json", slog.Default())
	t.Cleanup(func() {
		_ = cs.Close()
		_ = root.Close()
	})
	return cs
}

// newStateStore 构造集群（StateStore 支撑）台账。
func newStateStore(t *testing.T) *StateBackedChecksumStore {
	t.Helper()
	cs := NewStateBackedChecksumStore(newMemState(), "checksum/alice/all", nil, "", slog.Default())
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// storeIface 是两个实现共有的最小操作集（用接口表达，便于同一断言跑两边）。
type storeIface interface {
	SetInVolume(vol, rel, sum string)
	GetInVolume(vol, rel string) (string, bool)
	DeleteInVolume(vol, rel string)
	DeletePrefixInVolume(vol, prefix string)
	SetManyInVolume(vol string, entries map[string]string)
	RenamePrefixInVolume(vol, fromPrefix, toPrefix string)
	SnapshotInVolume(vol string) map[string]string
	Len() int
}

// TestSplitVolumeKey 锁定复合键拆分：含分隔符 ⇒ (vol, rel, true)；否则 (\"\", key, false)。
func TestSplitVolumeKey(t *testing.T) {
	t.Parallel()
	vol, rel, ok := SplitVolumeKey(volumeKey("v1", "user/a.bin"))
	if !ok || vol != "v1" || rel != "user/a.bin" {
		t.Fatalf("SplitVolumeKey = (%q,%q,%v)", vol, rel, ok)
	}
	if _, k, ok2 := SplitVolumeKey("user/a.bin"); ok2 || k != "user/a.bin" {
		t.Fatalf("旧键不应被当作卷维度键: k=%q ok=%v", k, ok2)
	}
}

// TestStore_VolumeKeyspaceContract 锁定卷维度键空间的两条不变式：
// ① 跨卷隔离（同 rel 不同卷互不可见）；
// ② 旧键操作（`DeletePrefix`）**不得**误伤卷维度键，反之卷键删除**不动旧键**（迁移兜底仍需可读）。
func TestStore_VolumeKeyspaceContract(t *testing.T) {
	t.Parallel()
	cs := newLocalStore(t)

	cs.SetInVolume("v1", "user/dir/a", "s1")
	cs.SetInVolume("v2", "user/dir/a", "s2")
	cs.Set("user/dir/a", "legacy")

	if got, ok := cs.GetInVolume("v1", "user/dir/a"); !ok || got != "s1" {
		t.Fatalf("v1 应读到 s1: %q %v", got, ok)
	}
	if got, ok := cs.GetInVolume("v2", "user/dir/a"); !ok || got != "s2" {
		t.Fatalf("v2 应读到 s2: %q %v", got, ok)
	}

	// 旧键前缀删除：只影响旧键（卷维度键前缀含 \x00，天然不匹配）。
	cs.DeletePrefix("user/dir")
	if _, ok := cs.GetInVolume("v1", "user/dir/a"); !ok {
		t.Fatal("旧键 DeletePrefix 不得误伤卷维度键")
	}
	if legacyGet(cs, "user/dir/a") != "" {
		t.Fatal("旧键应被 DeletePrefix 删除")
	}

	// 卷键删除：不动旧键（迁移期旧键仍供其它卷兜底）。
	cs.Set("user/dir/a", "legacy2")
	cs.DeleteInVolume("v1", "user/dir/a")
	// 注意：`GetInVolume` miss 时**回退旧键**（迁移兼容）⇒ 必须用快照判断卷键是否真被删。
	if _, ok := cs.SnapshotInVolume("v1")["user/dir/a"]; ok {
		t.Fatal("v1 卷键应已删除（快照口径）")
	}
	// 旧键兜底仍可读（这正是「不动旧键」的目的）。
	if got, ok := cs.GetInVolume("v1", "user/dir/a"); !ok || got != "legacy2" {
		t.Fatalf("删除卷键后应回退旧键: %q %v", got, ok)
	}
	if legacyGet(cs, "user/dir/a") != "legacy2" {
		t.Fatal("DeleteInVolume 不得删除旧键（迁移兜底依赖它）")
	}
}

// TestStore_DeletePrefixInVolumeScoped 锁定子树清理**限定在目标卷内**。
func TestStore_DeletePrefixInVolumeScoped(t *testing.T) {
	t.Parallel()
	cs := newLocalStore(t)
	cs.SetInVolume("v1", "user/dir/a", "1")
	cs.SetInVolume("v1", "user/dir/sub/b", "2")
	cs.SetInVolume("v1", "user/keep/c", "3")
	cs.SetInVolume("v2", "user/dir/a", "4")

	cs.DeletePrefixInVolume("v1", "user/dir")
	if _, ok := cs.GetInVolume("v1", "user/dir/a"); ok {
		t.Fatal("v1 user/dir/a 应被清理")
	}
	if _, ok := cs.GetInVolume("v1", "user/dir/sub/b"); ok {
		t.Fatal("v1 子路径应被清理")
	}
	if _, ok := cs.GetInVolume("v1", "user/keep/c"); !ok {
		t.Fatal("非目标前缀不得被清理")
	}
	if _, ok := cs.GetInVolume("v2", "user/dir/a"); !ok {
		t.Fatal("其它卷不得被清理（跨卷误删 = 丢台账）")
	}
}

// TestStore_SetManyInVolumeAndSnapshots 锁定批量写 + 两种快照的口径差异：
// `SnapshotInVolume` 只含该卷；`SnapshotLegacy` **过滤掉**卷维度键。
func TestStore_SetManyInVolumeAndSnapshots(t *testing.T) {
	t.Parallel()
	cs := newLocalStore(t)
	cs.SetManyInVolume("v1", map[string]string{"user/a": "1", "user/b": "2"})
	cs.SetManyInVolume("v2", map[string]string{"user/c": "3"})
	cs.SetManyInVolume("v1", nil) // 空 map 必须是无操作
	cs.Set("legacy.txt", "L")

	if got := cs.SnapshotInVolume("v1"); len(got) != 2 || got["user/a"] != "1" {
		t.Fatalf("SnapshotInVolume(v1) = %v", got)
	}
	legacy := cs.SnapshotLegacy()
	if len(legacy) != 1 || legacy["legacy.txt"] != "L" {
		t.Fatalf("SnapshotLegacy 必须过滤卷维度键，got %v", legacy)
	}
}

// TestStore_RenamePrefixInVolumeScoped 锁定卷内子树改名：源前缀整体搬到目标前缀，其它卷不动。
func TestStore_RenamePrefixInVolumeScoped(t *testing.T) {
	t.Parallel()
	cs := newLocalStore(t)
	cs.SetInVolume("v1", "user/old/a", "1")
	cs.SetInVolume("v1", "user/old/sub/b", "2")
	cs.SetInVolume("v2", "user/old/a", "3")

	cs.RenamePrefixInVolume("v1", "user/old", "user/new")
	if _, ok := cs.GetInVolume("v1", "user/old/a"); ok {
		t.Fatal("源前缀应已迁移")
	}
	if got, ok := cs.GetInVolume("v1", "user/new/a"); !ok || got != "1" {
		t.Fatalf("目标前缀应可读: %q %v", got, ok)
	}
	if got, ok := cs.GetInVolume("v1", "user/new/sub/b"); !ok || got != "2" {
		t.Fatalf("子树应整体迁移: %q %v", got, ok)
	}
	if _, ok := cs.GetInVolume("v2", "user/old/a"); !ok {
		t.Fatal("其它卷不得被迁移")
	}
}

// TestStore_LegacyOpsContract 锁定旧键 API 的基本语义（SetMany/Rename/DeletePrefix/GetAll/Len）。
func TestStore_LegacyOpsContract(t *testing.T) {
	t.Parallel()
	cs := newLocalStore(t)
	cs.SetMany(map[string]string{"a": "1", "b": "2"})
	cs.SetMany(nil) // 无操作
	if cs.Len() != 2 {
		t.Fatalf("Len = %d want 2", cs.Len())
	}
	cs.Rename("a", "c")
	if legacyGet(cs, "a") != "" || legacyGet(cs, "c") != "1" {
		t.Fatalf("Rename 后 a=%q c=%q", legacyGet(cs, "a"), legacyGet(cs, "c"))
	}
	cs.Rename("missing", "x") // from 不存在 ⇒ 跳过（不 panic）
	if legacyGet(cs, "x") != "" {
		t.Fatal("from 不存在时不得凭空造目标键")
	}
	all := cs.GetAll()
	if len(all) != 2 || all["c"] != "1" {
		t.Fatalf("GetAll = %v", all)
	}
	cs.Delete("c")
	if cs.Len() != 1 {
		t.Fatalf("Delete 后 Len = %d want 1", cs.Len())
	}
}

// TestStoreImplementations_VolumeOpsParity 锁定**两个实现**在卷维度操作上逐项等价
// （本地 / 集群漂移不会报错，只会让集群丢条目或误删）。
func TestStoreImplementations_VolumeOpsParity(t *testing.T) {
	t.Parallel()
	local := newLocalStore(t)
	backed := newStateStore(t)

	ops := []struct {
		name string
		run  func(s storeIface)
	}{
		{"SetManyInVolume", func(s storeIface) { s.SetManyInVolume("v1", map[string]string{"user/a": "1", "user/b": "2"}) }},
		{"SetInVolume", func(s storeIface) { s.SetInVolume("v1", "user/c", "3") }},
		{"SetInVolume(other vol)", func(s storeIface) { s.SetInVolume("v2", "user/a", "9") }},
		{"DeleteInVolume", func(s storeIface) { s.DeleteInVolume("v1", "user/b") }},
		{"RenamePrefixInVolume", func(s storeIface) { s.RenamePrefixInVolume("v1", "user/a", "user/z") }},
		// **子树**：前缀删除必须连带子路径（只删精确键的实现在此暴露）。
		{"SetInVolume(subtree)", func(s storeIface) { s.SetInVolume("v1", "user/z/child/grand", "4") }},
		{"DeletePrefixInVolume", func(s storeIface) { s.DeletePrefixInVolume("v1", "user/z") }},
	}
	for _, op := range ops {
		op.run(local)
		op.run(backed)
	}

	assertSameSnapshot(t, "SnapshotInVolume(v1)", local.SnapshotInVolume("v1"), backed.SnapshotInVolume("v1"))
	assertSameSnapshot(t, "SnapshotInVolume(v2)", local.SnapshotInVolume("v2"), backed.SnapshotInVolume("v2"))
	if local.Len() != backed.Len() {
		t.Fatalf("Len 漂移: local=%d backed=%d", local.Len(), backed.Len())
	}
	if v, ok := backed.GetInVolume("v2", "user/a"); !ok || v != "9" {
		t.Fatalf("另一卷条目应保留: %q %v", v, ok)
	}
}

// legacyGet 读旧键（Get 的薄封装，仅为可读性）。
func legacyGet(cs *ChecksumStore, key string) string {
	v, _ := cs.Get(key)
	return v
}

// assertSameSnapshot 比较两个快照（key→value 全等）。
func assertSameSnapshot(t *testing.T, label string, a, b map[string]string) {
	t.Helper()
	if len(a) != len(b) {
		t.Fatalf("%s 条目数漂移: local=%v backed=%v", label, a, b)
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			t.Fatalf("%s 键 %q 漂移: local=%q backed=%q", label, k, v, bv)
		}
	}
}
