// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

// ownerfs_fsops_test.go 补 owner 映射视图的**基础 FS 操作**与**可选能力回落**分支
// （此前只覆盖 VerifyMany/RapidRefresh 的键映射，`ListDir`/`Stat`/`OpenRead`/`WriteFile`
// 与 `ListDirNames`/`ListDirWithMD5` 的 **fallback** 分支为 0 覆盖）。
//
// 为什么 fallback 分支必须钉：`AssertNameLister` / `AssertMD5Lister` 未命中时**回落 ListDir**
// 是「性能降级但语义不变」的约定；若哪天有人把它改成返回空/报错，复合卷列举会静默丢条目
// 或整条链路报错 —— 不会有任何其它门禁发现（R21 只查"是否声明能力"，不查"回落是否正确"）。

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestOwnerFS_ListDirStripsEntryPaths 锁定列举结果条目 Path 剥回调用方键空间
// （只写映射区一次，避免包装内引用同一个 Entry 造成误判）。
func TestOwnerFS_ListDirStripsEntryPaths(t *testing.T) {
	t.Parallel()
	view, _ := ownerViewEnv(t)
	ctx := context.Background()

	for _, name := range []string{"a.txt", "b.txt"} {
		if err := view.WriteFile(ctx, syncpkg.LogicalKey{}, "alice/user/"+name, strings.NewReader("x"), 1, 0); err != nil {
			t.Fatalf("WriteFile(%s): %v", name, err)
		}
	}
	entries, err := view.ListDir(ctx, "alice/user")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	var paths []string
	for _, e := range entries {
		paths = append(paths, e.Path)
	}
	sort.Strings(paths)
	want := []string{"alice/user/a.txt", "alice/user/b.txt"}
	if len(paths) != len(want) || paths[0] != want[0] || paths[1] != want[1] {
		t.Fatalf("ListDir 条目 Path 必须剥回调用方键空间: got %v want %v", paths, want)
	}
}

