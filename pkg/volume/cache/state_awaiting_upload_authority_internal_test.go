// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// state_awaiting_upload_authority_internal_test.go 锁定 awaiting_upload 的**权威来源判定**（安全审查
// 第二轮 MEDIUM-1/2）：
//
//   - 清单健康 + 声明 locals_complete + 侧文件健康且**同代** ⇒ 侧文件是完整键集，
//     缺席 = 非 awaiting_upload（降为 unverified，绝不静默判 clean）；
//   - 任何其它组合（清单损坏/版本不符、代数不同、侧文件损坏）⇒ **保守合并**：出现即
//     awaiting_upload，绝不丢弃非空侧文件。
//
// 覆盖的顺序都是崩溃真能产生的（写序 awaiting_upload → 分片 → 清单）：
//   - side=new, shards=old（清单仍是旧代）；
//   - side=old, shards=new（不可能的自然崩溃，但外部拷贝可达）。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// writeSnapshotParts 按给定代数直接写清单/分片/侧文件（绕过 Store，构造指定崩溃组合）。
func writeSnapshotParts(t *testing.T, dir, pool string, manGen, shardGen, sideGen uint64,
	complete bool, shard, side []Entry) string {
	t.Helper()
	if shard == nil {
		shard = []Entry{}
	}
	if side == nil {
		side = []Entry{}
	}
	if err := os.MkdirAll(filepath.Join(dir, pool+shardDirSuffix), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	shardName := pool + shardDirSuffix + "/0.json"
	shardData, err := json.Marshal(snapshotFile{Version: stateSnapshotVersion, Gen: shardGen, Entries: shard})
	if err != nil {
		t.Fatalf("marshal shard: %v", err)
	}
	if werr := os.WriteFile(filepath.Join(dir, shardName), shardData, 0o600); werr != nil {
		t.Fatalf("写分片: %v", werr)
	}
	sideData, err := json.Marshal(snapshotFile{Version: stateSnapshotVersion, Gen: sideGen,
		LocalsComplete: complete, Entries: side})
	if err != nil {
		t.Fatalf("marshal side: %v", err)
	}
	if werr := os.WriteFile(filepath.Join(dir, pool+".awaiting_upload.json"), sideData, 0o600); werr != nil {
		t.Fatalf("写侧文件: %v", werr)
	}
	man, err := json.Marshal(stateManifest{Version: stateSnapshotVersion, Gen: manGen,
		LocalsComplete: complete, Shards: []string{shardName}})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	path := filepath.Join(dir, pool+".json")
	if werr := os.WriteFile(path, man, 0o600); werr != nil {
		t.Fatalf("写清单: %v", werr)
	}
	return path
}

// TestAwaitingUpload_SideNewerThanShardsIsRestored 覆盖可达顺序 side=new / shards=old：
// 侧文件（更保护）必须生效，绝不因「侧文件缺席」把条目判成 clean。
func TestAwaitingUpload_SideNewerThanShardsIsRestored(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clean := Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 4, State: StateClean, Storage: 0}
	local := Entry{Owner: "o", Volume: "v", Path: "o/user/b", Size: 4,
		State: StateAwaitingUpload, Storage: 0, LocalHash: "deadbeef", RemoteExisted: true}
	path := writeSnapshotParts(t, dir, "p", 2, 2, 3, true, []Entry{clean}, []Entry{local})

	got, ok := openStoreForTest(t, path).Get(local.Ref())
	if !ok || got.State != StateAwaitingUpload || got.LocalHash != "deadbeef" {
		t.Fatalf("更新的 awaiting_upload 侧文件必须生效：%+v ok=%v", got, ok)
	}
}

// TestAwaitingUpload_RollbackSideDowngradesToUnverified 覆盖 side=old / 清单=new（回滚方向）：
// 侧文件落后于已提交分片 ⇒ 合并后**降为 unverified**（保留数据、不可上传、待核对重判），
// 绝不把已转 clean 的条目复活为可上传的 awaiting_upload。
func TestAwaitingUpload_RollbackSideDowngradesToUnverified(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clean := Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 4, State: StateClean, Storage: 0}
	local := Entry{Owner: "o", Volume: "v", Path: "o/user/b", Size: 4,
		State: StateAwaitingUpload, Storage: 0, LocalHash: "deadbeef"}
	path := writeSnapshotParts(t, dir, "p", 5, 5, 4, true, []Entry{clean}, []Entry{local})

	got, ok := openStoreForTest(t, path).Get(local.Ref())
	if !ok {
		t.Fatal("回滚侧文件涉及的数据必须保留（不得直接忽略）")
	}
	if got.State != StateUnverified {
		t.Fatalf("回滚方向必须降为 unverified（不得复活为 awaiting_upload）：state=%q", got.State)
	}
}

// TestAwaitingUpload_CorruptManifestKeepsSide 覆盖清单损坏：代数不可信 ⇒ 保守合并，awaiting_upload 保住。
func TestAwaitingUpload_CorruptManifestKeepsSide(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	local := Entry{Owner: "o", Volume: "v", Path: "o/user/b", Size: 4,
		State: StateAwaitingUpload, Storage: 0, LocalHash: "deadbeef"}
	path := writeSnapshotParts(t, dir, "p", 1, 1, 1, true, nil, []Entry{local})
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok := openStoreForTest(t, path).Get(local.Ref())
	if !ok || got.State != StateAwaitingUpload {
		t.Fatalf("清单损坏时必须保守合并侧文件（丢唯一副本是安全事故）：%+v ok=%v", got, ok)
	}
}

