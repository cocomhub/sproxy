// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloud

import (
	"path/filepath"
	"testing"
	"time"

	"os"

	"github.com/cocomhub/sproxy/pkg/storage/capacity"
)

// TestCleanupExpired_ArtifactsExpireRecordRetained 锁定「记录与产物保留期分离」
// （用户裁定 2026-12-01）：产物到期只删文件、归还配额，**任务记录保留**并可查（带
// artifacts_removed 标记）；记录本身按 RecordTTL（默认 0 = 永不）另行过期。
func TestCleanupExpired_ArtifactsExpireRecordRetained(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sm := capacity.NewStorageManager(filepath.Join(root, "cap"), 16<<20, nil, testLogger())
	cfg := actionsTestConfig()
	cfg.TaskTTL = time.Second
	cfg.RecordTTL = 0 // 永不删除记录
	mgr, _ := newCloudTestManager(t, root, sm, cfg)

	task, err := mgr.CreateTask("url", "https://example.com/s/EXAMPLE-REC-1", "r.bin", 1024, "",
		TaskParams{Save: true})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	// 造产物 + 终态 + 过期。
	dir := mgr.TaskDirFor(task.Owner, task.ID)
	if dir == "" {
		t.Skip("租户目录不可用")
	}
	if werr := writeFileForTest(filepath.Join(dir, task.Filename), 1024); werr != nil {
		t.Fatalf("产物: %v", werr)
	}
	mgr.mu.Lock()
	task.Status = "completed"
	task.DownloadDone = true
	task.UpdatedAt = time.Now().Add(-2 * time.Second)
	mgr.mu.Unlock()

	if n := mgr.cleanupExpiredOnce(); n != 1 {
		t.Fatalf("应清理 1 条产物，got %d", n)
	}
	cur, ok := mgr.SnapshotTask(task.ID, "")
	if !ok {
		t.Fatal("产物过期后记录必须保留")
	}
	if !cur.ArtifactsRemoved || cur.ArtifactsRemovedAt.IsZero() {
		t.Fatalf("记录应标记 artifacts_removed，got %+v", cur)
	}
	if _, serr := statFile(filepath.Join(dir, task.Filename)); serr == nil {
		t.Fatal("产物文件应已删除")
	}
	// 再次清理（已清产物、RecordTTL=0）⇒ 不得删除记录。
	if n := mgr.cleanupExpiredOnce(); n != 0 {
		t.Fatalf("RecordTTL=0 时不得再清理，got %d", n)
	}
	if _, ok := mgr.SnapshotTask(task.ID, ""); !ok {
		t.Fatal("记录必须长期保留（RecordTTL=0）")
	}
}

// TestCleanupExpired_RecordExpiresAfterArtifacts 锁定：RecordTTL>0 且在产物清理后到期才删记录。
func TestCleanupExpired_RecordExpiresAfterArtifacts(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sm := capacity.NewStorageManager(filepath.Join(root, "cap"), 16<<20, nil, testLogger())
	cfg := actionsTestConfig()
	cfg.TaskTTL = time.Second
	cfg.RecordTTL = time.Second
	mgr, _ := newCloudTestManager(t, root, sm, cfg)

	task, err := mgr.CreateTask("url", "https://example.com/s/EXAMPLE-REC-2", "r2.bin", 1024, "",
		TaskParams{Save: true})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	mgr.mu.Lock()
	task.Status = "completed"
	task.DownloadDone = true
	task.UpdatedAt = time.Now().Add(-2 * time.Second)
	mgr.mu.Unlock()
	mgr.cleanupExpiredOnce() // 第一轮：只清产物
	if cur, ok := mgr.SnapshotTask(task.ID, ""); !ok || !cur.ArtifactsRemoved {
		t.Fatalf("首轮应只清产物并保留记录，ok=%v", ok)
	}
	// 把产物清理时刻提前到超过 RecordTTL ⇒ 第二轮删记录。
	mgr.mu.Lock()
	cur := mgr.tasks[task.ID]
	cur.ArtifactsRemovedAt = time.Now().Add(-2 * time.Second)
	cur.UpdatedAt = time.Now().Add(-2 * time.Second)
	mgr.mu.Unlock()
	if n := mgr.cleanupExpiredOnce(); n != 1 {
		t.Fatalf("记录到期应清理 1 条，got %d", n)
	}
	if _, ok := mgr.SnapshotTask(task.ID, ""); ok {
		t.Fatal("记录到期后应被删除")
	}
}

// writeFileForTest / statFile 是本地小助手（避免依赖其它测试文件的私有 helper）。
func writeFileForTest(path string, size int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, make([]byte, size), 0o644)
}

func statFile(path string) (os.FileInfo, error) { return os.Stat(path) }

// TestPlanTaskActions_ArtifactsRemoved 锁定：产物已清理的记录只剩「换链接重下」可用。
func TestPlanTaskActions_ArtifactsRemoved(t *testing.T) {
	t.Parallel()
	task := &CloudTask{ID: "t1", Status: "completed", DownloadDone: true, ArtifactsRemoved: true}
	plan := PlanTaskActions(task)
	if len(plan) != 1 || plan[0].Action != TaskActionRetryFromURL {
		t.Fatalf("产物已清理时只应提供 retry_from_url，got %+v", plan)
	}
}
