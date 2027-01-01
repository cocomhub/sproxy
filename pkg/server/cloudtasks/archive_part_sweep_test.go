// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

import (
	"archive/tar"
	"testing"
	"time"
)

// TestWriteArchiveGz_SweepsStalePartFiles 锁定唯一工作文件 .part.<nano>.<seq> 的遗留清理：
// 进程被 SIGKILL 时 defer 走不到，会在 archive 目录留下无主 .part.*；下次同目标归档时
// 必须清理超过陈旧阈值的旧工作文件（但保留新鲜文件，避免误删并发写者）。
func TestWriteArchiveGz_SweepsStalePartFiles(t *testing.T) {
	t.Parallel()
	root := openArchiveTestRoot(t)
	if err := root.MkdirAll("out", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	const rel = "out/sweep.tar.gz"
	oldRel := rel + ".part.100.1"
	freshRel := rel + ".part.200.2"
	writeArchiveTestFile(t, root, oldRel, []byte("stale-part"))
	writeArchiveTestFile(t, root, freshRel, []byte("fresh-part"))
	oldT := time.Now().Add(-48 * time.Hour)
	if err := root.Chtimes(oldRel, oldT, oldT); err != nil {
		t.Fatalf("Chtimes(old): %v", err)
	}
	if _, err := writeArchiveGz(root, rel, func(tw *tar.Writer) error { return nil }); err != nil {
		t.Fatalf("writeArchiveGz: %v", err)
	}
	if _, err := root.Stat(oldRel); err == nil {
		t.Fatalf("陈旧工作文件未被清理: %s", oldRel)
	}
	if _, err := root.Stat(freshRel); err != nil {
		t.Fatalf("新鲜工作文件不得被清理（可能是并发写者）: %v", err)
	}
}
