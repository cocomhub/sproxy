// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumestate

// refresh_test.go 钉住**显式重建入口**（`POST /api/volumes/refresh` / `sclient volume refresh`）
// 与落盘快照回收 —— 此前 `Refresh` / `RefreshAll` / `Store.Remove*` / `CacheFS` 基础 7 方法
// 全为 0 覆盖。
//
// 为什么必须钉：默认 TTL = **永不过期**，所以「刷新」是用户唯一的强制回源手段。若 `Refresh`
// 只清内存不清落盘快照，**重启后旧快照会复活** —— 表现为「刷新成功了，但重启又变回去」，
// 且任何门禁都发现不了（不报错）。`RefreshAll` 的注释也明确写了这一点。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// newPersistCache 构造「内存 + 落盘」缓存（Store 启用要求 maxBytes>0）。
func newPersistCache(t *testing.T) (*Cache, *Store, string) {
	t.Helper()
	root := t.TempDir()
	st := NewStore(root, 1<<20, nil)
	c := New(Options{TTL: func(string) time.Duration { return 0 }, Store: st})
	return c, st, root
}

// seedDirs 让两个卷的各一个目录进缓存（并经落盘）。
func seedDirs(t *testing.T, c *Cache) {
	t.Helper()
	ctx := context.Background()
	for _, vol := range []string{"v1", "v2"} {
		_, err := c.Get(ctx, vol, "user", nil, func(context.Context) ([]syncpkg.Entry, error) {
			return []syncpkg.Entry{{Name: vol + "-file", Path: "user/" + vol}}, nil
		})
		if err != nil {
			t.Fatalf("Get(%s): %v", vol, err)
		}
	}
}

// TestCache_RefreshDropsMemoryAndDisk 锁定：`Refresh(vol)` 必须**同时**清该卷内存缓存与落盘快照
// （否则重启复用旧快照 ⇒ 刷新等于没刷），且**只影响该卷**。
func TestCache_RefreshDropsMemoryAndDisk(t *testing.T) {
	t.Parallel()
	c, _, root := newPersistCache(t)
	seedDirs(t, c)

	diskPath := filepath.Join(root, "meta", stateDirName, "v1")
	if _, err := os.Stat(diskPath); err != nil {
		t.Fatalf("前置：v1 落盘快照应存在: %v", err)
	}

	if err := c.Refresh(context.Background(), "v1"); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	// **先查落盘**（回源会重新落盘，顺序颠倒会让断言失效）。
	// 落盘：v1 快照目录必须被回收。
	if _, err := os.Stat(diskPath); !os.IsNotExist(err) {
		t.Fatalf("Refresh 必须回收该卷落盘快照（否则重启复活旧状态）: err=%v", err)
	}
	// 其它卷不受影响。
	if _, err := os.Stat(filepath.Join(root, "meta", stateDirName, "v2")); err != nil {
		t.Fatalf("其它卷落盘快照不得被回收: %v", err)
	}

	// 内存：v1 必须回源（fetch 被再次调用）。
	hits := 0
	if _, err := c.Get(context.Background(), "v1", "user", nil, func(context.Context) ([]syncpkg.Entry, error) {
		hits++
		return nil, nil
	}); err != nil {
		t.Fatalf("Get(v1): %v", err)
	}
	if hits != 1 {
		t.Fatalf("Refresh 后 v1 应回源一次，got %d", hits)
	}

	// 其它卷内存缓存仍在（不再回源）。
	hits2 := 0
	if _, err := c.Get(context.Background(), "v2", "user", nil, func(context.Context) ([]syncpkg.Entry, error) {
		hits2++
		return nil, nil
	}); err != nil {
		t.Fatalf("Get(v2): %v", err)
	}
	if hits2 != 0 {
		t.Fatalf("其它卷不应被 Refresh 影响，回源 %d 次", hits2)
	}
}

// TestCache_RefreshAllDropsEverything 锁定 `RefreshAll` 清空全部内存与落盘快照。
func TestCache_RefreshAllDropsEverything(t *testing.T) {
	t.Parallel()
	c, st, root := newPersistCache(t)
	seedDirs(t, c)
	if st == nil {
		t.Fatal("前置：Store 必须装配")
	}

	if err := c.RefreshAll(context.Background()); err != nil {
		t.Fatalf("RefreshAll: %v", err)
	}
	base := filepath.Join(root, "meta", stateDirName)
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatalf("RefreshAll 必须清空落盘区: err=%v", err)
	}
	for _, vol := range []string{"v1", "v2"} {
		hits := 0
		if _, err := c.Get(context.Background(), vol, "user", nil, func(context.Context) ([]syncpkg.Entry, error) {
			hits++
			return nil, nil
		}); err != nil {
			t.Fatalf("Get(%s): %v", vol, err)
		}
		if hits != 1 {
			t.Fatalf("RefreshAll 后 %s 应回源，got %d", vol, hits)
		}
	}
}