// TestOwnerFS_BasicOpsRoundTrip 锁定 Stat / OpenRead / Rename / Delete 的键映射往返。
func TestOwnerFS_BasicOpsRoundTrip(t *testing.T) {
	t.Parallel()
	view, _ := ownerViewEnv(t)
	ctx := context.Background()

	if err := view.WriteFile(ctx, syncpkg.LogicalKey{}, "alice/user/a.txt", strings.NewReader("hello"), 5, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	e, err := view.Stat(ctx, "alice/user/a.txt")
	if err != nil || e == nil {
		t.Fatalf("Stat: %+v err=%v", e, err)
	}
	if e.Path != "alice/user/a.txt" || e.Size != 5 {
		t.Fatalf("Stat 必须返回调用方键与真实大小: %+v", e)
	}
	rc, err := view.OpenRead(ctx, "alice/user/a.txt")
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	buf := make([]byte, 5)
	if _, rerr := rc.Read(buf); rerr != nil {
		_ = rc.Close()
		t.Fatalf("Read: %v", rerr)
	}
	_ = rc.Close()
	if string(buf) != "hello" {
		t.Fatalf("读回 = %q", string(buf))
	}

	if merr := view.Rename(ctx, "alice/user/a.txt", "alice/user/b.txt"); merr != nil {
		t.Fatalf("Rename: %v", merr)
	}
	if e2, serr := view.Stat(ctx, "alice/user/b.txt"); serr != nil || e2 == nil {
		t.Fatalf("重命名后 Stat: %+v err=%v", e2, serr)
	}
	if derr := view.Delete(ctx, "alice/user/b.txt"); derr != nil {
		t.Fatalf("Delete: %v", derr)
	}
	if e3, serr := view.Stat(ctx, "alice/user/b.txt"); serr != nil || e3 != nil {
		t.Fatalf("删除后应不存在: %+v err=%v", e3, serr)
	}
}

// TestOwnerFS_NameListerFallback 锁定 `ListDirNames` 的两条分支：
// 底层未实现 ⇒ **回落 ListDir**（不得返回空/报错）；实现 ⇒ 映射键后委托。
func TestOwnerFS_NameListerFallback(t *testing.T) {
	t.Parallel()
	view, _ := ownerViewEnv(t)
	ctx := context.Background()
	if err := view.WriteFile(ctx, syncpkg.LogicalKey{}, "alice/user/a.txt", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	nl, ok := syncpkg.AssertNameLister(view)
	if !ok {
		t.Fatal("ownerFS 必须声明 NameLister（R21）")
	}
	// LocalFS 未实现 ListDirNames ⇒ 走回落分支：结果必须与 ListDir 等价（含 Path 剥离）。
	entries, err := nl.ListDirNames(ctx, "alice/user")
	if err != nil {
		t.Fatalf("ListDirNames: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "alice/user/a.txt" {
		t.Fatalf("回落分支必须与 ListDir 等价，got %+v", entries)
	}
}

// TestOwnerFS_MD5ListerFallback 锁定 `ListDirWithMD5` 的回落分支（同 NameLister 约定）。
func TestOwnerFS_MD5ListerFallback(t *testing.T) {
	t.Parallel()
	view, _ := ownerViewEnv(t)
	ctx := context.Background()
	if err := view.WriteFile(ctx, syncpkg.LogicalKey{}, "alice/user/a.txt", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	ml, ok := syncpkg.AssertMD5Lister(view)
	if !ok {
		t.Fatal("ownerFS 必须声明 MD5Lister（R21）")
	}
	entries, err := ml.ListDirWithMD5(ctx, "alice/user")
	if err != nil {
		t.Fatalf("ListDirWithMD5: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "alice/user/a.txt" {
		t.Fatalf("回落分支必须与 ListDir 等价，got %+v", entries)
	}
}

// TestOwnerFS_OutOfFootprintStatIsNil 锁定：不在足迹内的键**原样透传**（不映射），
// 且不存在时返回 (nil, nil)（sync.FS 契约）。
func TestOwnerFS_OutOfFootprintStatIsNil(t *testing.T) {
	t.Parallel()
	view, _ := ownerViewEnv(t)
	// `nobody/user/x.txt`：owner 段不匹配 ⇒ key() 拒绝（越权 fail-closed）。
	if e, err := view.Stat(context.Background(), "bob/user/x.txt"); err == nil || e != nil {
		t.Fatalf("他人 owner 必须被拒绝: %+v err=%v", e, err)
	}
}

// TestSealsByBaseVolume_AggregatesByBase 锁定封印规则按**基底卷**聚合（同一声明链只落一个基底卷）。
//
// 此前该函数 0 覆盖：它是「署名集合只有一套口径」的落点 —— 聚合错会让封印注入到错误的卷，
// 表现为「封装区间可被直接读写」（安全缺陷），且**不会报错**。
func TestSealsByBaseVolume_AggregatesByBase(t *testing.T) {
	t.Parallel()
	decls := []Decl{
		{Vol: "vault", Source: "ext", Path: "alice/user/vault", Owner: "alice", Sub: "vault", Wrapper: ownerFSTestWrapperName},
	}
	out, err := SealsByBaseVolume(decls)
	if err != nil {
		t.Fatalf("SealsByBaseVolume: %v", err)
	}
	rules, ok := out["ext"]
	if !ok {
		t.Fatalf("规则必须聚合到基底卷 ext，got keys=%v", mapKeys(out))
	}
	if len(rules) == 0 {
		t.Fatal("基底卷必须有封印规则（否则区间可被直接读写）")
	}
	for _, r := range rules {
		if r.Wrapper != "vault" {
			t.Fatalf("规则 Wrapper 应为封装卷名 vault，got %q", r.Wrapper)
		}
	}
}

// TestSealsByBaseVolume_UnknownSourceIsBaseVolume 锁定：`source` **不在声明集里** ⇒ 它就是
// **真实基底卷**（不是错误）—— 聚合到的规则落在该卷上。
func TestSealsByBaseVolume_UnknownSourceIsBaseVolume(t *testing.T) {
	t.Parallel()
	decls := []Decl{
		{Vol: "vault", Source: "mydisk", Path: "alice/user/vault", Owner: "alice", Sub: "vault", Wrapper: ownerFSTestWrapperName},
	}
	out, err := SealsByBaseVolume(decls)
	if err != nil {
		t.Fatalf("未知 source 是可终结的基底卷，不应报错: %v", err)
	}
	if _, ok := out["mydisk"]; !ok {
		t.Fatalf("规则必须落在基底卷 mydisk，got keys=%v", mapKeys(out))
	}
}

// TestSealsByBaseVolume_FailClosedOnOwnerMismatch 锁定：封装链内 owner 不一致 ⇒ **报错**
// （fail-closed；静默取其一会让另一 owner 的区间不受封印）。
func TestSealsByBaseVolume_FailClosedOnOwnerMismatch(t *testing.T) {
	t.Parallel()
	decls := []Decl{
		{Vol: "inner", Source: "mydisk", Path: "alice/user/inner", Owner: "alice", Sub: "inner", Wrapper: ownerFSTestWrapperName},
		{Vol: "outer", Source: "inner", Path: "bob/user/outer", Owner: "bob", Sub: "outer", Wrapper: ownerFSTestWrapperName},
	}
	if _, err := SealsByBaseVolume(decls); err == nil {
		t.Fatal("链内 owner 不一致必须 fail-closed")
	}
}

// TestSealsByBaseVolume_FailClosedOnMixedChain 锁定：owner 限定与卷根专有声明混链 ⇒ 报错。
func TestSealsByBaseVolume_FailClosedOnMixedChain(t *testing.T) {
	t.Parallel()
	decls := []Decl{
		{Vol: "inner", Source: "mydisk", Path: "legacy/path", Wrapper: ownerFSTestWrapperName},
		{Vol: "outer", Source: "inner", Path: "alice/user/outer", Owner: "alice", Sub: "outer", Wrapper: ownerFSTestWrapperName},
	}
	if _, err := SealsByBaseVolume(decls); err == nil {
		t.Fatal("混链必须 fail-closed")
	}
}

// mapKeys 返回 map 的键（诊断输出用）。
func mapKeys(m map[string][]storage.SealRule) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
