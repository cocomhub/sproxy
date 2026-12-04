// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestCreateStagingWith_RetriesWhenDirPruned 钉住「staging 目录被并发清理 ⇒ 重建后重试」。
//
// 背景（2026-12-04 CI windows/race 偶发）：`TestPool_WriteHandleCommitFailures` 报
// `mkdirat .sproxy-staging\v\o\user: Access is denied.` —— 两个并发写者共用同一 staging
// 父目录时，「删除即自动清理空目录」（#1604）会删掉**另一个写者刚建、还没落文件**的目录。
// 这是产品层竞态：写者重建目录重试即可（有界 3 次），不该把错误抛给用户。
func TestCreateStagingWith_RetriesWhenDirPruned(t *testing.T) {
	t.Parallel()
	var mkdirCalls, openCalls int
	mk := func(string, os.FileMode) error {
		mkdirCalls++
		return nil
	}
	op := func(string, int, os.FileMode) (*os.File, error) {
		openCalls++
		if openCalls < 2 {
			// 第一次：目录刚被并发清理（Windows 报 EACCES，Unix 报 ENOENT）——两种都覆盖。
			return nil, fs.ErrNotExist
		}
		return os.CreateTemp(t.TempDir(), "staging")
	}
	_, f, err := createStagingWith(mk, op, "o/user/a.bin")
	if err != nil {
		t.Fatalf("目录被并发清理后应重试成功，got %v", err)
	}
	_ = f.Close()
	if mkdirCalls < 2 || openCalls != 2 {
		t.Fatalf("应「重建目录 + 重试一次」，got mkdir=%d open=%d", mkdirCalls, openCalls)
	}
}

// TestCreateStagingWith_BoundedRetries 钉住重试**有界**（持续失败时返回错误，不无限循环）。
func TestCreateStagingWith_BoundedRetries(t *testing.T) {
	t.Parallel()
	openCalls := 0
	mk := func(string, os.FileMode) error { return nil }
	op := func(string, int, os.FileMode) (*os.File, error) {
		openCalls++
		return nil, fs.ErrPermission // 真的没权限
	}
	_, _, err := createStagingWith(mk, op, "o/user/b.bin")
	if err == nil {
		t.Fatal("持续失败必须返回错误")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("错误应包装原始原因，got %v", err)
	}
	if openCalls != dirOpAttempts {
		t.Fatalf("重试次数应为 %d（有界），got %d", dirOpAttempts, openCalls)
	}
}

// TestCreateStagingWith_RetriesWhenMkdirDenied 覆盖 CI 抓到的**原始形态**：
// `创建中间目录: mkdirat .sproxy-staging\v\o\user: Access is denied.`
// （Windows 上目录刚被并发清理时，mkdir 自身就报 EACCES，而不是 OpenFile 报 ENOENT。）
func TestCreateStagingWith_RetriesWhenMkdirDenied(t *testing.T) {
	t.Parallel()
	mkdirCalls := 0
	mk := func(string, os.FileMode) error {
		mkdirCalls++
		if mkdirCalls == 1 {
			return fs.ErrPermission // 首次：目录被并发清理（Windows 报 EACCES）
		}
		return nil
	}
	op := func(string, int, os.FileMode) (*os.File, error) {
		return os.CreateTemp(t.TempDir(), "staging")
	}
	_, f, err := createStagingWith(mk, op, "o/user/c.bin")
	if err != nil {
		t.Fatalf("mkdir 首次 EACCES 后应重建重试成功，got %v", err)
	}
	_ = f.Close()
	if mkdirCalls != 2 {
		t.Fatalf("应重试一次（mkdir 调用 2 次），got %d", mkdirCalls)
	}
}

