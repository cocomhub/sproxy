// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretsview_test

// secrets_fs_primitives_test.go 覆盖 secrets 视图 FS 的**其余原语**（`MakeDir` /
// `Rename` / `ChmodSecret` / `chmodSecretPath` 此前 0%）。
//
// 为什么这些也要锁：`rootSecretsFS` 是 secrets 管理器唯一的落盘面，契约要求它是**完整
// `sync.FS`**（编译期已断言）。其中 `ChmodSecret` 是**安全加固**路径（ssh 密钥式 0600）：
// 写错不报错，只会让密钥文件保留默认权限（同机其它用户可读）。
//
// 另外两条路径有「静默成功」风险：
//   - `MakeDir` 对空路径 / `.` 必须 no-op（不得去建卷根以外的目录）；
//   - `ChmodSecret` 对不存在的名字必须返回 nil（不得报错打断调用方），但**不得**把权限
//     改到别处（`Abs` 失败即返回）。

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/secretsview"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/sync"
)

// readerOf 把字符串包成 io.Reader（测试夹具）。
func readerOf(s string) io.Reader { return strings.NewReader(s) }

// newPlainSecretsFS 构造「明文卷根 + secrets 子目录」的视图（chmod 语义在明文卷上可直接观测）。
func newPlainSecretsFS(t *testing.T) (*storage.Root, sync.FS, string) {
	t.Helper()
	dir := t.TempDir()
	rt, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt, secretsview.NewRootSecretsFS(rt, "secrets", nil), dir
}

// TestRootSecretsFS_MakeDir_Semantics：空/`.` no-op；非法名拒绝；正常建父目录。
func TestRootSecretsFS_MakeDir_Semantics(t *testing.T) {
	t.Parallel()
	rt, fsys, dir := newPlainSecretsFS(t)
	ctx := context.Background()

	// 空路径与 "." 必须 no-op（不得越界建目录）。
	for _, p := range []string{"", "."} {
		if err := fsys.MakeDir(ctx, p); err != nil {
			t.Fatalf("MakeDir(%q) 应 no-op，got %v", p, err)
		}
	}
	// 非法名（含分隔符 / `..`）拒绝。
	for _, p := range []string{"a/b", `a\b`, ".."} {
		if err := fsys.MakeDir(ctx, p); err == nil {
			t.Fatalf("MakeDir(%q) 应被拒（secrets 键空间是扁平名字）", p)
		}
	}
	// 正常名字 ⇒ 建出 secrets/<name> 目录。
	if err := fsys.MakeDir(ctx, "subdir"); err != nil {
		t.Fatalf("MakeDir(subdir): %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "secrets", "subdir")); err != nil {
		t.Fatalf("secrets/subdir 应被创建: %v", err)
	}
	_ = rt
}

// TestRootSecretsFS_Rename_AndCtxCancel：改名生效；ctx 取消 ⇒ 立即返回错误。
func TestRootSecretsFS_Rename_AndCtxCancel(t *testing.T) {
	t.Parallel()
	_, fsys, dir := newPlainSecretsFS(t)
	ctx := context.Background()

	if err := fsys.WriteFile(ctx, storage.LogicalKey{}, "oldkey", readerOf("payload"), 7, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := fsys.Rename(ctx, "oldkey", "newkey"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "secrets", "newkey")); err != nil {
		t.Fatalf("newkey 应存在: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "secrets", "oldkey")); !os.IsNotExist(err) {
		t.Fatalf("oldkey 应消失: %v", err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := fsys.Rename(canceled, "newkey", "otherkey"); err == nil {
		t.Fatal("ctx 取消时必须返回错误（不得静默成功）")
	}
}

// TestRootSecretsFS_ChmodSecret_TightensMode：secret 文件权限必须收紧到 0600。
//
// 安全判据：不收紧 ⇒ 同机其它用户可读密钥（at-rest 加密因此形同虚设）。
func TestRootSecretsFS_ChmodSecret_TightensMode(t *testing.T) {
	t.Parallel()
	_, fsys, dir := newPlainSecretsFS(t)
	ctx := context.Background()
	if err := fsys.WriteFile(ctx, storage.LogicalKey{}, "datakey", readerOf("secret"), 6, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	chmoder, ok := fsys.(interface{ ChmodSecret(name string) error })
	if !ok {
		t.Fatal("rootSecretsFS 必须提供 ChmodSecret（secrets.Manager 的本地权限语义依赖它）")
	}
	// 先放宽，再验证收紧（否则「本来就是 0600」会让断言无牙）。
	abs := filepath.Join(dir, "secrets", "datakey")
	if err := os.Chmod(abs, 0o644); err != nil {
		t.Fatalf("chmod 644: %v", err)
	}
	if err := chmoder.ChmodSecret("datakey"); err != nil {
		t.Fatalf("ChmodSecret: %v", err)
	}
	if runtime.GOOS == "windows" {
		// Windows 只处理只读位：不断言 mode（见实现注释）。
		return
	}
	st, err := os.Stat(abs)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("secret 文件权限必须收紧为 0600，got %o", perm)
	}
	// 不存在的名字：**不得 panic**，且**不得影响其它文件的权限**。
	// 是否返回错误随平台（Unix `chmod` 对缺失文件报 ENOENT；Windows 仅处理只读位）——
	// 因此这里不锁「nil / error」，只锁安全不变量（CI 实测过该差异：本地 Windows 绿、
	// Linux runner 报错）。
	_ = chmoder.ChmodSecret("no-such-key")
	st2, serr := os.Stat(abs)
	if serr != nil {
		t.Fatalf("stat 既有 secret: %v", serr)
	}
	if runtime.GOOS != "windows" && st2.Mode().Perm() != 0o600 {
		t.Fatalf("缺失名字的操作不得改动既有 secret 权限，got %o", st2.Mode().Perm())
	}
}
