// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// state_cleanup_internal_test.go 锁定状态文件清理的两条路径（第 3 轮 Important）：
//
//   - cleanStateTemps 同时扫描状态库目录与**分片子目录** `<base>.d/`（分片临时文件落在
//     后者），且只命中本池前缀；
//   - 旧版平铺分片（v2 `<base>.s<N>.json`）在升级后首次成功落盘时一次性回收。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestCleanStateTemps_ScansShardDirAndOnlyOwnPrefix 锁定分片子目录的临时残留也会被清理，
// 且不误删同目录其它池/其它用途的 .tmp。
func TestCleanStateTemps_ScansShardDirAndOnlyOwnPrefix(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "pool.json")
	shardDir := filepath.Join(dir, "pool"+shardDirSuffix)
	if err := os.MkdirAll(shardDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	prefix := stateTempPrefix(statePath)
	own := []string{
		filepath.Join(dir, prefix+"manifest"+stateTempSuffix),
		filepath.Join(shardDir, prefix+"shard"+stateTempSuffix),
	}
	foreign := []string{
		filepath.Join(dir, ".cache-state-other-abc"+stateTempSuffix),
		filepath.Join(shardDir, ".cache-state-other-abc"+stateTempSuffix),
		filepath.Join(dir, "keep.txt"),
	}
	for _, p := range append(append([]string{}, own...), foreign...) {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile(%s): %v", p, err)
		}
	}
	removed, err := cleanStateTemps(statePath)
	if err != nil {
		t.Fatalf("cleanStateTemps: %v", err)
	}
	if removed != len(own) {
		t.Fatalf("removed=%d, want %d（根目录 + 分片子目录各 1）", removed, len(own))
	}
	for _, p := range own {
		if _, serr := os.Stat(p); !os.IsNotExist(serr) {
			t.Fatalf("本池临时文件未被清理：%s (%v)", p, serr)
		}
	}
	for _, p := range foreign {
		if _, serr := os.Stat(p); serr != nil {
			t.Fatalf("不得误删非本池文件 %s: %v", p, serr)
		}
	}
}

// TestStore_LegacyFlatShardsRemovedAfterFirstFlush 锁定 v2 平铺分片在升级后首次落盘时被回收，
// 不永久占用状态目录（旧布局可能数十~上百 MiB）。
func TestStore_LegacyFlatShardsRemovedAfterFirstFlush(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "p.json")
	legacy := filepath.Join(dir, "p.s0.json")
	if err := os.WriteFile(legacy, []byte(`{"version":2,"entries":[]}`), 0o600); err != nil {
		t.Fatalf("写旧分片: %v", err)
	}
	// 旧平铺清单（v2）：升级时按不兼容处理，但分片名会被记录用于一次性回收。
	if err := os.WriteFile(path, []byte(`{"version":2,"gen":1,"shards":["p.s0.json"]}`), 0o600); err != nil {
		t.Fatalf("写旧清单: %v", err)
	}
	s := openStoreForTest(t, path)
	if err := s.Put(Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 1,
		State: StateClean, Storage: 0}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	flushStoreForTest(t, s)
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("旧平铺分片必须在首次落盘后回收：stat err=%v", err)
	}
	// 新旧布局混存时重新载入仍正常。
	if got := openStoreForTest(t, path).Len(); got != 1 {
		t.Fatalf("升级后 Reopen Len=%d, want 1", got)
	}
}

// TestStore_LegacyShardRemovalKeepsSiblingPoolManifest 锁定回收只删**内容是 v2 分片**的
// 同名文件：池名允许 `.`，兄弟池 `p.s0` 的主清单 `p.s0.json` 与本池 `p` 的 v2 分片 0 同名，
// 本池升级 Flush 时不得删掉它。
func TestStore_LegacyShardRemovalKeepsSiblingPoolManifest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "p.json")
	sibling := filepath.Join(dir, "p.s0.json")
	// 兄弟池 p.s0 的合法 v3 主清单（与 p 的 v2 分片 0 同名）。
	siblingBody, err := json.Marshal(stateManifest{Version: stateSnapshotVersion, Gen: 4,
		LocalsComplete: true, Shards: []string{"p.s0.d/0.json"}})
	if err != nil {
		t.Fatalf("marshal sibling manifest: %v", err)
	}
	if werr := os.WriteFile(sibling, siblingBody, 0o600); werr != nil {
		t.Fatalf("写兄弟池清单: %v", werr)
	}
	// 本池 p 的旧 v2 平铺清单，点名 p.s0.json（真实 v2 布局下该名就是自己的分片 0）。
	if werr := os.WriteFile(path, []byte(`{"version":2,"gen":1,"shards":["p.s0.json"]}`), 0o600); werr != nil {
		t.Fatalf("写旧清单: %v", werr)
	}
	s := openStoreForTest(t, path)
	if err := s.Put(Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 1,
		State: StateClean, Storage: 0}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	flushStoreForTest(t, s)

	if _, serr := os.Stat(sibling); serr != nil {
		t.Fatalf("兄弟池 p.s0 的 v3 主清单不得被本池升级回收：%v", serr)
	}
	if got := openStoreForTest(t, sibling).Len(); got != 0 {
		t.Fatalf("兄弟池清单必须仍可解析（空库也应是 0 条）：Len=%d", got)
	}
}

// TestStore_LegacyCleanupKeepsTruncatedManifest 锁定「读取/解码失败 ⇒ 不删」：v2 清单若在
// `shards` 字段前被截断，会呈现 `version==2 && 未见 shards`，但解码错误必须阻止删除
// （否则就是「读取失败仍删」）。
func TestStore_LegacyCleanupKeepsTruncatedManifest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "p.json")
	victim := filepath.Join(dir, "p.s0.json")
	if err := os.WriteFile(victim, []byte(`{"version":2,"gen":1`), 0o600); err != nil {
		t.Fatalf("写截断清单: %v", err)
	}
	if werr := os.WriteFile(path, []byte(`{"version":2,"gen":1,"shards":["p.s0.json"]}`), 0o600); werr != nil {
		t.Fatalf("写旧清单: %v", werr)
	}
	s := openStoreForTest(t, path)
	if err := s.Put(Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 1,
		State: StateClean, Storage: 0}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	flushStoreForTest(t, s)
	if _, serr := os.Stat(victim); serr != nil {
		t.Fatalf("解码失败的 v2 清单不得被当成旧分片删除：%v", serr)
	}
}