// TestWriteHandle_CommitRetriesWhenTargetDirVanishes 钉住**写句柄转正**这一调用点：
// rename 首次因「目标父目录被并发清理」失败时必须重建目录重试成功，而不是把错误抛给用户。
//
// 说明：本用例在 package cache 内，故直接改 `h.renameFn`（实例字段，已有测试同样用它注入），
// 不引入新的包级 seam。
func TestWriteHandle_CommitRetriesWhenTargetDirVanishes(t *testing.T) {
	t.Parallel()
	store, err := OpenStore(filepath.Join(t.TempDir(), "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(t.TempDir(), "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/vanish"}
	h, berr := p.BeginWrite(ref, 5)
	if berr != nil {
		t.Fatalf("BeginWrite: %v", berr)
	}
	t.Cleanup(h.Abort)
	if _, werr := h.Write([]byte("hello")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	realRename := h.renameFn
	renameCalls := 0
	h.renameFn = func(oldRel, newRel string) error {
		renameCalls++
		if renameCalls == 1 {
			return fs.ErrNotExist // 父目录刚被并发清理
		}
		return realRename(oldRel, newRel)
	}
	if cerr := h.Commit(5, StateClean); cerr != nil {
		t.Fatalf("目录被并发清理后转正应重试成功，got %v", cerr)
	}
	if renameCalls < 2 {
		t.Fatalf("应重试转正（rename 调用 >=2），got %d", renameCalls)
	}
	if _, ok := p.Lookup(ref); !ok {
		t.Fatal("重试成功后条目必须入库")
	}
}

// TestRetryMkdirThen_Bounded 钉住公共重试内核的**边界**（三态都要覆盖）。
func TestRetryMkdirThen_Bounded(t *testing.T) {
	t.Parallel()
	t.Run("首次即成功只建一次目录", func(t *testing.T) {
		t.Parallel()
		mkdirCalls := 0
		mk := func(string, os.FileMode) error { mkdirCalls++; return nil }
		if err := retryMkdirThen(mk, "d", func() error { return nil }); err != nil {
			t.Fatalf("不应失败: %v", err)
		}
		if mkdirCalls != 1 {
			t.Fatalf("正常路径应只建一次目录，got %d", mkdirCalls)
		}
	})
	t.Run("op 持续失败返回最后一次错误", func(t *testing.T) {
		t.Parallel()
		opCalls := 0
		mk := func(string, os.FileMode) error { return nil }
		err := retryMkdirThen(mk, "d", func() error {
			opCalls++
			return fs.ErrPermission
		})
		if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("应返回最后一次错误，got %v", err)
		}
		if opCalls != dirOpAttempts {
			t.Fatalf("重试应恰好 %d 次，got %d", dirOpAttempts, opCalls)
		}
	})
}

// TestStagingProvider_CommitRetriesWhenTargetDirVanishes 钉住**staging namespace 转正**
// 这一调用点：目标父目录在 mkdir 之后、rename 之前被并发清理 ⇒ 必须重建重试。
func TestStagingProvider_CommitRetriesWhenTargetDirVanishes(t *testing.T) {
	t.Parallel()
	store, err := OpenStore(filepath.Join(t.TempDir(), "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(t.TempDir(), "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	sp, ok := NewStagingProvider(p).(*stagingProvider)
	if !ok {
		t.Fatal("NewStagingProvider 应返回 *stagingProvider")
	}
	ref := syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/user/spvanish", Size: 5}
	staged, serr := sp.StagingPath(context.Background(), ref)
	if serr != nil {
		t.Fatalf("StagingPath: %v", serr)
	}
	if werr := os.WriteFile(staged, []byte("hello"), 0o600); werr != nil {
		t.Fatalf("写 staging 文件: %v", werr)
	}
	renameCalls := 0
	sp.renameHook = func(root *cacheRoot, oldRel, newRel string) error {
		renameCalls++
		if renameCalls == 1 {
			return fs.ErrNotExist // 父目录刚被并发清理
		}
		return root.h.Rename(oldRel, newRel)
	}
	if cerr := sp.CommitStaging(context.Background(), ref, staged); cerr != nil {
		t.Fatalf("目录被并发清理后转正应重试成功，got %v", cerr)
	}
	if renameCalls < 2 {
		t.Fatalf("应重试转正（rename 调用 >=2），got %d", renameCalls)
	}
	if _, ok2 := p.Lookup(EntryRef{Owner: "o", Volume: "v", Path: "o/user/spvanish"}); !ok2 {
		t.Fatal("重试成功后条目必须入库")
	}
}

// TestCache_WritePathsUseMkdirRetry 防止**第 4 个写者**漏用共享重试内核。
//
// 缓存包内「先建目录、再在目录里建/搬文件」的写路径必须整体经 retryMkdirThen：并发删除
// 触发的空目录回收（prune.go）会把刚建好的父目录删掉 ⇒ 建文件/rename 报 ENOENT/EACCES。
// 新增写路径时若直接调 `h.MkdirAll(`，同一竞态就会以新形态复现。
//
// 允许的例外（各有理由，不新增则不得再放行）：
//   - pool_util.go：retryMkdirThen / createStagingWith 本体（重试内核自身）
//   - rebuild_migrate.go：重建期（`p.rebuilding` 为真时写路径直接 ErrRebuilding 拒绝）
func TestCache_WritePathsUseMkdirRetry(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	allow := map[string]bool{"pool_util.go": true, "rebuild_migrate.go": true}
	scanned := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		scanned++
		if allow[f] {
			continue
		}
		data, rerr := os.ReadFile(f)
		if rerr != nil {
			t.Fatalf("读取 %s: %v", f, rerr)
		}
		if strings.Contains(string(data), ".h.MkdirAll(") {
			t.Fatalf("%s 直接调用了 h.MkdirAll 而未经 retryMkdirThen：\n"+
				"并发删除触发的空目录回收会把刚建的父目录删掉（ENOENT/EACCES）。\n"+
				"改法：改用 retryMkdirThen(root.h.MkdirAll, dir, op)；确属重建期则加进本用例 allow 并写明理由。", f)
		}
	}
	if scanned < 20 {
		t.Fatalf("扫描面过窄（只扫到 %d 个生产文件，下限 20）—— 用例失效", scanned)
	}
}
