// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// dup_cleanup_safe_test.go 钉住「无争议落选容器」的一次性清理语义（2026-12-04）。
//
// 背景：部署实例有 363 个目录各多出 1 个落选容器（历史随机命名遗留）。清理前必须区分：
//   - **无争议**（落选容器的每个逻辑文件都能在权威容器里找到）⇒ 删除不丢可见数据 ✅
//   - **有争议**（落选容器有权威容器没有的内容）⇒ 必须人工核对，禁止自动删除 ❌

import (
	"bytes"
	"context"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestCleanupNonConflicted_RemovesSubsetDuplicate 无争议（内容被覆盖）⇒ 删除落选、权威仍可读、留证。
func TestCleanupNonConflicted_RemovesSubsetDuplicate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	evidence := t.TempDir()
	sfs := newNormalizeFS(t, root)
	payload := bytes.Repeat([]byte("dup-safe-"), 256)
	if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "a/keep.bin", bytes.NewReader(payload), int64(len(payload)), 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	sfs.mu.RLock()
	cA := sfs.dirSegs["a"]
	sfs.mu.RUnlock()

	// 复制**整个**容器（目录 meta + 文件 meta + 数据 blob）⇒ 落选内容全被权威覆盖 ⇒ 无争议。
	dup := path.Join(path.Dir(cA), "DUPSUBSET01")
	if cerr := copyDirTree(filepath.Join(root, filepath.FromSlash(cA)), filepath.Join(root, filepath.FromSlash(dup))); cerr != nil {
		t.Fatalf("复制容器: %v", cerr)
	}

	sfs2 := newNormalizeFS(t, root)
	removed, skippedConflict, err := sfs2.CleanupNonConflictedDuplicateContainers(ctx, evidence, false)
	if err != nil {
		t.Fatalf("CleanupNonConflictedDuplicateContainers: %v", err)
	}
	if skippedConflict != 0 {
		t.Fatalf("该组无争议，不应计入 skippedConflict：%d", skippedConflict)
	}
	if removed == 0 {
		t.Fatal("无争议落选容器应被清理")
	}
	// **语义断言**（不绑定"哪个名字胜出"）：两个等价容器只能留一个。
	_, dupErr := os.Stat(filepath.Join(root, filepath.FromSlash(dup)))
	_, canErr := os.Stat(filepath.Join(root, filepath.FromSlash(cA)))
	remain := 0
	if dupErr == nil {
		remain++
	}
	if canErr == nil {
		remain++
	}
	if remain != 1 {
		t.Fatalf("两个等价容器必须只保留一个（remain=%d, dup=%v, canonical=%v）", remain, dupErr, canErr)
	}
	// 权威容器与文件不受影响。
	rc, rerr := sfs2.OpenRead(ctx, "a/keep.bin")
	if rerr != nil {
		t.Fatalf("权威容器文件必须仍可读: %v", rerr)
	}
	got := make([]byte, len(payload))
	n, _ := rc.Read(got)
	_ = rc.Close()
	if n == 0 || !bytes.Equal(got[:n], payload[:n]) {
		t.Fatal("权威容器内容发生变化")
	}
	// 留证：导出目录里必须有落盘文件（否则等于无证据丢弃）。
	count := 0
	_ = filepath.Walk(evidence, func(_ string, info os.FileInfo, werr error) error {
		if werr == nil && info != nil && !info.IsDir() {
			count++
		}
		return nil
	})
	if count == 0 {
		t.Fatal("清理前必须留证（导出文件/目录 meta JSON）")
	}
}

// TestCleanupNonConflicted_SkipsConflictedGroup 有争议（落选有权威没有的文件）⇒ **绝不删除**。
func TestCleanupNonConflicted_SkipsConflictedGroup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	sfs := newNormalizeFS(t, root)
	p1 := []byte("file-one")
	p2 := []byte("file-two-only-in-dup")
	for name, payload := range map[string][]byte{"a/one.bin": p1, "a/two.bin": p2} {
		if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, name, bytes.NewReader(payload), int64(len(payload)), 0); werr != nil {
			t.Fatalf("WriteFile %s: %v", name, werr)
		}
	}
	sfs.mu.RLock()
	cA := sfs.dirSegs["a"]
	sfs.mu.RUnlock()

	// 复制整容器后再把**权威容器**里的 two.bin 元数据删掉 ⇒ 落选容器拥有权威容器没有的文件。
	dup := path.Join(path.Dir(cA), "DUPCONFLICT1")
	if cerr := copyDirTree(filepath.Join(root, filepath.FromSlash(cA)), filepath.Join(root, filepath.FromSlash(dup))); cerr != nil {
		t.Fatalf("复制容器: %v", cerr)
	}
	if rerr := removeFileMetaForTest(t, root, cA, "two.bin"); rerr != nil {
		t.Fatalf("删权威容器文件 meta: %v", rerr)
	}

	sfs2 := newNormalizeFS(t, root)
	removed, skippedConflict, err := sfs2.CleanupNonConflictedDuplicateContainers(ctx, t.TempDir(), false)
	if err != nil {
		t.Fatalf("CleanupNonConflictedDuplicateContainers: %v", err)
	}
	if removed != 0 {
		t.Fatalf("争议组不得删除任何容器（removed=%d）", removed)
	}
	if skippedConflict == 0 {
		t.Fatal("争议组必须计入 skippedConflict（可观测）")
	}
	if _, serr := os.Stat(filepath.Join(root, filepath.FromSlash(dup))); serr != nil {
		t.Fatalf("争议组落选容器必须保留：%v", serr)
	}
}

// removeFileMetaForTest 删除权威容器里指定逻辑文件名对应的文件 meta blob（造争议夹具）。
func removeFileMetaForTest(t *testing.T, root, container, logicalName string) error {
	t.Helper()
	dir := filepath.Join(root, filepath.FromSlash(container))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	// 该包的 file meta 是加密 JSON，无法按明文名匹配 ⇒ 用「文件条数」法：
	// 这里走简单路径——删除**任意一个** file meta（装配时权威容器就少一个文件 ⇒ 落选多一个）。
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		if isFileMetaNameForTest(t, dir, e.Name()) {
			return os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return os.ErrNotExist
}

// isFileMetaNameForTest 用命名分类判定 file meta（顺手复用生产分类器，避免自造判定）。
func isFileMetaNameForTest(t *testing.T, _ string, name string) bool {
	t.Helper()
	return shardseal.ClassifyName(name) == shardseal.KindFileMeta
}
