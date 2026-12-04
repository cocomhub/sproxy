// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tempclean

// tempclean_self_test.go 钉住「周期清理不得删掉**当前进程**的临时根 / 有在途活动的目录」
// （2026-12-04 竞态审计）。
//
// 形态：`<Temp>/sproxy-secretdata/<pid>-<rand>` 是**进程级**目录（启动建一次），单任务工作目录
// 是它下面的 `sd-ch-*`。清理按「顶层目录 mtime 超龄」判定 ⇒
//   - 服务端自己的周期清理会把**在途上传的暂存分块**整锅删掉（服务端跑了 6h 以上就会命中）；
//   - 长上传只往深层写文件，顶层目录不刷新 ⇒ 被判超龄。
//
// 判据：① 跳过命名 `<os.Getpid()>-` 的目录；② 超龄看**子树最新 mtime**。

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
}

func age(t *testing.T, p string, d time.Duration) {
	t.Helper()
	ts := time.Now().Add(-d)
	if err := os.Chtimes(p, ts, ts); err != nil {
		t.Fatal(err)
	}
}

// TestCleanupStaleAt_SkipsOwnProcessDir 当前进程的临时根**永不被清理**（即使整棵子树超龄）。
func TestCleanupStaleAt_SkipsOwnProcessDir(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	parent := filepath.Join(root, RootSecretdata)
	own := filepath.Join(parent, strconv.Itoa(os.Getpid())+"-123456")
	mkdir(t, filepath.Join(own, "sd-ch-1-abc"))
	chunk := filepath.Join(own, "sd-ch-1-abc", "chunk")
	if err := os.WriteFile(chunk, []byte("in flight"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{chunk, filepath.Join(own, "sd-ch-1-abc"), own} {
		age(t, p, 30*24*time.Hour)
	}

	rep := CleanupStaleAt(root, 6*time.Hour)

	if _, err := os.Stat(own); err != nil {
		t.Fatalf("当前进程的临时根被清理了（在途上传的暂存分块会一起消失）: %v", err)
	}
	if rep.Removed != 0 {
		t.Fatalf("不应删除任何项，got %+v", rep)
	}
}

// TestCleanupStaleAt_KeepsDirWithRecentInnerActivity 顶层目录超龄但**深层有近期写入** ⇒ 保留
// （长上传的形态）。
func TestCleanupStaleAt_KeepsDirWithRecentInnerActivity(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	parent := filepath.Join(root, RootSecretdata)
	// 用不可能等于当前 pid 的名字，避开自我跳过规则。
	task := filepath.Join(parent, "999999-abcdef")
	deep := filepath.Join(task, "sd-ch-999999-h", "nested", "deeper")
	mkdir(t, deep)
	chunk := filepath.Join(deep, "chunk.0001")
	if err := os.WriteFile(chunk, []byte("actively written"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 只有顶层目录超龄（真实形态：长上传期间不新建子目录）。
	age(t, task, 30*24*time.Hour)

	CleanupStaleAt(root, 6*time.Hour)

	if _, err := os.Stat(chunk); err != nil {
		t.Fatalf("深层仍在写的目录被判超龄而删除（长上传会被打断）: %v", err)
	}
}

// TestCleanupStaleAt_RemovesFullyStaleDir 整棵子树都超龄 ⇒ 仍要清掉（既有能力不回归）。
func TestCleanupStaleAt_RemovesFullyStaleDir(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	parent := filepath.Join(root, RootSecretdata)
	dead := filepath.Join(parent, "999998-deadbeef")
	mkdir(t, filepath.Join(dead, "sd-ch-x"))
	chunk := filepath.Join(dead, "sd-ch-x", "chunk")
	if err := os.WriteFile(chunk, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{chunk, filepath.Join(dead, "sd-ch-x"), dead} {
		age(t, p, 30*24*time.Hour)
	}

	rep := CleanupStaleAt(root, 6*time.Hour)

	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Fatalf("整棵子树都超龄的孤儿目录应被清理: %v", err)
	}
	if rep.Removed != 1 {
		t.Fatalf("应删除 1 项，got %+v", rep)
	}
}

// TestCleanupStaleAt_RemovesAgedFileChild 固定父目录下的**超龄文件**（不是目录）也必须清掉。
//
// 这一条来自实测回归：为「长上传」加子树活跃判定后，把「列目录失败」当成活跃 ⇒ 文件项永不
// 被清（`pkg/client` 的 `TestMaybeCleanupClientTemp_RemovesAgedOrphanE2E` 在 CI 上先红）。
// 判据：非目录项没有子树，只按自身 mtime 判定。
func TestCleanupStaleAt_RemovesAgedFileChild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	parent := filepath.Join(root, RootClient)
	mkdir(t, parent)
	aged := filepath.Join(parent, "sproxy-sig-body-aged")
	if err := os.WriteFile(aged, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	age(t, aged, 30*24*time.Hour)
	live := filepath.Join(parent, "sproxy-sig-body-live")
	if err := os.WriteFile(live, []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}

	CleanupStaleAt(root, 6*time.Hour)

	if _, err := os.Stat(aged); !os.IsNotExist(err) {
		t.Fatalf("固定父目录下的超龄文件应被清理（err=%v）", err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("活跃文件不得被清理: %v", err)
	}
}
