// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumestate

// wrap_invalidate_test.go 钉住 CacheFS 的**写后失效**语义。
//
// 为什么这条契约必须逐个写操作锁死（而不是只测一个代表）：
// 缓存的是**目录列举**，而失效是按**对象路径**下发的 —— 任一写操作漏了 `invalidate`，
// 症状都不是「报错」而是「列表要等 TTL 才更新」（#874 类：调用方看见过期结构视图，
// 于是「刚建好的目录点进去是空的」「删除后仍出现在列表里」）。这类缺陷不会被任何
// 功能测试自然捕获，只能逐操作断言「写完再列举必须回源并看到新内容」。

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// capsFS 给 fakeFS 补上「可选写能力」，使装饰器转发路径可被真实驱动。
//
// 用**嵌入**而不是逐方法重写：fakeFS 已提供 ListDir/Stat/OpenRead/WriteFile/Rename/
// Delete/CopyFile/StateGen，这里只补缺失的四类能力。
type capsFS struct {
	*fakeFS
	absentWrites int  // WriteIfAbsent 被调用次数（断言「已存在 ⇒ 不失效」）
	written      bool // WriteIfAbsent 下次返回的 written
	linkErr      error
}

func (f *capsFS) WriteIfAbsent(_ context.Context, p string, r io.Reader, _ int64, _ int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.absentWrites++
	if !f.written {
		return false, nil
	}
	b, _ := io.ReadAll(r)
	f.files[normalizePath(p)] = string(b)
	return true, nil
}

func (f *capsFS) WriteFromStagedPath(_ context.Context, relPath, stagedPath string, _ int64, _ int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[normalizePath(relPath)] = "staged:" + stagedPath
	return nil
}

func (f *capsFS) Move(_ context.Context, from, to string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[normalizePath(to)] = f.files[normalizePath(from)]
	delete(f.files, normalizePath(from))
	return nil
}

func (f *capsFS) Copy(_ context.Context, from, to string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[normalizePath(to)] = f.files[normalizePath(from)]
	return nil
}

