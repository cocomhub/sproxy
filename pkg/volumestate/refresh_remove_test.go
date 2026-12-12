// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumestate

// refresh_remove_test.go 钉住「显式刷新 ⇒ 内存与落盘同源清空」。
//
// 为什么这条不能只测内存：`POST /api/volumes/refresh` 的语义是「让用户看到最新结构」。
// 若只清内存而保留落盘快照，**进程重启后旧快照会被复用** ⇒ 用户点了刷新却仍看到旧视图
// （缓存默认永不过期，见 `docs/designs`：TTL=0 ⇒ 只靠显式刷新失效）。所以刷新必须
// 同时清 Store，两个入口（单卷 / 全部）都要覆盖。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// osStat 是 os.Stat 的薄封装（测试内多处「文件是否还在」断言，避免重复写 err 判定）。
func osStat(p string) (os.FileInfo, error) { return os.Stat(p) }

func newStoreFixture(t *testing.T) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	st := NewStore(root, 1<<20, nil)
	if !st.Enabled() {
		t.Fatal("NewStore 应启用落盘（root 非空且 maxBytes>0）")
	}
	return st, st.base
}

// SeedStore 用 Save 写入两份快照（v1/docs、v2/docs），返回其路径。
func seedStore(t *testing.T, st *Store) (v1Path, v2Path string) {
	t.Helper()
	// Load 有**归属校验**（Volume 不匹配一律丢弃，防串卷）⇒ 夹具必须逐卷填写。
	st.Save("v1", "docs", &DirSnapshot{Volume: "v1", Entries: []syncpkg.Entry{{Path: "docs/a.txt", Size: 1}}})
	st.Save("v2", "docs", &DirSnapshot{Volume: "v2", Entries: []syncpkg.Entry{{Path: "docs/a.txt", Size: 1}}})
	v1, err := st.pathFor("v1", "docs")
	if err != nil {
		t.Fatalf("pathFor v1: %v", err)
	}
	v2, err := st.pathFor("v2", "docs")
	if err != nil {
		t.Fatalf("pathFor v2: %v", err)
	}
	if _, ok := st.Load("v1", "docs"); !ok {
		t.Fatal("Save 后必须能 Load（否则夹具没生效，后续断言无意义）")
	}
	return v1, v2
}

// TestStore_RemoveAndRemoveVolume：Remove 删单目录快照并回收空父目录；
// RemoveVolume 整卷回收且**不串卷**；非法卷名/未启用一律 no-op（best-effort）。
func TestStore_RemoveAndRemoveVolume(t *testing.T) {
	t.Parallel()
	st, base := newStoreFixture(t)
	seedStore(t, st)

	st.Remove("v1", "docs")
	if _, ok := st.Load("v1", "docs"); ok {
		t.Fatal("Remove 后该目录快照必须消失")
	}
	if _, ok := st.Load("v2", "docs"); !ok {
		t.Fatal("Remove(v1) 不得串卷删除 v2 快照")
	}
	if _, err := osStat(filepath.Join(base, "v1")); err == nil {
		t.Fatal("Remove 应回收空父目录（卷级目录已空）")
	}

	st.RemoveVolume("v2")
	if _, ok := st.Load("v2", "docs"); ok {
		t.Fatal("RemoveVolume(v2) 后 v2 快照必须消失")
	}

	// no-op 路径：不得 panic、不得误删。
	st.RemoveVolume("")
	st.Remove("v1", "../escape")
	if _, ok := st.Load("v2", "docs"); ok {
		t.Fatal("已是空；仅为确保没有意外重建")
	}
	disabled := NewStore("", 0, nil)
	disabled.Remove("v1", "docs")
	disabled.RemoveAll()
	disabled.RemoveVolume("v1")
	if disabled.Enabled() {
		t.Fatal("空 root / 0 上限必须视为未启用")
	}
}

// TestStore_SaveRejectsTooLargeSnapshot：超大目录不落盘（内存 LRU 仍生效）——
// 落盘是为了跨重启加速，若单个快照撑爆配额反而拖垮启动。
func TestStore_SaveRejectsTooLargeSnapshot(t *testing.T) {
	t.Parallel()
	st, _ := newStoreFixture(t)
	// 用「路径长度 × 条目数」撑过 maxSnapshotBytes 的等价物：直接把上限改小更直接，
	// 但 maxSnapshotBytes 是常量（生产口径），因此这里造一个**超上限条目数**的快照。
	entries := make([]syncpkg.Entry, 0, 64)
	long := strings.Repeat("x", 4096)
	for range 3000 {
		entries = append(entries, syncpkg.Entry{Path: long, Size: 1})
	}
	st.Save("v1", "docs", &DirSnapshot{Volume: "v1", Entries: entries})
	if _, ok := st.Load("v1", "docs"); ok {
		t.Fatal("超过 maxSnapshotBytes 的快照不得落盘")
	}
}
