// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// cachedfs_invalidate_strict_test.go 钉住 Critical-1：写面（Rename/Move/Copy/Link/
// RegisterMeta）的**前置失效**只清 clean/unverified，底层操作成功后追加一次**对象精确**
// 失效清掉被替换的旧 awaiting_upload。
//
// 为什么不能沿用「含 awaiting_upload 的前缀失效」：底层操作可能失败（改名/复制/直传登记），
// 失败时目标路径上待补传的 awaiting_upload 是**唯一本地副本**，前缀失效会把它毁掉（数据丢失）。

import (
	"context"
	"errors"
	stdfs "io/fs"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// mutateFS 在 fakeFS 之上实现 Rename/Move/Copy/Link/RegisterMeta，可按用例注入失败。
// Move 与 Rename 语义不同（Move 保留源），这里用复制 + 删除模拟同卷移动。
type mutateFS struct {
	*fakeFS
	failRename   bool
	failMove     bool
	failCopy     bool
	failLink     bool
	failRegister bool
}

var errInjectedMutation = errors.New("injected mutation failure")

func (f *mutateFS) Rename(ctx context.Context, from, to string) error {
	if f.failRename {
		return errInjectedMutation
	}
	return f.fakeFS.Rename(ctx, from, to)
}

// Move 模拟同卷移动：复制语义（内容不变），但保留底层返回错误的注入点。
func (f *mutateFS) Move(_ context.Context, from, to string) error {
	if f.failMove {
		return errInjectedMutation
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[from]
	if !ok {
		return &stdfs.PathError{Op: "move", Path: from, Err: stdfs.ErrNotExist}
	}
	f.files[to] = data
	delete(f.files, from)
	return nil
}

func (f *mutateFS) Copy(_ context.Context, from, to string) error {
	if f.failCopy {
		return errInjectedMutation
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[from]
	if !ok {
		return &stdfs.PathError{Op: "copy", Path: from, Err: stdfs.ErrNotExist}
	}
	f.files[to] = append([]byte(nil), data...)
	return nil
}

func (f *mutateFS) Link(_ context.Context, from, to string) error {
	if f.failLink {
		return errInjectedMutation
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[from]
	if !ok {
		return &stdfs.PathError{Op: "link", Path: from, Err: stdfs.ErrNotExist}
	}
	f.files[to] = data
	return nil
}

func (f *mutateFS) RegisterMeta(_ context.Context, rel string, size int64, _ string, _ int64, _ map[string]any) error {
	if f.failRegister {
		return errInjectedMutation
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.files == nil {
		f.files = make(map[string][]byte)
	}
	f.files[rel] = make([]byte, size)
	return nil
}

// mutationCase 是一条写面操作：name 用于子测试，apply 调用被测方法，failFlag 打开失败注入。
type mutationCase struct {
	name    string
	fail    func(*mutateFS) *bool
	apply   func(ctx context.Context, f *cache.CachedFS, from, to string) error
	hasFrom bool
}

func mutationCases() []mutationCase {
	return []mutationCase{
		{name: "Rename", fail: func(m *mutateFS) *bool { return &m.failRename },
			apply: func(ctx context.Context, f *cache.CachedFS, from, to string) error {
				return f.Rename(ctx, from, to)
			}, hasFrom: true},
		{name: "Move", fail: func(m *mutateFS) *bool { return &m.failMove },
			apply: func(ctx context.Context, f *cache.CachedFS, from, to string) error {
				return f.Move(ctx, from, to)
			}, hasFrom: true},
		{name: "Copy", fail: func(m *mutateFS) *bool { return &m.failCopy },
			apply: func(ctx context.Context, f *cache.CachedFS, from, to string) error {
				return f.Copy(ctx, from, to)
			}, hasFrom: true},
		{name: "Link", fail: func(m *mutateFS) *bool { return &m.failLink },
			apply: func(ctx context.Context, f *cache.CachedFS, from, to string) error {
				return f.Link(ctx, from, to)
			}, hasFrom: true},
		{name: "RegisterMeta", fail: func(m *mutateFS) *bool { return &m.failRegister },
			apply: func(ctx context.Context, f *cache.CachedFS, _, to string) error {
				return f.RegisterMeta(ctx, to, 4, "sha", 0, nil)
			}},
	}
}

// TestMutation_TargetAwaitingUploadSurvivesFailure 锁定：底层操作**失败**时目标路径上的
// awaiting_upload 必须原样保留（它是待补传的唯一本地副本）。
func TestMutation_TargetAwaitingUploadSurvivesFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range mutationCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const from = "alice/user/docs/a.bin"
			const to = "alice/user/docs/b.bin"
			inner := &mutateFS{fakeFS: newFakeFS(map[string][]byte{from: []byte("payload")})}
			*tc.fail(inner) = true
			pool := newCachePool(t, 1<<20)
			f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
			storeEntry(t, pool, to, []byte("pending"), cache.StateAwaitingUpload)

			if err := tc.apply(context.Background(), f, from, to); !errors.Is(err, errInjectedMutation) {
				t.Fatalf("%s 失败注入应原样返回：%v", tc.name, err)
			}
			if e, ok := entriesOf(t, pool, to); !ok || e.State != cache.StateAwaitingUpload {
				t.Fatalf("%s 失败不得销毁目标 awaiting_upload：entry=%+v ok=%v", tc.name, e, ok)
			}
			// 被清理的条目记录（若被误删）不得留下「记录已删但唯一副本仍在盘上」的孤儿态：
			// 失败路径上目标的提示必须是「记录 + 物理文件都仍在」。
			if _, ok := pool.Lookup(wholeRef(to)); !ok {
				t.Fatalf("%s 失败后目标条目必须仍可命中（Lookup 同时校验物理文件）", tc.name)
			}
		})
	}
}

// TestMutation_SuccessDropsReplacedTargetAwaitingUpload 锁定：底层操作**成功**后，目标路径上描述
// 旧内容的 awaiting_upload 必须被清除（否则本节点读到陈旧数据）；源路径仍待补传的 awaiting_upload
// 不因 rename 成功而消失（它仍是唯一副本）。
func TestMutation_SuccessDropsReplacedTargetAwaitingUpload(t *testing.T) {
	t.Parallel()
	for _, tc := range mutationCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const from = "alice/user/docs/a.bin"
			const to = "alice/user/docs/b.bin"
			inner := &mutateFS{fakeFS: newFakeFS(map[string][]byte{from: []byte("payload")})}
			pool := newCachePool(t, 1<<20)
			f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
			storeEntry(t, pool, to, []byte("pending"), cache.StateAwaitingUpload)
			if tc.hasFrom {
				storeEntry(t, pool, from, []byte("keepme"), cache.StateAwaitingUpload)
			}

			if err := tc.apply(context.Background(), f, from, to); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if e, ok := entriesOf(t, pool, to); ok {
				t.Fatalf("%s 成功后目标 awaiting_upload 应被清除：%+v", tc.name, e)
			}
			if tc.hasFrom {
				if e, ok := entriesOf(t, pool, from); !ok || e.State != cache.StateAwaitingUpload {
					t.Fatalf("%s 成功后源路径 awaiting_upload 必须保留（唯一副本）：%+v ok=%v", tc.name, e, ok)
				}
			}
		})
	}
}