func (f *capsFS) Link(_ context.Context, from, to string) error {
	if f.linkErr != nil {
		return f.linkErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[normalizePath(to)] = f.files[normalizePath(from)]
	return nil
}

// newInvalidateFixture 造一个「已缓存 docs 目录」的装饰视图：返回 (view, inner, ctx)。
func newInvalidateFixture(t *testing.T) (*CacheFS, *capsFS, context.Context) {
	t.Helper()
	inner := &capsFS{fakeFS: newFakeFS(), written: true}
	inner.files["docs/a.txt"] = "a"
	inner.dirs["docs"] = []syncpkg.Entry{{Path: "docs/a.txt", Size: 1}}
	c, _ := newTestCache(t, time.Hour)
	return Wrap("v1", inner, c).(*CacheFS), inner, t.Context()
}

// primeDir 预热 docs 目录快照并断言「二次列举零回源」——后续写操作只要漏失效，
// 这一步之后就会看到计数不再增长（于是断言能红）。
func primeDir(t *testing.T, view *CacheFS, inner *capsFS, ctx context.Context) int {
	t.Helper()
	if _, err := view.ListDir(ctx, "docs"); err != nil {
		t.Fatalf("预列举: %v", err)
	}
	before := inner.calls()
	if _, err := view.ListDir(ctx, "docs"); err != nil {
		t.Fatalf("二次列举: %v", err)
	}
	if got := inner.calls(); got != before {
		t.Fatalf("同一快照下二次列举不应回源: calls %d → %d", before, got)
	}
	return before
}

// assertRefetched 断言「下一次列举必须回源」（= 缓存已被失效）。
func assertRefetched(t *testing.T, view *CacheFS, inner *capsFS, ctx context.Context, before int, op string) {
	t.Helper()
	if _, err := view.ListDir(ctx, "docs"); err != nil {
		t.Fatalf("%s 后列举: %v", op, err)
	}
	if got := inner.calls(); got <= before {
		t.Fatalf("%s 成功后 docs 目录缓存必须失效（列举未回源：calls=%d，期望 >%d）", op, got, before)
	}
}

// TestCacheFS_WriteOpsInvalidateParentDir 逐个写操作断言「成功后父目录缓存失效」。
func TestCacheFS_WriteOpsInvalidateParentDir(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		op   func(t *testing.T, view *CacheFS, ctx context.Context)
	}{
		{"WriteFile", func(t *testing.T, view *CacheFS, ctx context.Context) {
			t.Helper()
			if err := view.WriteFile(ctx, syncpkg.LogicalKey{}, "docs/b.txt", strings.NewReader("b"), 1, 0); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
		}},
		{"WriteIfAbsent_written", func(t *testing.T, view *CacheFS, ctx context.Context) {
			t.Helper()
			ok, err := view.WriteIfAbsent(ctx, "docs/b.txt", strings.NewReader("b"), 1, 0)
			if err != nil || !ok {
				t.Fatalf("WriteIfAbsent 期望 written=true: ok=%v err=%v", ok, err)
			}
		}},
		{"WriteFromStagedPath", func(t *testing.T, view *CacheFS, ctx context.Context) {
			t.Helper()
			var sp syncpkg.StagedPathReuse = view // 编译期断言：能力必须被装饰器实现
			if err := sp.WriteFromStagedPath(ctx, "docs/b.txt", "/tmp/staged", 1, 0); err != nil {
				t.Fatalf("WriteFromStagedPath: %v", err)
			}
		}},
		{"Rename", func(t *testing.T, view *CacheFS, ctx context.Context) {
			t.Helper()
			if err := view.Rename(ctx, "docs/a.txt", "docs/c.txt"); err != nil {
				t.Fatalf("Rename: %v", err)
			}
		}},
		{"Move", func(t *testing.T, view *CacheFS, ctx context.Context) {
			t.Helper()
			if err := view.Move(ctx, "docs/a.txt", "docs/c.txt"); err != nil {
				t.Fatalf("Move: %v", err)
			}
		}},
		{"Copy", func(t *testing.T, view *CacheFS, ctx context.Context) {
			t.Helper()
			if err := view.Copy(ctx, "docs/a.txt", "docs/c.txt"); err != nil {
				t.Fatalf("Copy: %v", err)
			}
		}},
		{"CopyFile", func(t *testing.T, view *CacheFS, ctx context.Context) {
			t.Helper()
			if err := view.CopyFile(ctx, "docs/a.txt", "docs/c.txt"); err != nil {
				t.Fatalf("CopyFile: %v", err)
			}
		}},
		{"Link", func(t *testing.T, view *CacheFS, ctx context.Context) {
			t.Helper()
			if err := view.Link(ctx, "docs/a.txt", "docs/c.txt"); err != nil {
				t.Fatalf("Link: %v", err)
			}
		}},
		{"Delete", func(t *testing.T, view *CacheFS, ctx context.Context) {
			t.Helper()
			if err := view.Delete(ctx, "docs/a.txt"); err != nil {
				t.Fatalf("Delete: %v", err)
			}
		}},
		{"MakeDir", func(t *testing.T, view *CacheFS, ctx context.Context) {
			t.Helper()
			if err := view.MakeDir(ctx, "docs/sub"); err != nil {
				t.Fatalf("MakeDir: %v", err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			view, inner, ctx := newInvalidateFixture(t)
			before := primeDir(t, view, inner, ctx)
			tc.op(t, view, ctx)
			assertRefetched(t, view, inner, ctx, before, tc.name)
		})
	}
}

// TestCacheFS_WriteIfAbsentExistingDoesNotInvalidate：written=false（目标已存在）时
// **不得**失效 —— 否则「探测式幂等写」会把热目录打冷（批量转存时每命中一次就掉一次缓存）。
func TestCacheFS_WriteIfAbsentExistingDoesNotInvalidate(t *testing.T) {
	t.Parallel()
	view, inner, ctx := newInvalidateFixture(t)
	inner.written = false
	before := primeDir(t, view, inner, ctx)

	ok, err := view.WriteIfAbsent(ctx, "docs/b.txt", strings.NewReader("b"), 1, 0)
	if err != nil {
		t.Fatalf("WriteIfAbsent: %v", err)
	}
	if ok {
		t.Fatal("目标已存在时 WriteIfAbsent 必须返回 written=false")
	}
	if inner.absentWrites != 1 {
		t.Fatalf("能力必须转发到底层（调用 %d 次）", inner.absentWrites)
	}
	if _, err := view.ListDir(ctx, "docs"); err != nil {
		t.Fatalf("列举: %v", err)
	}
	if got := inner.calls(); got != before {
		t.Fatalf("written=false 不应失效缓存（calls %d → %d）", before, got)
	}
}

// TestCacheFS_FailedWritesDoNotInvalidate：底层写失败时**不得**失效 ——
// 失效一次就多一次回源，失败路径（重试/冲突）往往高频，会放大成无谓 I/O。
func TestCacheFS_FailedWritesDoNotInvalidate(t *testing.T) {
	t.Parallel()
	view, inner, ctx := newInvalidateFixture(t)
	inner.writeErr = errors.New("disk full")
	before := primeDir(t, view, inner, ctx)

	if err := view.WriteFile(ctx, syncpkg.LogicalKey{}, "docs/b.txt", strings.NewReader("b"), 1, 0); err == nil {
		t.Fatal("底层写失败必须向上返回错误")
	}
	inner.linkErr = errors.New("link boom")
	if err := view.Link(ctx, "docs/a.txt", "docs/c.txt"); err == nil {
		t.Fatal("Link 失败必须向上返回错误")
	}
	if _, err := view.ListDir(ctx, "docs"); err != nil {
		t.Fatalf("列举: %v", err)
	}
	if got := inner.calls(); got != before {
		t.Fatalf("写失败不应失效缓存（calls %d → %d）", before, got)
	}
}

// TestCacheFS_CopyFileUnsupported：底层未实现 CopyFile ⇒ 明确 ErrUnsupported
// （不得静默成功：复制类调用方要靠它决定是否回落「读 + 写」）。
func TestCacheFS_CopyFileUnsupported(t *testing.T) {
	t.Parallel()
	c, _ := newTestCache(t, time.Hour)
	view := Wrap("v1", plainFS{fakeFS: newFakeFS()}, c).(*CacheFS)
	err := view.CopyFile(t.Context(), "docs/a.txt", "docs/c.txt")
	if !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("未实现 CopyFile 时应返回 ErrUnsupported，got %v", err)
	}
}

// plainFS 屏蔽 fakeFS 的 CopyFile（验证「未实现 ⇒ ErrUnsupported」分支）。
type plainFS struct{ *fakeFS }

func (f plainFS) CopyFile(context.Context, string, string) error {
	return syncpkg.ErrUnsupported
}

// TestCacheFS_OptionalCapabilitiesForwarded：可选能力必须逐项透传（R21/R23）——
// 少转发一个，上层 `AssertX` 在装饰后恒为 nil，能力在装配链上静默消失。
func TestCacheFS_OptionalCapabilitiesForwarded(t *testing.T) {
	t.Parallel()
	inner := &capsFS{fakeFS: newFakeFS()}
	inner.files["docs/a.txt"] = "hello"
	c, _ := newTestCache(t, time.Hour)
	view := Wrap("v1", inner, c).(*CacheFS)
	ctx := t.Context()

	if got := view.Inner(); got == nil {
		t.Fatal("Inner 必须返回底层 FS（R23 特权解包）")
	}
	if e, err := view.Stat(ctx, "docs/a.txt"); err != nil || e == nil || e.Size != 5 {
		t.Fatalf("Stat 必须回源: entry=%+v err=%v", e, err)
	}
	if _, err := view.OpenRead(ctx, "docs/a.txt"); err != nil {
		t.Fatalf("OpenRead 必须转发: %v", err)
	}
	if _, err := view.SourceStat(ctx, "docs/a.txt"); err != nil {
		t.Fatalf("SourceStat 必须转发（非合成 Stat）: %v", err)
	}
	if got := view.LookupByChecksum("deadbeef"); got != nil {
		t.Fatalf("底层未实现 ContentLocator ⇒ 返回 nil（不得伪造命中）: %v", got)
	}
	if err := view.ReserveSpace(ctx, "docs/a.txt", 1); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("底层未实现 ReserveSpace ⇒ ErrUnsupported（不得当成空间充足）: %v", err)
	}
	if view.IsLocalVolume() {
		t.Fatal("底层未声明 LocalVolume ⇒ 视为外部卷（false）")
	}
	if _, err := view.OpenRangeRead(ctx, "docs/a.txt", 0, 1); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("底层未实现 RangeReader ⇒ ErrUnsupported（不得静默整文件下载）: %v", err)
	}
	if _, _, err := view.DirectURL(ctx, "docs/a.txt"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("底层未实现 DirectURLProvider ⇒ ErrUnsupported: %v", err)
	}
}

