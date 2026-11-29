// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// cachedfs_settle_internal_test.go 钉住 I3：写穿收口时 `WriteHandle.Commit` 可能在
// **消费输入之后**提前拒绝（池关闭 / 启动重建 / 句柄已结束等）。这些早退分支不消费句柄，
// 调用方必须显式 `Abort`——否则中间文件、打开的文件句柄与在途预留都会泄漏。`Abort` 幂等，
// 转正后是 no-op，因此统一在所有 Commit 失败分支调用它。

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// rebuildFlipFS 是可控的远程 FS 桩：在**内层写入完成（输入已消费）之后**把池标记为
// 「启动重建中」，使收口的 Commit 必然走早退分支（ErrRebuilding）。这样测试能确定性地
// 覆盖 I3 的失败路径，而不依赖真实重建时序。
type rebuildFlipFS struct {
	pool *Pool
}

func (f *rebuildFlipFS) flip() { f.pool.rebuilding.Store(true) }

func (f *rebuildFlipFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) {
	return nil, nil
}

func (f *rebuildFlipFS) Stat(context.Context, string) (*syncpkg.Entry, error) {
	return nil, nil
}

func (f *rebuildFlipFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return nil, os.ErrNotExist
}

func (f *rebuildFlipFS) WriteFile(_ context.Context, _ syncpkg.LogicalKey, p string, r io.Reader, _, _ int64) error {
	if _, err := io.Copy(io.Discard, r); err != nil {
		return err
	}
	f.flip()
	return nil
}

func (f *rebuildFlipFS) WriteIfAbsent(_ context.Context, _ string, r io.Reader, _, _ int64) (bool, error) {
	if _, err := io.Copy(io.Discard, r); err != nil {
		return false, err
	}
	f.flip()
	return true, nil
}

func (f *rebuildFlipFS) WriteFromStagedPath(_ context.Context, _, stagedPath string, _, _ int64) error {
	if _, err := os.ReadFile(stagedPath); err != nil {
		return err
	}
	f.flip()
	return nil
}

func (f *rebuildFlipFS) Rename(context.Context, string, string) error { return nil }
func (f *rebuildFlipFS) Delete(context.Context, string) error         { return nil }
func (f *rebuildFlipFS) MakeDir(context.Context, string) error        { return nil }

// settleTestEnv 构造单盘池与受控 inner（池关闭时自动复位 rebuilding 以便正常收尾）。
func settleTestEnv(t *testing.T) (*CachedFS, *Pool, *rebuildFlipFS) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	pool, perr := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
		Volumes:       []string{"v"},
	})
	if perr != nil {
		t.Fatalf("Open: %v", perr)
	}
	inner := &rebuildFlipFS{pool: pool}
	t.Cleanup(func() {
		pool.rebuilding.Store(false)
		if cerr := pool.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	cfs, cerr := NewCachedFS(inner, pool, FSOptions{Volume: "v"})
	if cerr != nil {
		t.Fatalf("NewCachedFS: %v", cerr)
	}
	return cfs, pool, inner
}

// stagingTemps 返回 staging 命名空间下遗留的中间文件（递归 glob）。
func stagingTemps(t *testing.T, pool *Pool) []string {
	t.Helper()
	root := filepath.Join(pool.Root(0), stagingNamespace)
	var out []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), stagingSuffix) {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// assertAborted 断言一次写穿的 Commit 早退后：无中间文件残留、预留已释放、无条目记录。
func assertAborted(t *testing.T, pool *Pool, pathWant string) {
	t.Helper()
	if left := stagingTemps(t, pool); len(left) != 0 {
		t.Fatalf("Commit 早退后必须删除 staging 中间文件，残留=%v", left)
	}
	if used := pool.StorageUsage()[0].Used; used != 0 {
		t.Fatalf("Commit 早退后必须释放预留，used=%d", used)
	}
	if _, ok := pool.Entry(EntryRef{Owner: "alice", Volume: "v", Path: pathWant}); ok {
		t.Fatal("Commit 早退不得留下条目记录")
	}
}

// TestCachedFS_WriteFileCommitEarlyErrorAbortsStaging 覆盖 WriteFile 的收口早退。
func TestCachedFS_WriteFileCommitEarlyErrorAbortsStaging(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.bin"
	cfs, pool, _ := settleTestEnv(t)
	if err := cfs.WriteFile(context.Background(), syncpkg.LogicalKey{}, p,
		strings.NewReader("payload"), 7, 0); err != nil {
		t.Fatalf("远端成功时业务错误应为 nil: %v", err)
	}
	assertAborted(t, pool, p)
}

// TestCachedFS_WriteIfAbsentCommitEarlyErrorAbortsStaging 覆盖 WriteIfAbsent 的收口早退。
func TestCachedFS_WriteIfAbsentCommitEarlyErrorAbortsStaging(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/b.bin"
	cfs, pool, _ := settleTestEnv(t)
	written, err := cfs.WriteIfAbsent(context.Background(), p, strings.NewReader("payload"), 7, 0)
	if err != nil || !written {
		t.Fatalf("WriteIfAbsent = (%v,%v)，期望远端接受", written, err)
	}
	assertAborted(t, pool, p)
}

// TestCachedFS_WriteFromStagedPathCommitEarlyErrorAbortsStaging 覆盖 staged 写穿的收口早退。
func TestCachedFS_WriteFromStagedPathCommitEarlyErrorAbortsStaging(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/c.bin"
	cfs, pool, _ := settleTestEnv(t)
	staged := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(staged, []byte("payload"), 0o600); err != nil {
		t.Fatalf("写 staging 输入: %v", err)
	}
	if err := cfs.WriteFromStagedPath(context.Background(), p, staged, 7, 0); err != nil {
		t.Fatalf("远端成功时业务错误应为 nil: %v", err)
	}
	assertAborted(t, pool, p)
}