// TestStore_RemoveAndRemoveAll 锁定落盘快照的回收语义（best-effort、未启用时 no-op）。
func TestStore_RemoveAndRemoveAll(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	st := NewStore(root, 1<<20, nil)
	if !st.Enabled() {
		t.Fatal("maxBytes>0 且 storageRoot 非空时应启用")
	}
	// 用 Store 自己的落盘（快照文件名是散列，不能自己编）。
	st.Save("v1", "user", &DirSnapshot{Volume: "v1"})
	snap, perr := st.pathFor("v1", "user")
	if perr != nil {
		t.Fatalf("pathFor: %v", perr)
	}
	if _, err := os.Stat(snap); err != nil {
		t.Fatalf("前置：快照应已落盘: %v", err)
	}

	st.Remove("v1", "user")
	if _, err := os.Stat(snap); !os.IsNotExist(err) {
		t.Fatalf("Remove 应删除快照: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(st.base, "v2"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	st.RemoveVolume("v2")
	if _, err := os.Stat(filepath.Join(st.base, "v2")); !os.IsNotExist(err) {
		t.Fatalf("RemoveVolume 应整卷回收: %v", err)
	}
	st.RemoveVolume("") // 空卷名 no-op（不得删根）

	st.RemoveAll()
	if _, err := os.Stat(st.base); !os.IsNotExist(err) {
		t.Fatalf("RemoveAll 应清空落盘区: %v", err)
	}

	// 未启用（maxBytes=0）⇒ 所有回收都是 no-op，不 panic。
	off := NewStore(root, 0, nil)
	if off.Enabled() {
		t.Fatal("maxBytes=0 不应启用")
	}
	off.Remove("v1", "user")
	off.RemoveVolume("v1")
	off.RemoveAll()
	off.warn("probe") // nil 安全
}

// TestCacheFS_ForwardsBasicOps 锁定 `CacheFS` 的基础 7 方法转发（漏转发 = 能力静默失效）。
func TestCacheFS_ForwardsBasicOps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := &capRecorderFS{LocalFS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	c, _, _ := newPersistCache(t)
	fs := Wrap("v1", inner, c)
	f, ok := fs.(*CacheFS)
	if !ok {
		t.Fatalf("Wrap 应返回 *CacheFS，got %T", fs)
	}
	if f.Inner() == nil {
		t.Fatal("Inner 必须返回底层 FS（R23 自动发现依赖它）")
	}
	if err := f.WriteFile(ctx, syncpkg.LogicalKey{}, "user/a.txt", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := f.MakeDir(ctx, "user/dir"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	if _, err := f.Stat(ctx, "user/dir"); err != nil {
		t.Fatalf("Stat: %v", err)
	}
	ss, ok := any(f).(syncpkg.SourceStatter)
	if !ok {
		t.Fatal("CacheFS 必须声明 SourceStatter（R21）")
	}
	if _, err := ss.SourceStat(ctx, "user/dir"); err != nil {
		t.Fatalf("SourceStat: %v", err)
	}
	if err := f.Rename(ctx, "user/dir", "user/dir2"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if err := f.Delete(ctx, "user/dir2"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	wia, ok := any(f).(syncpkg.WriteIfAbsent)
	if !ok {
		t.Fatal("CacheFS 必须声明 WriteIfAbsent（R21）")
	}
	if _, err := wia.WriteIfAbsent(ctx, "user/z.txt", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("WriteIfAbsent: %v", err)
	}
	rc, rerr := f.OpenRead(ctx, "user/z.txt")
	if rerr != nil {
		t.Fatalf("OpenRead: %v", rerr)
	}
	_ = rc.Close() // Windows：不关会让 t.TempDir 清理报 "being used by another process"
}

// capRecorderFS 只嵌入 LocalFS（用于转发面断言；本用例不依赖记录内容）。
type capRecorderFS struct {
	*syncpkg.LocalFS
}