// innerOnlyFS 是「只暴露 Inner、不转发 StateGen」的透明装饰器——复刻生产装饰层形状
// （trusted/capacity 等持有 inner 字段并各自实现 sync.FS，但不转发 `StateGeneration`）。
// 嵌入 syncpkg.FS **接口**（而非具体 fakeFS）是关键：接口不含 StateGen ⇒ 本类型不实现
// `volume.StateGeneration` ⇒ 只有沿 Inner 逐层下探才能找到内层的实现。
type innerOnlyFS struct{ syncpkg.FS }

func (f innerOnlyFS) Inner() syncpkg.FS { return f.FS }

// TestStateGenOf_TraversesDecorators 锁定代际探测**穿透装饰链**（见 stateGenOf 注释契约）：
// 外层装饰器（无 StateGen）包裹内层实现时，stateGenOf 必须下探找到内层实现；否则
// genProbe 恒 nil ⇒ 卷状态缓存的代际收敛在「装配已套 trusted/capacity」的真实链路上失效。
func TestStateGenOf_TraversesDecorators(t *testing.T) {
	t.Parallel()
	inner := newFakeFS()
	inner.gen = 42
	sg := stateGenOf(innerOnlyFS{FS: inner})
	if sg == nil {
		t.Fatal("应穿透装饰器找到内层 StateGeneration（只查首层 ⇒ 返回 nil）")
	}
	if g, err := sg.StateGen(t.Context(), "docs"); err != nil || g != 42 {
		t.Fatalf("内层 StateGen 应可用：g=%d err=%v", g, err)
	}
}
