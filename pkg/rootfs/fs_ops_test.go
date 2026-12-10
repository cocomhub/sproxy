// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package rootfs

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// newPlainFS 打开明文卷根并包成 sync.FS（R60：Root 必须登记关闭）。
func newPlainFS(t *testing.T) (syncpkg.FS, *storage.Root) {
	t.Helper()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return New(root), root
}

// TestRootFS_Rename_MovesAndCreatesParent 锁定 Rename 语义：
// **目标父目录不存在时自动创建**（转存/归档/改名链路都依赖它），内容随移动保留。
func TestRootFS_Rename_MovesAndCreatesParent(t *testing.T) {
	t.Parallel()
	fs, _ := newPlainFS(t)
	ctx := context.Background()

	if err := fs.WriteFile(ctx, storage.LogicalKey{}, "user/a.txt", strings.NewReader("payload"), 7, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// 目标父目录 `user/deep/nested` 不存在 ⇒ Rename 必须自建。
	if err := fs.Rename(ctx, "user/a.txt", "user/deep/nested/b.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	// sync.FS 契约：不存在 ⇒ (nil, nil)（不是 os.ErrNotExist）。
	if e, err := fs.Stat(ctx, "user/a.txt"); e != nil || err != nil {
		t.Fatalf("源不应仍存在: %+v err=%v", e, err)
	}
	e, err := fs.Stat(ctx, "user/deep/nested/b.txt")
	if err != nil || e == nil || e.Size != 7 {
		t.Fatalf("目标 Stat = %+v, err=%v", e, err)
	}
}

// TestRootFS_Rename_SourceMissing 锁定源不存在 ⇒ 报错（不静默成功）。
func TestRootFS_Rename_SourceMissing(t *testing.T) {
	t.Parallel()
	fs, _ := newPlainFS(t)
	if err := fs.Rename(context.Background(), "user/none.txt", "user/x.txt"); err == nil {
		t.Fatal("源不存在必须报错")
	}
}

// TestRootFS_Delete 锁定删除语义：存在 ⇒ 成功；不存在 ⇒ 报错（区分「删掉了」与「本就没有」）。
func TestRootFS_Delete(t *testing.T) {
	t.Parallel()
	fs, _ := newPlainFS(t)
	ctx := context.Background()

	if err := fs.WriteFile(ctx, storage.LogicalKey{}, "user/d.txt", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := fs.Delete(ctx, "user/d.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if e, err := fs.Stat(ctx, "user/d.txt"); e != nil || err != nil {
		t.Fatalf("删除后不应存在: %+v err=%v", e, err)
	}
	if err := fs.Delete(ctx, "user/d.txt"); err == nil {
		t.Fatal("重复删除必须报错（不静默当成功）")
	}
}

// TestRootFS_MakeDir 锁定建目录：嵌套可建；空路径/`.` 是无操作。
func TestRootFS_MakeDir(t *testing.T) {
	t.Parallel()
	fs, _ := newPlainFS(t)
	ctx := context.Background()

	if err := fs.MakeDir(ctx, "user/a/b/c"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	if e, err := fs.Stat(ctx, "user/a/b/c"); err != nil || e == nil || !e.IsDir {
		t.Fatalf("目录应可 Stat 为 dir: %+v err=%v", e, err)
	}
	// 无操作分支：不得报错、不得 panic。
	if err := fs.MakeDir(ctx, ""); err != nil {
		t.Fatalf("MakeDir(\"\") 应为 no-op，得到 %v", err)
	}
	if err := fs.MakeDir(ctx, "."); err != nil {
		t.Fatalf("MakeDir(\".\") 应为 no-op，得到 %v", err)
	}
}

// TestRootFS_FSOps_CtxCanceled 锁定 ctx 取消：三个写操作都在动手前返回 ctx 错误
// （不能「取消后仍改了盘」）。
func TestRootFS_FSOps_CtxCanceled(t *testing.T) {
	t.Parallel()
	fs, _ := newPlainFS(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := fs.Rename(ctx, "user/a.txt", "user/b.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Rename 应返回 context.Canceled，得到 %v", err)
	}
	if err := fs.Delete(ctx, "user/a.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete 应返回 context.Canceled，得到 %v", err)
	}
	if err := fs.MakeDir(ctx, "user/x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("MakeDir 应返回 context.Canceled，得到 %v", err)
	}
}

// TestRootFS_Rename_EncryptedVolumeKeepsCiphertext 锁定加密卷：Rename 是**纯搬字节**，
// 不得解密/重加密（否则密钥或 nonce 变化会让旧副本不可读）。
func TestRootFS_Rename_EncryptedVolumeKeepsCiphertext(t *testing.T) {
	t.Parallel()
	root := newEncryptedRoot(t)
	fs := New(root)
	ctx := context.Background()

	if err := fs.WriteFile(ctx, storage.LogicalKey{}, "user/e.bin", strings.NewReader("secret"), 6, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// 磁盘上是密文：与明文不同。
	rawBefore, rerr := os.ReadFile(rootPath(t, root, "user/e.bin"))
	if rerr != nil {
		t.Fatalf("读密文: %v", rerr)
	}
	if string(rawBefore) == "secret" {
		t.Fatal("加密卷落盘不应是明文")
	}

	if err := fs.Rename(ctx, "user/e.bin", "user/moved/e.bin"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	rawAfter, aerr := os.ReadFile(rootPath(t, root, "user/moved/e.bin"))
	if aerr != nil {
		t.Fatalf("读移动后密文: %v", aerr)
	}
	if string(rawAfter) != string(rawBefore) {
		t.Fatal("Rename 必须原样搬密文（不得重加密）")
	}
	// 用户可见读仍能解密。
	rc, oerr := fs.OpenRead(ctx, "user/moved/e.bin")
	if oerr != nil {
		t.Fatalf("OpenRead: %v", oerr)
	}
	defer func() { _ = rc.Close() }()
	buf := make([]byte, 6)
	if _, err := rc.Read(buf); err != nil {
		t.Fatalf("读回: %v", err)
	}
	if string(buf) != "secret" {
		t.Fatalf("移动后明文=%q want secret", string(buf))
	}
}

// rootPath 把卷根相对路径转成绝对路径（读磁盘原文用：验证密文 at-rest）。
func rootPath(t *testing.T, root *storage.Root, rel string) string {
	t.Helper()
	abs, ok := root.Abs(rel)
	if !ok {
		t.Fatalf("Abs(%q) 失败", rel)
	}
	return abs
}
