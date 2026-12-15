// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

// nested_lifecycle_test.go 覆盖封装卷的**拆除生命周期**（2026-12 覆盖率核对：本包 25.4%，
// Attach/Detach/SealedAt/eraseEnclosureRegion 等安全敏感函数此前 0%）。
//
// 这里钉住的都是**防数据损失**的不变量：
//   - 拆除时的区间擦除**必须**跳过「整卷封装」（rel 为空）——否则会把源卷全部数据删掉；
//   - 递归删除遇到不可列路径不得静默吞掉其它错误；
//   - `SealedAt` 是**绕过 FS 装饰器的旁路写面**（S3 预签名直传）的唯一拦截点，nil/未命中
//     必须放行、命中必须返回可 `errors.Is(err, storage.ErrSealed)` 归因的错误。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	volenclosure "github.com/cocomhub/sproxy/pkg/volume/enclosure"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

func encLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// encTestSet 构造「单个本地源卷 main」的最小卷集（roots 与卷声明同源）。
func encTestSet(t *testing.T, dir string) *registry.Set {
	t.Helper()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("storage.OpenRoot: %v", err)
	}
	set := registry.NewSet(
		[]volume.Volume{{Name: "main", Type: volume.TypeLocal, RootDir: dir}},
		map[string]*storage.Root{"main": root},
		nil, nil, "main",
	)
	// Windows：os.Root 持有目录句柄（无 finalizer），不关会让 t.TempDir 清理失败。
	t.Cleanup(func() { _ = root.Close() })
	return set
}