// TestAwaitingUpload_SameGenCompleteSideDecides 覆盖健康且同代：侧文件是完整键集 ⇒ 缺席的
// awaiting_upload 降为 unverified（不是 clean），由核对/补传重新判定。
func TestAwaitingUpload_SameGenCompleteSideDecides(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// 分片里记录 b 仍是 awaiting_upload，但同代完整侧文件不含 b ⇒ b 已不再是 awaiting_upload。
	stale := Entry{Owner: "o", Volume: "v", Path: "o/user/b", Size: 4, State: StateAwaitingUpload, Storage: 0}
	path := writeSnapshotParts(t, dir, "p", 7, 7, 7, true, []Entry{stale}, nil)

	got, ok := openStoreForTest(t, path).Get(stale.Ref())
	if !ok {
		t.Fatal("条目必须仍在")
	}
	if got.State != StateUnverified {
		t.Fatalf("同代完整侧文件缺席 ⇒ 降 unverified（不得静默 clean，也不得保留 awaiting_upload）：state=%q", got.State)
	}
}

// TestAwaitingUpload_IncompleteSideFallsBackToMerge 覆盖侧文件未声明完整（非完整键集）：
// 即使同代也必须保守合并，不得按「缺席 = 非 awaiting_upload」处理。
func TestAwaitingUpload_IncompleteSideFallsBackToMerge(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	shardEntry := Entry{Owner: "o", Volume: "v", Path: "o/user/b", Size: 4, State: StateAwaitingUpload, Storage: 0}
	path := writeSnapshotParts(t, dir, "p", 9, 9, 9, false, []Entry{shardEntry}, nil)

	got, ok := openStoreForTest(t, path).Get(shardEntry.Ref())
	if !ok || got.State != StateAwaitingUpload {
		t.Fatalf("非完整侧文件必须保守合并（不得降级）：%+v ok=%v", got, ok)
	}
}

// TestAwaitingUpload_LegacyV1SnapshotKeepsSide 覆盖旧版单文件快照：清单不健康（版本不符）⇒
// 保守合并侧文件；awaiting_upload 不因「清单代数缺失」被当成陈旧丢弃。
func TestAwaitingUpload_LegacyV1SnapshotKeepsSide(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	local := Entry{Owner: "o", Volume: "v", Path: "o/user/b", Size: 4,
		State: StateAwaitingUpload, Storage: 0, LocalHash: "deadbeef"}
	path := filepath.Join(dir, "p.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"entries":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sideData, err := json.Marshal(snapshotFile{Version: stateSnapshotVersion, Gen: 3,
		LocalsComplete: true, Entries: []Entry{local}})
	if err != nil {
		t.Fatalf("marshal side: %v", err)
	}
	if werr := os.WriteFile(filepath.Join(dir, "p.awaiting_upload.json"), sideData, 0o600); werr != nil {
		t.Fatalf("写侧文件: %v", werr)
	}
	got, ok := openStoreForTest(t, path).Get(local.Ref())
	if !ok || got.State != StateAwaitingUpload {
		t.Fatalf("旧版清单不得导致侧文件被丢弃：%+v ok=%v", got, ok)
	}
}

// TestAwaitingUpload_SelfFlagFalseIsNotAuthoritative 覆盖「清单声明完整、侧文件自身未声明完整」：
// 完整性必须以侧文件自身声明为准，否则同代侧文件会误按「缺席 = 非 awaiting_upload」把分片里的
// 记录降级。
func TestAwaitingUpload_SelfFlagFalseIsNotAuthoritative(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	shardEntry := Entry{Owner: "o", Volume: "v", Path: "o/user/b", Size: 4,
		State: StateAwaitingUpload, Storage: 0, LocalHash: "deadbeef"}
	path := writeSnapshotParts(t, dir, "p", 6, 6, 6, false, []Entry{shardEntry}, nil)
	// 清单声称完整（覆盖 helper 的 false）。
	man, err := json.Marshal(stateManifest{Version: stateSnapshotVersion, Gen: 6,
		LocalsComplete: true, Shards: []string{"p" + shardDirSuffix + "/0.json"}})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if werr := os.WriteFile(path, man, 0o600); werr != nil {
		t.Fatalf("写清单: %v", werr)
	}

	got, ok := openStoreForTest(t, path).Get(shardEntry.Ref())
	if !ok || got.State != StateAwaitingUpload {
		t.Fatalf("侧文件自身未声明完整时不得按缺席降级：%+v ok=%v", got, ok)
	}
}

// TestStore_TruncatedShardBeforeVersionKeepsPrefix 覆盖分片在 version 字段之前被截断：
// 解码失败但已解出的条目必须保留（不得因版本读不到而整片丢弃）。
func TestStore_TruncatedShardBeforeVersionKeepsPrefix(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "p.json")
	if err := os.MkdirAll(filepath.Join(dir, "p"+shardDirSuffix), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	body := `{"entries":[` +
		`{"Owner":"o","Volume":"v","Path":"o/user/a","Size":1,"State":"clean","Storage":0},` +
		`{"Owner":"o","Volume":"v","Path":"o/user/b","Size":2,"State":"clean","Storage":0}`
	if err := os.WriteFile(filepath.Join(dir, "p"+shardDirSuffix, "0.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	man, err := json.Marshal(stateManifest{Version: stateSnapshotVersion, Gen: 1,
		Shards: []string{"p" + shardDirSuffix + "/0.json"}})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if werr := os.WriteFile(path, man, 0o600); werr != nil {
		t.Fatalf("写清单: %v", werr)
	}
	if got := openStoreForTest(t, path).Len(); got != 2 {
		t.Fatalf("分片截断前的可解前缀必须保留：Len=%d, want 2", got)
	}
}