// TestInvalidateObject_DoesNotTouchSubtree 锁定对象精确语义：`a` 与 `a/b` 是不同对象，
// 失效 `a` 不得影响 `a/b` 的 awaiting_upload（前缀语义会误伤后者）。
//
// 物理上完整条目 `a` 与 `a/b` 不能共存（1:1 物理名），故 `a` 用**部分条目**（落在
// `.sproxy-parts/`）验证对象精确性；`a/b` 用完整 awaiting_upload。
func TestInvalidateObject_DoesNotTouchSubtree(t *testing.T) {
	t.Parallel()
	pool := newCachePool(t, 1<<20)
	partRef := cache.EntryRef{Owner: "alice", Volume: "v", Path: "alice/user/a",
		Part: &cache.Part{Window: 0, Off: 0, End: testWindow}}
	subRef := wholeRef("alice/user/a/b")
	storeEntryRef(t, pool, partRef, []byte("part"), cache.StateAwaitingUpload)
	storeEntryRef(t, pool, subRef, []byte("sub"), cache.StateAwaitingUpload)

	if _, err := pool.InvalidateObject("v", "alice/user/a"); err != nil {
		t.Fatalf("InvalidateObject: %v", err)
	}
	if _, ok := pool.Lookup(partRef); ok {
		t.Fatal("对象精确失效必须清掉同一对象的部分条目")
	}
	if _, ok := pool.Lookup(subRef); !ok {
		t.Fatal("对象精确失效不得误伤子树路径 `a/b` 的 awaiting_upload")
	}
}

// TestRegisterMeta_ObjectExactDoesNotTouchSubtree 锁定写面的**对象精确**语义：直传登记
// `a` 成功后只清 `a` 这个对象的条目（含部分条目），不得按前缀误伤 `a/b` 的 awaiting_upload。
func TestRegisterMeta_ObjectExactDoesNotTouchSubtree(t *testing.T) {
	t.Parallel()
	inner := &mutateFS{fakeFS: newFakeFS(nil)}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	partRef := cache.EntryRef{Owner: "alice", Volume: "v", Path: "alice/user/a",
		Part: &cache.Part{Window: 0, Off: 0, End: testWindow}}
	subRef := wholeRef("alice/user/a/b")
	storeEntryRef(t, pool, partRef, []byte("part"), cache.StateAwaitingUpload)
	storeEntryRef(t, pool, subRef, []byte("sub"), cache.StateAwaitingUpload)

	if err := f.RegisterMeta(context.Background(), "alice/user/a", 4, "sha", 0, nil); err != nil {
		t.Fatalf("RegisterMeta: %v", err)
	}
	if _, ok := pool.Lookup(partRef); ok {
		t.Fatal("对象精确失效必须清掉同一对象的部分条目")
	}
	if _, ok := pool.Lookup(subRef); !ok {
		t.Fatal("写面不得按前缀误伤 `a/b` 的 awaiting_upload（对象精确语义）")
	}
}