// TestDeleteFSContents_NestedTree 递归删除必须清空整棵子树（保留给定根自身）。
func TestDeleteFSContents_NestedTree(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fsys := syncpkg.NewLocalFS(dir, nil)
	ctx := context.Background()
	for _, rel := range []string{"a/b.txt", "a/c/d.txt", "a/e.txt", "keep.txt"} {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	if err := deleteFSContents(ctx, fsys, "a"); err != nil {
		t.Fatalf("deleteFSContents: %v", err)
	}
	entries, err := fsys.ListDir(ctx, "a")
	if err != nil {
		t.Fatalf("ListDir a: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("a 下应清空，残留 %d 项", len(entries))
	}
	if _, serr := os.Stat(filepath.Join(dir, "keep.txt")); serr != nil {
		t.Fatalf("区间外文件不应被删: %v", serr)
	}
}

// TestDeleteFSContents_MissingPathIsNoop 路径不存在/不可列 ⇒ 视为无内容返回 nil
// （调用方随后自行判定父目录删除）。
func TestDeleteFSContents_MissingPathIsNoop(t *testing.T) {
	t.Parallel()
	fsys := syncpkg.NewLocalFS(t.TempDir(), nil)
	if err := deleteFSContents(context.Background(), fsys, "does-not-exist"); err != nil {
		t.Fatalf("不存在路径应返回 nil, got %v", err)
	}
}

// TestEraseEnclosureRegion_WholeVolumeKept **防数据损失红线**：整卷封装（footprint 为 ""）
// 时不得擦除源卷内容——否则删一个封装卷会清空整个源卷。
func TestEraseEnclosureRegion_WholeVolumeKept(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set := encTestSet(t, dir)
	victim := filepath.Join(dir, "important.bin")
	if err := os.WriteFile(victim, []byte("must-survive"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	eraseEnclosureRegion(set, encLogger(), volume.Volume{Name: "enc"}, "main", []string{""})

	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("整卷封装不应被擦除（删卷会清空源卷）: %v", err)
	}
}

// TestEraseEnclosureRegion_RemovesSubPath 子路径封装：擦除该路径下内容并移除空区间目录，
// 区间外数据保留。
func TestEraseEnclosureRegion_RemovesSubPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set := encTestSet(t, dir)
	nested := filepath.Join(dir, "vault", "deep")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nested, "secret.bin"), []byte("ciphertext"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	other := filepath.Join(dir, "other.txt")
	if err := os.WriteFile(other, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write other: %v", err)
	}

	eraseEnclosureRegion(set, encLogger(), volume.Volume{Name: "enc"}, "main", []string{"vault"})

	if _, err := os.Stat(filepath.Join(dir, "vault")); !os.IsNotExist(err) {
		t.Fatalf("区间目录应被移除, stat err = %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("区间外数据不应被删: %v", err)
	}
}

// TestEraseEnclosureRegion_SourceMissingSkips 源卷未装配 ⇒ 只告警跳过，不 panic 不误删。
func TestEraseEnclosureRegion_SourceMissingSkips(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set := encTestSet(t, dir)
	// source 指向不存在的卷名。
	eraseEnclosureRegion(set, encLogger(), volume.Volume{Name: "enc"}, "ghost", []string{"vault"})
}

// TestSealedAt_EmptyInputs 空参一律放行（nil set 不得 panic）。
func TestSealedAt_EmptyInputs(t *testing.T) {
	t.Parallel()
	if err := SealedAt(nil, "main", "x"); err != nil {
		t.Fatalf("nil set 应放行, got %v", err)
	}
	dir := t.TempDir()
	set := encTestSet(t, dir)
	if err := SealedAt(set, "", "x"); err != nil {
		t.Fatalf("空卷名应放行, got %v", err)
	}
	if err := SealedAt(set, "main", ""); err != nil {
		t.Fatalf("空 rel 应放行, got %v", err)
	}
}

// TestSealedAt_HitAndMiss 命中封印 ⇒ 可归因为 storage.ErrSealed；未命中 ⇒ 放行。
func TestSealedAt_HitAndMiss(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set := encTestSet(t, dir)
	root := set.Root("main")
	if root == nil {
		t.Fatal("main 根未装配")
	}
	if err := root.SetSeals([]storage.SealRule{{Path: "vault", Wrapper: "secretdata", Mode: storage.SealHidden}}); err != nil {
		t.Fatalf("SetSeals: %v", err)
	}

	if err := SealedAt(set, "main", "vault/secret.bin"); !errors.Is(err, storage.ErrSealed) {
		t.Fatalf("封印区间应返回 ErrSealed, got %v", err)
	}
	if err := SealedAt(set, "main", "public/ok.txt"); err != nil {
		t.Fatalf("区间外应放行, got %v", err)
	}
}

// TestValidateEnclosureDecl_NilSet 卷集未装配 ⇒ 明确报错（不得静默通过）。
func TestValidateEnclosureDecl_NilSet(t *testing.T) {
	t.Parallel()
	if _, _, err := ValidateEnclosureDecl(nil, volume.Volume{Name: "enc"}); err == nil {
		t.Fatal("nil 卷集应报错")
	}
}

// TestDeclByNameAndExtraTarget 两个小工具的分支语义。
func TestDeclByNameAndExtraTarget(t *testing.T) {
	t.Parallel()
	decls := []volenclosure.Decl{{Vol: "a"}, {Vol: "b"}}
	if d, ok := declByName(decls, "b"); !ok || d.Vol != "b" {
		t.Fatalf("declByName 未命中: %+v ok=%v", d, ok)
	}
	if _, ok := declByName(decls, "zzz"); ok {
		t.Fatal("declByName 不应命中不存在的卷")
	}
	if got := extraTargetStr(nil); got != "" {
		t.Fatalf("nil extra 应返回空串, got %q", got)
	}
	if got := extraTargetStr(map[string]any{nestedTargetKey: "main/v"}); got != "main/v" {
		t.Fatalf("extraTargetStr = %q", got)
	}
	if got := extraTargetStr(map[string]any{nestedTargetKey: 123}); got != "" {
		t.Fatalf("非字符串应返回空串, got %q", got)
	}
}

// TestApplyEnclosureSealsFor_InjectsAndClears 封印重设是**幂等全量替换**：
// 有声明 ⇒ 注入；空声明 ⇒ 清空（拆除时回收封印，否则源区间永久只读）。
func TestApplyEnclosureSealsFor_InjectsAndClears(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set := encTestSet(t, dir)
	root := set.Root("main")
	if root == nil {
		t.Fatal("main 根未装配")
	}
	decls := []volenclosure.Decl{{
		Vol: "enc", Source: "main", Path: "vault", Wrapper: "secretdata",
		ReadMode: storage.SealHidden,
	}}

	if err := applyEnclosureSealsFor(set, decls, "", "main"); err != nil {
		t.Fatalf("注入封印: %v", err)
	}
	if root.SealAt("vault/x.bin") == nil {
		t.Fatal("声明区间应被封印")
	}
	if root.SealAt("public/x.bin") != nil {
		t.Fatal("区间外不应被封印")
	}

	if err := applyEnclosureSealsFor(set, nil, "", "main"); err != nil {
		t.Fatalf("清空封印: %v", err)
	}
	if root.SealAt("vault/x.bin") != nil {
		t.Fatal("空声明应清空封印")
	}
}

// TestApplyEnclosureSealsFor_MissingBase 基底卷未装配：有规则 ⇒ fail-closed 报错；
// 无规则 ⇒ 放行（已摘除的卷无需处理）。
func TestApplyEnclosureSealsFor_MissingBase(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set := encTestSet(t, dir)
	// 源卷指向未装配的 ghost ⇒ 推导出的基底是 ghost、规则非空 ⇒ fail-closed。
	decls := []volenclosure.Decl{{
		Vol: "enc", Source: "ghost", Path: "vault", Wrapper: "secretdata",
		ReadMode: storage.SealHidden,
	}}
	if err := applyEnclosureSealsFor(set, decls, "", "ghost"); err == nil {
		t.Fatal("基底卷未装配且有规则应报错")
	}
	if err := applyEnclosureSealsFor(set, nil, "", "ghost"); err != nil {
		t.Fatalf("无规则且未装配应放行, got %v", err)
	}
}

// TestInheritEnclosurePool 新声明的池必须继承有效源卷池（链式嵌套逐层聚合）。
func TestInheritEnclosurePool(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	srcPool := quota.NewPool(4096)
	set := registry.NewSet(
		[]volume.Volume{{Name: "main", Type: volume.TypeLocal, RootDir: dir}},
		map[string]*storage.Root{"main": root},
		nil, map[string]*quota.Pool{"main": srcPool}, "main",
	)
	t.Cleanup(func() { _ = root.Close() })
	d := volenclosure.Decl{Vol: "enc", Source: "main", Path: "vault"}
	inheritEnclosurePool(set, []volenclosure.Decl{d}, "", d)

	got := set.Pool("enc")
	if got == nil {
		t.Fatal("新封装卷应登记容量池")
	}
	if got.Parent() != srcPool {
		t.Fatal("新池的父池应为源卷池")
	}
}

// TestInheritEnclosurePool_NoSourcePool 源卷未纳管（无池）⇒ 不设置、不阻塞。
func TestInheritEnclosurePool_NoSourcePool(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set := encTestSet(t, dir) // pools = nil
	d := volenclosure.Decl{Vol: "enc", Source: "main", Path: "vault"}
	inheritEnclosurePool(set, []volenclosure.Decl{d}, "", d)
	if set.Pool("enc") != nil {
		t.Fatal("源卷无池时不应登记新池")
	}
}
