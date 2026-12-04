// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// dup_cleanup_tolerant_test.go 钉住「单容器删除失败不得中止整轮」（2026-12-04 真机实测）。
//
// 现象：一次性清理在 **121/363** 个容器处中止 —— 外部网盘删除偶发失败
// （`baidupcs delete: 二进制失败`、限流）被当成整轮失败 ⇒ 永远跑不完。
// 语义：逐条记录失败 + 继续；只有 **ctx 取消** 才真正中止；重复执行幂等（已删的不再出现）。

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestCleanupEmpty_ToleratesSingleFailure 一个容器删除失败 ⇒ 其余仍被清理，failed 计数可见。
func TestCleanupEmpty_ToleratesSingleFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	sfs := newNormalizeFS(t, root)
	payload := []byte("keep")
	if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "a/keep.bin", bytes.NewReader(payload), int64(len(payload)), 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	sfs.mu.RLock()
	cA := sfs.dirSegs["a"]
	sfs.mu.RUnlock()

	// 两个空落选容器：一个删除失败、一个正常删除。
	dupFail := path.Join(path.Dir(cA), "DUPFAIL00001")
	dupOK := path.Join(path.Dir(cA), "DUPOK0000001")
	for _, d := range []string{dupFail, dupOK} {
		if cerr := copyContainerMetaOnly(t, root, cA, d); cerr != nil {
			t.Fatalf("复制目录 meta: %v", cerr)
		}
	}

	sfs2 := newNormalizeFS(t, root)
	sfs2.deleteFaultForTest = func(p string) error {
		if p == dupFail {
			return errors.New("模拟外部网盘删除失败")
		}
		return nil
	}
	removed, skipped, failed, err := sfs2.CleanupEmptyDuplicateContainers(ctx, "", false)
	if err != nil {
		t.Fatalf("单条失败不得返回整轮错误：%v", err)
	}
	if failed != 1 {
		t.Fatalf("failed 应为 1（可观测），实际 %d（removed=%d skipped=%d）", failed, removed, skipped)
	}
	if removed == 0 {
		t.Fatal("其余空容器仍应被清理（不得因一条失败中止整轮）")
	}
	if _, serr := os.Stat(filepath.Join(root, filepath.FromSlash(dupFail))); serr != nil {
		t.Fatalf("删除失败的容器应保留：%v", serr)
	}
}
