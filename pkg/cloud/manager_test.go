// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloud

// 「有意保留」语义前提集中说明（登记于 docs/testing/virtual-time-conversions.md）：
// 仅字节 5ms、20ms 采样、超时 500ms、服务端挂住 2s——全部是「制造并发/超时
// 下测」的 fixture 前提，用于验证节奏/超时/挂起语义而非等待终态，删除即是
// 删除被测前提。逐条理由见文件内各测试旁注释。
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cloudfilename"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

func TestCloudTask_JSONRoundTrip(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	task := &CloudTask{
		ID:         "test-id-123",
		URL:        "https://example.com/file.zip",
		Method:     "url",
		Filename:   "file.zip",
		Status:     "pending",
		TotalSize:  1024,
		Downloaded: 0,
		Checksum:   "abc123",
		ETag:       `"686897696a7c876b7e"`,
		Error:      "",
		CreatedAt:  time.Now().Truncate(time.Second),
		UpdatedAt:  time.Now().Truncate(time.Second),
		ExpiresAt:  time.Now().Add(24 * time.Hour).Truncate(time.Second),
	}

	data, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}

	var restored CloudTask
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}

	if restored.ID != task.ID {
		t.Fatalf("expected ID %q, got %q", task.ID, restored.ID)
	}
	if restored.URL != task.URL {
		t.Fatalf("expected URL %q, got %q", task.URL, restored.URL)
	}
	if restored.Method != task.Method {
		t.Fatalf("expected Method %q, got %q", task.Method, restored.Method)
	}
	if restored.Filename != task.Filename {
		t.Fatalf("expected Filename %q, got %q", task.Filename, restored.Filename)
	}
	if restored.Status != task.Status {
		t.Fatalf("expected Status %q, got %q", task.Status, restored.Status)
	}
	if restored.TotalSize != task.TotalSize {
		t.Fatalf("expected TotalSize %d, got %d", task.TotalSize, restored.TotalSize)
	}
	if restored.Downloaded != task.Downloaded {
		t.Fatalf("expected Downloaded %d, got %d", task.Downloaded, restored.Downloaded)
	}
	if restored.Checksum != task.Checksum {
		t.Fatalf("expected Checksum %q, got %q", task.Checksum, restored.Checksum)
	}
	if restored.ETag != task.ETag {
		t.Fatalf("expected ETag %q, got %q", task.ETag, restored.ETag)
	}
	if restored.Error != task.Error {
		t.Fatalf("expected Error %q, got %q", task.Error, restored.Error)
	}
	if !restored.CreatedAt.Equal(task.CreatedAt) {
		t.Fatalf("expected CreatedAt %v, got %v", task.CreatedAt, restored.CreatedAt)
	}
	if !restored.UpdatedAt.Equal(task.UpdatedAt) {
		t.Fatalf("expected UpdatedAt %v, got %v", task.UpdatedAt, restored.UpdatedAt)
	}
	if !restored.ExpiresAt.Equal(task.ExpiresAt) {
		t.Fatalf("expected ExpiresAt %v, got %v", task.ExpiresAt, restored.ExpiresAt)
	}
}

func TestCloudDownloadManager_CreateTask(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	task, err := mgr.CreateTask("url", "https://example.com/file.zip", "file.zip", 1024, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	if task.ID == "" {
		t.Fatal("expected non-empty task ID")
	}
	if task.Status != "pending" {
		t.Fatalf("expected status 'pending', got %q", task.Status)
	}
	if task.Method != "url" {
		t.Fatalf("expected method 'url', got %q", task.Method)
	}
}

func TestCloudDownloadManager_CreateTaskReservesStorage(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 100, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	_, err := mgr.CreateTask("url", "https://example.com/file.zip", "file.zip", 200, "", TaskParams{Save: true})
	if err != capacity.ErrStorageFull {
		t.Fatalf("expected capacity.ErrStorageFull, got %v", err)
	}
}

func TestCloudDownloadManager_GetTask(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	task, _ := mgr.CreateTask("url", "https://example.com/file.zip", "file.zip", 1024, "", TaskParams{Save: true})

	got, ok := mgr.GetTask(task.ID, "")
	if !ok {
		t.Fatal("expected to find task")
	}
	if got.ID != task.ID {
		t.Fatalf("expected ID %q, got %q", task.ID, got.ID)
	}
}

func TestCloudDownloadManager_GetTaskMissing(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	_, ok := mgr.GetTask("nonexistent", "")
	if ok {
		t.Fatal("expected false for missing task")
	}
}

func TestCloudDownloadManager_ListTasks(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	mgr.CreateTask("url", "https://example.com/a.zip", "a.zip", 100, "", TaskParams{Save: true})
	mgr.CreateTask("url", "https://example.com/b.zip", "b.zip", 200, "", TaskParams{Save: true})

	tasks, _ := mgr.ListTasks("", -1, 0, "")
	if len(tasks) != 2 {
		t.Fatalf("expected 2 tasks, got %d", len(tasks))
	}
}

func TestCloudDownloadManager_ListTasksFilterByStatus(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	t1, _ := mgr.CreateTask("url", "https://example.com/a.zip", "a.zip", 100, "", TaskParams{Save: true})
	t2, _ := mgr.CreateTask("url", "https://example.com/b.zip", "b.zip", 200, "", TaskParams{Save: true})
	mgr.mu.Lock()
	t1.Status = "completed"
	t2.Status = "failed"
	mgr.mu.Unlock()

	completed, _ := mgr.ListTasks("completed", -1, 0, "")
	if len(completed) != 1 {
		t.Fatalf("expected 1 completed task, got %d", len(completed))
	}
	failed, _ := mgr.ListTasks("failed", -1, 0, "")
	if len(failed) != 1 {
		t.Fatalf("expected 1 failed task, got %d", len(failed))
	}
}

func TestCloudDownloadManager_CancelTask(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	task, _ := mgr.CreateTask("url", "https://example.com/file.zip", "file.zip", 1024, "", TaskParams{Save: true})
	mgr.mu.Lock()
	task.Status = "downloading"
	mgr.mu.Unlock()

	err := mgr.CancelTask(task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "cancelled" {
		t.Fatalf("expected status 'cancelled', got %q", task.Status)
	}
}

func TestCloudDownloadManager_CancelTaskInvalidStatus(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	task, _ := mgr.CreateTask("url", "https://example.com/file.zip", "file.zip", 1024, "", TaskParams{Save: true})
	mgr.mu.Lock()
	task.Status = "completed"
	mgr.mu.Unlock()

	err := mgr.CancelTask(task.ID, "")
	if err == nil {
		t.Fatal("expected error when cancelling completed task")
	}
}

func TestCloudDownloadManager_DeleteTask(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	task, _ := mgr.CreateTask("url", "https://example.com/file.zip", "file.zip", 1024, "", TaskParams{Save: true})
	mgr.mu.Lock()
	task.Status = "completed"
	mgr.mu.Unlock()

	// 创建云端文件
	cloudDir := filepath.Join(mgr.CloudDirFor(""), task.ID)
	os.MkdirAll(cloudDir, 0755)
	os.WriteFile(filepath.Join(cloudDir, "file.zip"), []byte("data"), 0644)

	err := mgr.DeleteTask(task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	_, ok := mgr.GetTask(task.ID, "")
	if ok {
		t.Fatal("expected task to be deleted")
	}
	// M2：删除必须同步置 task.Status=cancelled——transferTaskAborted 在任务已从 map 删除后
	// 靠该字段判定中止转存（防孤儿写卷）。不置则删除期间转存照写目标卷。
	if task.Status != "cancelled" {
		t.Fatalf("M2: DeleteTask 应置 task.Status=cancelled，got %q", task.Status)
	}
}

func TestCloudDownloadManager_TaskPersistence(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	task, _ := mgr.CreateTask("url", "https://example.com/file.zip", "file.zip", 1024, "", TaskParams{Save: true})

	// 验证持久化文件存在
	taskFile := filepath.Join(mgr.PersistDirFor(""), task.ID+".json")
	if _, err := os.Stat(taskFile); err != nil {
		t.Fatalf("expected task file %s to exist: %v", taskFile, err)
	}
}

func TestCloudDownloadManager_RecoverTasks(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr1, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())

	// 创建两个任务并置为 completed（避免恢复时触发 pending 任务重启下载）
	t1, _ := mgr1.CreateTask("url", "https://example.com/a.zip", "a.zip", 100, "", TaskParams{Save: true})
	t2, _ := mgr1.CreateTask("url", "https://example.com/b.zip", "b.zip", 200, "", TaskParams{Save: true})
	mgr1.mu.Lock()
	t1.Status = "completed"
	t2.Status = "completed"
	mgr1.mu.Unlock()
	mgr1.saveTask(t1)
	mgr1.saveTask(t2)
	mgr1.Close() // 关闭 mgr1 的 flushLoop/cleanupExpired 后台 goroutine，避免与新 mgr 的清理逻辑交叉

	// 新建一个 manager 模拟重启
	mgr2, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	mgr2.Close()
	tasks, _ := mgr2.ListTasks("", -1, 0, "")
	if len(tasks) != 2 {
		t.Fatalf("expected 2 recovered tasks, got %d", len(tasks))
	}
}

func defaultCloudDownloadConfig() *CloudDownloadConfig {
	return &CloudDownloadConfig{
		SyncThreshold: 20 * 1024 * 1024, // 20 MiB
		MaxConcurrent: 3,
		TaskTTL:       24 * time.Hour,
		FailedTaskTTL: 1 * time.Hour,
		AllowPrivate:  true,
	}
}

func TestCloudDownloadManager_URLDedup(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	// 第一次创建
	task1, err := mgr.CreateTask("url", "https://example.com/same.zip", "same.zip", 100, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}

	// 第二次创建相同 URL → 应返回已有任务
	task2, err := mgr.CreateTask("url", "https://example.com/same.zip", "same.zip", 100, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	if task2.ID != task1.ID {
		t.Fatalf("expected same task ID for dedup, got %q vs %q", task1.ID, task2.ID)
	}

	// 不同 URL 应创建新任务
	task3, err := mgr.CreateTask("url", "https://example.com/different.zip", "different.zip", 100, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	if task3.ID == task1.ID {
		t.Fatal("expected different task ID for different URL")
	}
}

// TestCloudDownloadManager_URLDedupRevivesFailedAndCancelled 锁定 2026-11-26 语义：
// 同 URL 重提命中 failed/cancelled ⇒ **复活同一任务**（保留进度），不再新建从 0 重下。
func TestCloudDownloadManager_URLDedupRevivesFailedAndCancelled(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	// 创建失败任务
	task1, _ := mgr.CreateTask("url", "https://example.com/retry.zip", "retry.zip", 100, "", TaskParams{Save: true})
	mgr.mu.Lock()
	task1.Status = "failed"
	mgr.mu.Unlock()

	// 相同 URL 的失败任务应允许重新创建
	task2, err := mgr.CreateTask("url", "https://example.com/retry.zip", "retry.zip", 100, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	if task2.ID != task1.ID {
		t.Fatalf("failed 任务应被复活复用（id=%s），实际新建 %s", task1.ID, task2.ID)
	}
	if task2.Status != "pending" {
		t.Fatalf("复活后应为 pending，实际 %q", task2.Status)
	}

	// 取消任务同理
	mgr.mu.Lock()
	task2.Status = "cancelled"
	mgr.mu.Unlock()
	task3, err := mgr.CreateTask("url", "https://example.com/retry.zip", "retry.zip", 100, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	if task3.ID != task2.ID {
		t.Fatalf("cancelled 任务应被复活复用（id=%s），实际新建 %s", task2.ID, task3.ID)
	}
	if task3.Status != "pending" {
		t.Fatalf("复活后应为 pending，实际 %q", task3.Status)
	}
}

func TestCloudDownloadManager_DeleteTaskCleansUpAll(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, env := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())

	task, _ := mgr.CreateTask("url", "https://example.com/cleanup.zip", "cleanup.zip", 100, "", TaskParams{Save: true})
	mgr.mu.Lock()
	task.Status = "completed"
	task.Checksum = "abc123"
	mgr.mu.Unlock()

	// 创建云端文件（新布局 anonymous/cloud/<taskID>/）
	cloudDir := filepath.Join(mgr.CloudDirFor(""), task.ID)
	os.MkdirAll(cloudDir, 0755)
	os.WriteFile(filepath.Join(cloudDir, "cleanup.zip"), []byte("test data"), 0644)

	// 写入 checksum（per-tenant store + 相对租户根 cloud/<taskID>/<file> key，与写端一致）
	cs := env.checksumStoreFor("")
	relKey := filepath.ToSlash(filepath.Join("cloud", task.ID, "cleanup.zip"))
	cs.Set(relKey, "abc123")

	// 验证存储使用量 > 0
	if sm.Usage() == 0 {
		t.Fatal("expected storage usage > 0 before delete")
	}

	// 删除任务
	if err := mgr.DeleteTask(task.ID, ""); err != nil {
		t.Fatal(err)
	}

	// 验证任务已删除
	_, ok := mgr.GetTask(task.ID, "")
	if ok {
		t.Fatal("expected task to be deleted")
	}

	// 验证云端文件已删除
	if _, err := os.Stat(filepath.Join(cloudDir, "cleanup.zip")); !os.IsNotExist(err) {
		t.Error("cloud file should be deleted")
	}
	if _, err := os.Stat(cloudDir); !os.IsNotExist(err) {
		t.Error("cloud task dir should be deleted")
	}

	// 验证持久化文件已删除
	persistFile := filepath.Join(mgr.PersistDirFor(""), task.ID+".json")
	if _, err := os.Stat(persistFile); !os.IsNotExist(err) {
		t.Error("persist file should be deleted")
	}

	// 验证存储空间已释放
	if sm.Usage() != 0 {
		t.Fatalf("expected storage usage=0 after delete, got %d", sm.Usage())
	}

	// 验证 checksum 已清理（per-tenant store + cloud/ 前缀 key）
	if _, ok := cs.Get(relKey); ok {
		t.Error("checksum should be deleted")
	}
}

func TestCloudDownloadManager_SubmitAndStart_Sync(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	content := []byte("hello sync download")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(content)))
		if _, err := w.Write(content); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold: 20 * 1024 * 1024,
		MaxConcurrent: 3,
		TaskTTL:       24 * time.Hour,
		FailedTaskTTL: 1 * time.Hour,
		AllowPrivate:  true,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr.Close)

	task, err := mgr.SubmitAndStart("url", srv.URL, "sync-test.bin", int64(len(content)), t.Context(), "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "completed" {
		t.Fatalf("expected status 'completed' for sync download, got %q", task.Status)
	}
	if task.Checksum == "" {
		t.Fatal("expected non-empty checksum")
	}
	if task.TotalSize != int64(len(content)) {
		t.Fatalf("expected size %d, got %d", len(content), task.TotalSize)
	}

	// 验证文件已下载
	destPath := filepath.Join(mgr.CloudDirFor(""), task.ID, "sync-test.bin")
	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(content) {
		t.Fatalf("expected %q, got %q", string(content), string(got))
	}
}

func TestCloudDownloadManager_SubmitAndStart_Async(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	// 体量只需**超过 SyncThreshold** 即可验证「异步路径被选中」，不必真传 30MB：
	// 全包 t.Parallel + -race 下 30MB 的 copy/落盘会把 10s（ScaleTimeout 后 ~40s）吃满，
	// 表现为「本机负载高时 40s 超时」的假阳性。降到 3MB（阈值 2MiB）后语义不变，I/O 降 10×。
	content := make([]byte, 3*1024*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(content)))
		if _, err := w.Write(content); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold: 2 * 1024 * 1024, // 3MiB > 2MiB ⇒ 仍走异步
		MaxConcurrent: 3,
		TaskTTL:       24 * time.Hour,
		AllowPrivate:  true,
		FailedTaskTTL: 1 * time.Hour,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr.Close)

	task, err := mgr.SubmitAndStart("url", srv.URL, "async-test.bin", int64(len(content)), t.Context(), "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	// 使用快照读取任务状态，避免 data race
	snapshot, _ := mgr.SnapshotTask(task.ID, "")
	initialStatus := snapshot.Status
	if initialStatus != "pending" && initialStatus != "downloading" {
		t.Fatalf("expected status 'pending' or 'downloading' for async download, got %q", initialStatus)
	}

	waitForAsyncCompletion(t, mgr, task.ID)
}

// waitForAsyncCompletion 轮询等待异步下载进入终态：completed 即成功返回，failed 立即报错、超时报错。
func waitForAsyncCompletion(t *testing.T, mgr *CloudDownloadManager, taskID string) {
	t.Helper()
	// 窗口用 testutil.ScaleTimeout：-race 构建下自动放大（全包 t.Parallel 的 CPU 抢占会让
	// 单用例从 4s 变成 28s+）；非 race 构建保持 10s，不放宽真实缺陷的检出。
	deadline := time.After(testutil.ScaleTimeout(10 * time.Second))
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-deadline:
			cur, _ := mgr.SnapshotTask(taskID, "")
			t.Fatalf("timeout waiting for async download to complete（最后状态 %q）", cur.Status)
		case <-ticker.C:
			cur, ok := mgr.SnapshotTask(taskID, "")
			if !ok {
				t.Fatal("task not found")
			}
			if cur.Status == "completed" {
				return
			}
			if cur.Status == "failed" {
				t.Fatalf("async download failed: %s", cur.Error)
			}
		}
	}
}

func TestCloudDownloadManager_SubmitAndStart_Dedup(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	// 使用阻塞服务器，让第一个任务停留在 downloading 状态
	blockCh := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "104857600") // 100MB
		w.WriteHeader(http.StatusOK)
		<-blockCh // 阻塞直到测试结束
	}))
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger()) // 1 GiB 上限
	cfg := &CloudDownloadConfig{
		SyncThreshold: 20 * 1024 * 1024,
		MaxConcurrent: 3,
		AllowPrivate:  true,
		TaskTTL:       24 * time.Hour,
		FailedTaskTTL: 1 * time.Hour,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	// 优雅关闭：先释放阻塞的 handler（close(blockCh)），再等待 goroutine 退出（mgr.Close()）。
	// Cleanup 按 LIFO 执行，后注册的 close(blockCh) 先于 mgr.Close() 执行。
	t.Cleanup(mgr.Close)
	t.Cleanup(func() { close(blockCh); srv.Close() })

	// 第一次提交（异步，让任务停留在 downloading 状态）
	task1, err := mgr.SubmitAndStart("url", srv.URL, "dedup.bin", 104857600, nil, "", TaskParams{Save: true})
	if err != nil {
		t.Fatalf("first submit: %v", err)
	}

	// 等待任务进入 downloading 状态（条件轮询：原固定 `for range 30 { sleep 10ms }` 在繁忙 CI
	// 上可能不够长，且失败时只会让后续断言报一个不相关的错）
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		cur, found := mgr.SnapshotTask(task1.ID, "")
		return found && cur.Status == "downloading"
	}, "task1 应进入 downloading")

	// 第二次提交相同 URL → 应返回已有任务（pending/downloading 去重）
	task2, err := mgr.SubmitAndStart("url", srv.URL, "dedup.bin", 104857600, nil, "", TaskParams{Save: true})
	if err != nil {
		t.Fatalf("second submit: %v", err)
	}
	if task2.ID != task1.ID {
		t.Fatalf("expected dedup ID %q, got %q", task1.ID, task2.ID)
	}
}

// TestCloudDownloadManager_SubmitAndStart_DedupPendingUsesRealObject 回归测试：
// CreateGroup 创建的任务停在 pending（尚无 goroutine），随后 SubmitAndStart 去重命中
// 该 pending 任务时必须用 m.tasks 中的真实对象启动。旧代码用 findByURL 的快照副本
// 启动，executeDownload 只写副本、真实对象永远停在 pending（findByURL 持续命中使
// 同 URL 无法再下载、任务卡死，直到进程重启自愈）。
func TestCloudDownloadManager_SubmitAndStart_DedupPendingUsesRealObject(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	content := []byte("dedup pending real object content")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(content)))
		_, _ = w.Write(content)
	}))
	defer srv.Close()

	dir := t.TempDir()
	// CreateTask 对未知大小任务预留 cloudReservePlaceholder（1 GiB），上限需大于该值
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold: 20 * 1024 * 1024,
		MaxConcurrent: 3,
		AllowPrivate:  true,
		TaskTTL:       24 * time.Hour,
		FailedTaskTTL: 1 * time.Hour,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr.Close)

	// 仅创建组（不启动），子任务停在 pending
	group, err := mgr.CreateGroup("g", []cloudfilename.Entry{{URL: srv.URL, Filename: "real.bin"}}, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	taskID := group.TaskIDs[0]

	// 对组内同一 URL 提交下载：去重命中 pending 任务，应启动真实对象
	task, err := mgr.SubmitAndStart("url", srv.URL, "real.bin", -1, nil, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	if task.ID != taskID {
		t.Fatalf("expected dedup to same task %q, got %q", taskID, task.ID)
	}

	// 等待真实对象离开 pending（旧 bug：真实对象永远停在 pending）。
	// 用 SnapshotTask 取快照副本读取，避免锁外读共享对象与 executeDownload 写状态竞争。
	// 注意：不把 downloading 当作失败——executeDownload 可能因 goroutine 调度/Race 延迟
	// 恰好停在中间态；只以 reached completed 为成功，failed/cancelled/超时 5s 为失败。
	var last string
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		realSnap, ok := mgr.SnapshotTask(taskID, "")
		if !ok {
			last = "<not found>"
			return false
		}
		last = realSnap.Status
		switch realSnap.Status {
		case "pending", "downloading":
			return false
		case "completed":
			return true
		default:
			t.Fatalf("real task %s reached %q instead of completed: %s", taskID, realSnap.Status, realSnap.Error)
			return false // 未知中间态继续等（超时经由 WaitFor 带最后观测报错），终态直接 Fatal
		}
	}, func() string {
		return fmt.Sprintf("real task %s never reached completed (dedup goroutine ran on a snapshot copy), last=%s", taskID, last)
	})
}

func TestCloudDownloadManager_CancelStopsDownload(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	// 模拟慢速下载：服务端阻塞不发送数据，等待取消
	blockCh := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "104857600") // 100MB
		w.WriteHeader(http.StatusOK)
		<-blockCh // 阻塞直到测试结束
	}))
	defer func() {
		close(blockCh)
		srv.Close()
	}()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold: 20 * 1024 * 1024,
		AllowPrivate:  true,
		MaxConcurrent: 3,
		TaskTTL:       24 * time.Hour,
		FailedTaskTTL: 1 * time.Hour,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr.Close)

	task, _ := mgr.SubmitAndStart("url", srv.URL, "cancel-test.bin", 104857600, nil, "", TaskParams{Save: true}) // nil context = async
	// 等待进入 downloading 状态
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		var found bool
		task, found = mgr.SnapshotTask(task.ID, "")
		return found && task.Status == "downloading"
	}, "任务应进入 downloading")

	// 取消任务
	if err := mgr.CancelTask(task.ID, ""); err != nil {
		t.Fatal(err)
	}
	// 验证下载 goroutine 真正退出（running 标记清除），而非仅 CancelTask API 返回成功。
	// 超时取 30s：waitTaskStopped 是**事件驱动**（runningDone channel），成功路径零等待；
	// 但满载 CI 上 goroutine 观察到取消并把退出路径跑完可能超过旧的 2s 预算（实测 flake）。
	if !mgr.waitTaskStopped(task.ID, 30*time.Second) {
		t.Fatal("download goroutine did not stop after cancel")
	}
}

// TestCloudDownloadManager_CancelCleansUpTaskDir 回归测试：取消下载后任务目录
// （含 .partial）必须被清理。旧代码只删最终文件，.partial 残留但存储账本已释放
// 归零，磁盘占用不被记账，可累计突破 max_storage_bytes 配额。
// TestCloudDownloadManager_CancelKeepsTaskDirForResume 锁定 2026-11-26 语义：
// **取消 = 中断**——保留 `.partial` 断点（retry_download 才能续传），不删文件、不归还配额；
// 文件删除只由 DELETE 任务（或过期清理）负责。
func TestCloudDownloadManager_CancelKeepsTaskDirForResume(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	// 服务端写入少量数据（使 .partial 落盘）后阻塞，等待取消
	blockCh := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "104857600") // 100MB
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("some partial data"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-blockCh
	}))
	t.Cleanup(func() {
		close(blockCh)
		srv.Close()
	})

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold: 20 * 1024 * 1024,
		MaxConcurrent: 3,
		AllowPrivate:  true,
		TaskTTL:       24 * time.Hour,
		FailedTaskTTL: 1 * time.Hour,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr.Close)

	task, submitErr := mgr.SubmitAndStart("url", srv.URL, "cancel.bin", 104857600, nil, "", TaskParams{Save: true})
	if submitErr != nil {
		t.Fatal(submitErr)
	}

	// 等待 .partial 文件出现（确认下载已开始写盘）
	taskDir := filepath.Join(mgr.CloudDirFor(""), task.ID)
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		_, statErr := os.Stat(filepath.Join(taskDir, "cancel.bin.partial"))
		return statErr == nil
	}, "expected partial file to be written before cancel")

	// 取消任务，等待下载 goroutine 完全退出（旧 goroutine 停止写盘）
	if cancelErr := mgr.CancelTask(task.ID, ""); cancelErr != nil {
		t.Fatal(cancelErr)
	}
	if !mgr.waitTaskStopped(task.ID, 30*time.Second) {
		t.Fatal("download goroutine did not stop after cancel")
	}

	// 断点必须保留（取消只是中断）：.partial 仍在，且任务状态为 cancelled。
	if _, statErr := os.Stat(filepath.Join(taskDir, "cancel.bin.partial")); statErr != nil {
		t.Fatalf("取消后 .partial 必须保留（否则 retry_download 无法续传）: %v", statErr)
	}
	snap, ok := mgr.SnapshotTask(task.ID, "")
	if !ok || snap.Status != "cancelled" {
		t.Fatalf("任务应为 cancelled，got %+v", snap)
	}
}

func TestCloudDownloadManager_RecoverRestartsDownloading(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	content := []byte("resume test content")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(content)))
		if _, err := w.Write(content); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold: 20 * 1024 * 1024,
		AllowPrivate:  true,
		MaxConcurrent: 3,
		TaskTTL:       24 * time.Hour,
		FailedTaskTTL: 1 * time.Hour,
	}

	// 创建 mgr1，创建任务，手动设置为 downloading 并持久化
	mgr1, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr1.Close)
	task, _ := mgr1.CreateTask("url", srv.URL, "resume.bin", int64(len(content)), "", TaskParams{Save: true})
	mgr1.mu.Lock()
	task.Status = "downloading"
	task.UpdatedAt = time.Now()
	mgr1.mu.Unlock()
	mgr1.saveTask(task)

	// 创建 mgr2 模拟重启，应自动恢复 downloading 任务
	mgr2, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr2.Close)

	// 等待恢复的任务完成
	deadline := time.After(testutil.ScaleTimeout(10 * time.Second))
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-deadline:
			t.Fatal("timeout waiting for recovered task to complete")
		case <-ticker.C:
			cur, ok := mgr2.SnapshotTask(task.ID, "")
			if !ok {
				t.Fatal("task not found")
			}
			if cur.Status == "completed" {
				return
			}
			if cur.Status == "failed" {
				t.Fatalf("recovered task failed: %s", cur.Error)
			}
		}
	}
}

func TestCloudCleanupExpiredOnce_ClearsCompleted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	cfg := defaultCloudDownloadConfig()
	cfg.TaskTTL = 1 * time.Millisecond
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr.Close)

	task, err := mgr.CreateTask("url", "https://example.com/file.zip", "file.zip", 1024, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	mgr.mu.Lock()
	task.Status = "completed"
	task.UpdatedAt = time.Now().Add(-time.Hour)
	mgr.mu.Unlock()
	mgr.markDirty(task.ID)
	mgr.flushDirty()

	cleaned := mgr.cleanupExpiredOnce()
	if cleaned == 0 {
		t.Error("expected 1 task's artifacts to be cleaned up")
	}
	// 2026-12-01 用户裁定：记录与产物保留期分离 —— 产物到期只删文件，
	// **记录保留**（标记 artifacts_removed，长期可查）；记录本身按 RecordTTL 另行过期。
	mgr.mu.Lock()
	cur, exists := mgr.tasks[task.ID]
	removed := cur != nil && cur.ArtifactsRemoved
	mgr.mu.Unlock()
	if !exists {
		t.Fatal("产物过期后任务记录必须保留")
	}
	if !removed {
		t.Fatal("记录应标记 artifacts_removed")
	}
}

// TestCloudCleanupExpiredOnce_DeletesChecksum 验证 cleanupExpiredOnce 清理过期任务时
// 同步删除 owner 作用域的 checksum（key 为 <owner>/<taskID>/<file>，ToSlash 归一）。
// 覆盖修复 F2 的清理路径（此前该路径用 filepath.Join，Windows 下反斜杠 key 删不中）。
func TestCloudCleanupExpiredOnce_DeletesChecksum(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	cfg := defaultCloudDownloadConfig()
	cfg.TaskTTL = 1 * time.Millisecond
	mgr, env := newCloudTestManager(t, dir, sm, cfg)

	task, err := mgr.CreateTask("url", "https://example.com/file.zip", "file.zip", 1024, "ak-A", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	mgr.mu.Lock()
	task.Status = "completed"
	task.UpdatedAt = time.Now().Add(-time.Hour)
	mgr.mu.Unlock()
	mgr.markDirty(task.ID)
	mgr.flushDirty()

	// 模拟写端落库（per-tenant store + 相对租户根 cloud/<taskID>/<file> key，与写端一致）
	cs := env.checksumStoreFor("ak-A")
	csKey := filepath.ToSlash(filepath.Join("cloud", task.ID, task.Filename))
	cs.Set(csKey, "abc123")
	if _, ok := cs.Get(csKey); !ok {
		t.Fatal("写端 checksum 应可读")
	}

	cleaned := mgr.cleanupExpiredOnce()
	if cleaned == 0 {
		t.Fatal("expected 1 task to be cleaned up")
	}
	if _, ok := cs.Get(csKey); ok {
		t.Error("过期任务清理后 checksum 应被删除（per-tenant store key）")
	}
}

func TestCloudCleanupExpiredOnce_SkipsRunning(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	cfg := defaultCloudDownloadConfig()
	cfg.TaskTTL = 1 * time.Millisecond
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr.Close)

	task, err := mgr.CreateTask("url", "https://example.com/file.zip", "file.zip", 1024, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	mgr.mu.Lock()
	task.Status = "downloading"
	mgr.mu.Unlock()

	cleaned := mgr.cleanupExpiredOnce()
	if cleaned != 0 {
		t.Errorf("expected 0 cleanup for downloading task, got %d", cleaned)
	}
	mgr.mu.Lock()
	_, exists := mgr.tasks[task.ID]
	mgr.mu.Unlock()
	if !exists {
		t.Error("expected downloading task to persist after cleanupExpiredOnce")
	}
}

func TestCloudFlushDirty_PersistsTasks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	cfg := defaultCloudDownloadConfig()
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr.Close)

	task, err := mgr.CreateTask("url", "https://example.com/file.zip", "file.zip", 1024, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}

	mgr.markDirty(task.ID)
	mgr.flushDirty()

	taskPath := filepath.Join(mgr.PersistDirFor(""), task.ID+".json")
	if _, err := os.Stat(taskPath); os.IsNotExist(err) {
		t.Error("expected task persistence file after flushDirty")
	}
}

func TestCloudFlushNow_TriggersFlush(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	cfg := defaultCloudDownloadConfig()
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr.Close)

	task, err := mgr.CreateTask("url", "https://example.com/file.zip", "file.zip", 1024, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}

	mgr.markDirty(task.ID)
	mgr.FlushNow()

	taskPath := filepath.Join(mgr.PersistDirFor(""), task.ID+".json")
	if _, err := os.Stat(taskPath); os.IsNotExist(err) {
		t.Error("expected task persistence file after FlushNow")
	}
}

func TestCloudDownloadManager_DeleteTaskCleansAndReleases(t *testing.T) {
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	task := &CloudTask{
		ID:           "cloud-test-1",
		URL:          "https://example.com/file.txt",
		Status:       "completed",
		Filename:     "file.txt",
		TotalSize:    1000,
		ReservedSize: 1000, // ReservedSize 是存储账本的权威字段，删除时按它释放
		Checksum:     "abc123",
	}
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	taskDir := filepath.Join(mgr.CloudDirFor(""), task.ID)
	os.MkdirAll(taskDir, 0755)
	os.WriteFile(filepath.Join(taskDir, task.Filename), []byte("test"), 0644)
	mgr.storage.TryReserveCloud(1000)

	if err := mgr.DeleteTask(task.ID, ""); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(taskDir); !os.IsNotExist(err) {
		t.Error("task dir should be deleted")
	}

	// 直接查真实账本（sm）而非领域窄接口：UsageByCategory 是装配层的容量分类观察口，
	// 不在领域声明的窄接口上。
	usage := sm.UsageByCategory()
	if usage[capacity.CategoryCloud] != 0 {
		t.Errorf("expected cloud size 0, got %d", usage[capacity.CategoryCloud])
	}
}

func TestCloudDownloadManager_ClientDisconnectDownloadContinues(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	content := []byte("client disconnect async retry test")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(content)))
		w.WriteHeader(http.StatusOK)
		for i := range content {
			if _, err := w.Write(content[i : i+1]); err != nil {
				return
			}
			// 有意占位（非等待状态）：让响应体**逐字节缓慢到达**，复现「客户端中途断开 + 异步重试」。
			// 换成条件等待会失去「慢速流」这一前提，故保留（残余清单登记项）。
			time.Sleep(5 * time.Millisecond)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold: 20 * 1024 * 1024,
		MaxConcurrent: 3,
		TaskTTL:       24 * time.Hour,
		FailedTaskTTL: 1 * time.Hour,
		AllowPrivate:  true,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(func() { mgr.Close() })

	ctx, cancel := context.WithCancel(t.Context())

	task, _ := mgr.SubmitAndStart("url", srv.URL, "disconnect.bin", int64(len(content)), ctx, "", TaskParams{Save: true})

	cancel()

	deadline := time.After(15 * time.Second)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-deadline:
			cur, _ := mgr.SnapshotTask(task.ID, "")
			t.Fatalf("timeout waiting for async retry: status=%s, error=%s", cur.Status, cur.Error)
		case <-ticker.C:
			cur, _ := mgr.SnapshotTask(task.ID, "")
			if cur.Status == "completed" {
				return
			}
			if cur.Status == "failed" {
				t.Fatalf("async retry failed: %s", cur.Error)
			}
		}
	}
}

func TestCloudDownloadManager_ConcurrentSemaphoreLimit(t *testing.T) {
	blockCh := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "104857600")
		w.WriteHeader(http.StatusOK)
		<-blockCh
	}))

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold: 20 * 1024 * 1024,
		MaxConcurrent: 2,
		TaskTTL:       24 * time.Hour,
		FailedTaskTTL: 1 * time.Hour,
		AllowPrivate:  true,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr.Close)

	task1, _ := mgr.SubmitAndStart("url", srv.URL+"?1", "block1.bin", 104857600, nil, "", TaskParams{Save: true})
	task2, _ := mgr.SubmitAndStart("url", srv.URL+"?2", "block2.bin", 104857600, nil, "", TaskParams{Save: true})
	task3, _ := mgr.SubmitAndStart("url", srv.URL+"?3", "block3.bin", 104857600, nil, "", TaskParams{Save: true})

	allTasks := []*CloudTask{task1, task2, task3}
	// defer 先于 t.Cleanup 执行：先取消阻塞任务再释放 blockCh，使 goroutine 自然退出
	defer func() {
		for _, t := range allTasks {
			mgr.CancelTask(t.ID, "")
		}
		close(blockCh)
		srv.Close()
	}()

	// 等任意 2 个任务进入 downloading（条件轮询；原为手写 deadline + select + sleep）
	countDownloading := func() int {
		n := 0
		for _, tk := range allTasks {
			if s, _ := mgr.SnapshotTask(tk.ID, ""); s.Status == "downloading" {
				n++
			}
		}
		return n
	}
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool { return countDownloading() >= 2 },
		"timeout waiting for 2 tasks to start downloading")

	// 采样断言「并发数始终不超过上限」：这是对**不变量**的连续观测，没有可等待的终点事件，
	// 故保留采样间隔（有意占位）。相比原先「固定 10 轮」的写法，这里改为观测满 2s 或所有任务
	// 都离开 downloading 为止，既不做无谓加长，也不因机器快慢而改变观测窗口。
	sampled := 0
	for start := time.Now(); time.Since(start) < 2*time.Second; {
		if n := countDownloading(); n > 2 {
			t.Errorf("并发数超过限制: %d > 2", n)
		}
		if countDownloading() == 0 {
			break
		}
		sampled++
		time.Sleep(20 * time.Millisecond)
	}
	t.Logf("并发限制正常: 采样 %d 次，始终不超过 2 个 downloading", sampled)
}

func TestCloudDownloadManager_MetricsTracking(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	content := []byte("metrics test")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(content)))
		if _, err := w.Write(content); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold: 20 * 1024 * 1024,
		MaxConcurrent: 3,
		TaskTTL:       24 * time.Hour,
		FailedTaskTTL: 1 * time.Hour,
		AllowPrivate:  true,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(func() { mgr.Close() })

	task, err := mgr.SubmitAndStart("url", srv.URL, "metrics.bin", int64(len(content)), t.Context(), "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}

	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		cur, _ := mgr.SnapshotTask(task.ID, "")
		return cur.Status == "completed"
	}, "等待下载完成后再断言指标")

	if mgr.metrics.TasksCreated.Load() < 1 {
		t.Errorf("TasksCreated should be >= 1, got %d", mgr.metrics.TasksCreated.Load())
	}
	if mgr.metrics.TasksCompleted.Load() < 1 {
		t.Errorf("TasksCompleted should be >= 1, got %d", mgr.metrics.TasksCompleted.Load())
	}
	if mgr.metrics.BytesDownloaded.Load() < 1 {
		t.Errorf("BytesDownloaded should be >= 1, got %d", mgr.metrics.BytesDownloaded.Load())
	}
}

// --- 可靠性：重试 / 超时 / 排队取消 / 存储账本 / 续传 ---

func TestCloudDownloadManager_RetryOnTransientFailure(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	var attempts atomic.Int32
	content := []byte("retry success content")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Write(content)
	}))
	defer srv.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold: 1,
		MaxConcurrent: 3,
		TaskTTL:       time.Hour,
		FailedTaskTTL: time.Hour,
		AllowPrivate:  true,
		MaxRetries:    5,
		RetryDelay:    10 * time.Millisecond,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(func() { mgr.Close() })

	task, err := mgr.SubmitAndStart("url", srv.URL, "retry.bin", -1, nil, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}

	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		cur, ok := mgr.SnapshotTask(task.ID, "")
		if !ok {
			t.Fatal("task not found")
		}
		if cur.Status == "failed" {
			t.Fatalf("task failed: %s", cur.Error)
		}
		return cur.Status == "completed"
	}, "等待重试后下载完成")

	if attempts.Load() < 3 {
		t.Fatalf("expected >=3 attempts, got %d", attempts.Load())
	}
	if mgr.metrics.TasksRetried.Load() < 2 {
		t.Fatalf("expected TasksRetried >= 2, got %d", mgr.metrics.TasksRetried.Load())
	}
}

func TestCloudDownloadManager_TimeoutThenSuccess(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	var attempts atomic.Int32
	content := []byte("slow then fast content")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			// 有意占位：首轮故意超过 DownloadTimeout（100ms），验证超时后重试成功。
			time.Sleep(500 * time.Millisecond)
		}
		w.Write(content)
	}))
	defer srv.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold:   1,
		MaxConcurrent:   3,
		TaskTTL:         time.Hour,
		FailedTaskTTL:   time.Hour,
		AllowPrivate:    true,
		DownloadTimeout: 100 * time.Millisecond,
		MaxRetries:      3,
		RetryDelay:      10 * time.Millisecond,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(func() { mgr.Close() })

	task, err := mgr.SubmitAndStart("url", srv.URL, "timeout-retry.bin", -1, nil, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}

	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		cur, _ := mgr.SnapshotTask(task.ID, "")
		if cur.Status == "failed" {
			t.Fatalf("task failed: %s", cur.Error)
		}
		return cur.Status == "completed"
	}, "等待超时重试后下载完成")

	if attempts.Load() < 2 {
		t.Fatalf("expected >=2 attempts, got %d", attempts.Load())
	}
}

func TestCloudDownloadManager_QueuedTaskCancellable(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	blockCh := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "104857600")
		w.WriteHeader(http.StatusOK)
		<-blockCh // 阻塞第一个任务，占满唯一并发槽
	}))
	t.Cleanup(func() {
		srv.Close()
	})

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold: 20 * 1024 * 1024,
		MaxConcurrent: 1,
		TaskTTL:       time.Hour,
		FailedTaskTTL: time.Hour,
		AllowPrivate:  true,
		MaxRetries:    1,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(func() { mgr.Close() })

	task1, err := mgr.SubmitAndStart("url", srv.URL, "block.bin", 104857600, nil, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	// 等待 task1 进入 downloading
	waitStatus(t, mgr, task1.ID, "downloading")

	// 第二个任务排队（唯一并发槽被占）
	task2, err := mgr.SubmitAndStart("url", srv.URL+"/queued", "queued.bin", -1, nil, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	// 无需固定等待：上一步已用 waitStatus 确认 task1 处于 downloading（并发上限 1），
	// 此刻 task2 必然还在排队——固定 sleep 只会白等，还会掩盖「并发上限失效」的真实竞态。
	if cur, _ := mgr.SnapshotTask(task2.ID, ""); cur.Status != "pending" {
		t.Fatalf("expected queued task to be pending, got %q", cur.Status)
	}

	// 排队任务应可取消
	if err := mgr.CancelTask(task2.ID, ""); err != nil {
		t.Fatal(err)
	}
	if cur, _ := mgr.SnapshotTask(task2.ID, ""); cur.Status != "cancelled" {
		t.Fatalf("expected queued task to be cancelled, got %q", cur.Status)
	}

	// Close 应能及时返回（优雅关闭不取消任务，需先释放阻塞 goroutine）
	close(blockCh) // 释放阻塞的下载 handler，使下载 goroutine 自然退出
	waitTaskDone(t, mgr, task1.ID)
	done := make(chan struct{})
	go func() {
		mgr.Close()
		close(done)
	}()
	// 同上：-race 下调度延迟可达数十秒，5s 会把"慢"误报成"泄漏"（非 race 仍是 5s）。
	select {
	case <-done:
	case <-time.After(testutil.ScaleTimeout(5 * time.Second)):
		t.Fatal("Close() hung: download goroutine leaked")
	}
}

func waitStatus(t *testing.T, mgr *CloudDownloadManager, id, want string) {
	t.Helper()
	var last string
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		cur, ok := mgr.SnapshotTask(id, "")
		if !ok {
			last = "<not found>"
			return false
		}
		last = cur.Status
		return cur.Status == want
	}, func() string {
		return fmt.Sprintf("等待任务 %s 状态 %q 超时，最后观测 %q", id, want, last)
	})
}

func waitTaskDone(t *testing.T, mgr *CloudDownloadManager, id string) {
	t.Helper()
	var last string
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		cur, ok := mgr.SnapshotTask(id, "")
		if !ok {
			t.Fatalf("task %s not found", id)
		}
		last = cur.Status
		switch cur.Status {
		case "completed", "failed", "cancelled":
			return true
		default:
			return false
		}
	}, func() string { return fmt.Sprintf("等待任务 %s 终态超时，最后观测 %q", id, last) })
}

func TestCloudDownloadManager_StorageAccountingNoLeak(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	content := []byte("small unknown-size file")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(content)
	}))
	defer srv.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, &CloudDownloadConfig{
		SyncThreshold: 1,
		MaxConcurrent: 3,
		TaskTTL:       time.Hour,
		FailedTaskTTL: time.Hour,
		AllowPrivate:  true,
	})
	t.Cleanup(func() { mgr.Close() })

	task, err := mgr.SubmitAndStart("url", srv.URL, "a.bin", -1, nil, "", TaskParams{Save: true}) // 未知大小 → 1 GiB 占位
	if err != nil {
		t.Fatal(err)
	}
	waitTaskDone(t, mgr, task.ID)
	if cur, _ := mgr.SnapshotTask(task.ID, ""); cur.Status != "completed" {
		t.Fatalf("expected completed, got %q (%s)", cur.Status, cur.Error)
	}
	// 完成后账本应对齐实际大小，而不是泄漏 1 GiB 占位
	if usage := sm.UsageByCategory()[capacity.CategoryCloud]; usage != int64(len(content)) {
		t.Fatalf("expected cloud usage %d after completion, got %d", len(content), usage)
	}

	// 取消一个未知大小任务：占位立即回收
	t2, err := mgr.CreateTask("url", "https://example.com/cancel-unknown.bin", "c.bin", -1, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.CancelTask(t2.ID, ""); err != nil {
		t.Fatal(err)
	}
	if usage := sm.UsageByCategory()[capacity.CategoryCloud]; usage != int64(len(content)) {
		t.Fatalf("expected cloud usage %d after cancel, got %d", len(content), usage)
	}

	// 删除完成任务：占用归零
	if err := mgr.DeleteTask(task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if usage := sm.UsageByCategory()[capacity.CategoryCloud]; usage != 0 {
		t.Fatalf("expected cloud usage 0 after delete, got %d", usage)
	}
}

func TestCloudDownloadManager_FailedTaskKeepsPartialAndResumes(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	full := make([]byte, 1000)
	for i := range full {
		full[i] = byte(i % 251)
	}
	srv, sawRange := startPartialThenRangeSource(t, full)
	defer srv.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold:   1,
		MaxConcurrent:   1,
		TaskTTL:         time.Hour,
		FailedTaskTTL:   time.Hour,
		AllowPrivate:    true,
		DownloadTimeout: 300 * time.Millisecond,
		MaxRetries:      1, // 首次失败后不再自动重试，等待手动 resume
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(func() { mgr.Close() })

	task, err := mgr.SubmitAndStart("url", srv.URL, "resume.bin", -1, nil, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	waitTaskDone(t, mgr, task.ID)
	if cur, _ := mgr.SnapshotTask(task.ID, ""); cur.Status != "failed" {
		t.Fatalf("expected failed after first timeout, got %q (%s)", cur.Status, cur.Error)
	}

	// 失败后应保留 .partial（10 字节）供续传
	partialPath := filepath.Join(mgr.CloudDirFor(""), task.ID, "resume.bin.partial")
	fi, err := os.Stat(partialPath)
	if err != nil {
		t.Fatalf("expected partial file to be kept after failure: %v", err)
	}
	if fi.Size() != 10 {
		t.Fatalf("expected partial size 10, got %d", fi.Size())
	}

	// 手动续传：force=false 走 Range
	if err2 := mgr.ResumeTask(task.ID, false, ""); err2 != nil {
		t.Fatal(err2)
	}
	waitTaskDone(t, mgr, task.ID)
	if cur, _ := mgr.SnapshotTask(task.ID, ""); cur.Status != "completed" {
		t.Fatalf("expected completed after resume, got %q (%s)", cur.Status, cur.Error)
	}
	if !sawRange.Load() {
		t.Fatal("expected Range header on resume request")
	}
	dest := filepath.Join(mgr.CloudDirFor(""), task.ID, "resume.bin")
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(full) {
		t.Fatal("resumed file content mismatch")
	}
	if usage := sm.UsageByCategory()[capacity.CategoryCloud]; usage != int64(len(full)) {
		t.Fatalf("expected cloud usage %d after resume, got %d", len(full), usage)
	}
}

// startPartialThenRangeSource 启动「首次只发 10 字节后挂住、之后处理 Range(206)」的测试源，
// 并记录是否收到过带 Range 的请求（续传路径确实生效的前提判据）。
func startPartialThenRangeSource(t *testing.T, full []byte) (*httptest.Server, *atomic.Bool) {
	t.Helper()
	var sawRange atomic.Bool
	var firstAttempt atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			if r.Header.Get("Range") != "bytes=10-" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sawRange.Store(true)
			w.Header().Set("Content-Range", "bytes 10-999/1000")
			w.WriteHeader(http.StatusPartialContent)
			w.Write(full[10:])
			return
		}
		if firstAttempt.CompareAndSwap(false, true) {
			// 首次：只发送 10 字节后停流，触发超时
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusOK)
			w.Write(full[:10])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			// 有意占位：模拟服务端把响应体挂住（超时/重试语义测试的前提）。
			time.Sleep(2 * time.Second)
			return
		}
		w.Write(full)
	}))
	t.Cleanup(srv.Close)
	return srv, &sawRange
}

func TestCloudDownloadManager_ResumeTaskForceTrueFullRedownload(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	full := []byte("force full redownload content")
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			t.Errorf("force resume must not send Range header")
		}
		requests.Add(1)
		w.Write(full)
	}))
	defer srv.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, &CloudDownloadConfig{
		SyncThreshold: 1, MaxConcurrent: 1, TaskTTL: time.Hour, FailedTaskTTL: time.Hour,
		AllowPrivate: true, MaxRetries: 1,
	})
	t.Cleanup(func() { mgr.Close() })

	task, err := mgr.SubmitAndStart("url", srv.URL, "force.bin", -1, nil, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	waitTaskDone(t, mgr, task.ID)
	// 置 failed 准备 resume。通过 failTask 走正常释放路径，确保 StorageManager 账本一致
	// （不手动置 ReservedSize=0 绕过释放，否则云分类计数会虚高）。
	mgr.mu.Lock()
	initialStatus := task.Status
	mgr.mu.Unlock()
	if initialStatus == "completed" {
		// 已完成，直接置 failed 即可（ReservedSize 已由 downloadDone 对齐到实际大小）
		mgr.mu.Lock()
		task.Status = "failed"
		task.ReservedSize = 0
		mgr.mu.Unlock()
	} else {
		mgr.failTask(task, "test force resume")
	}
	if err := mgr.ResumeTask(task.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	waitTaskDone(t, mgr, task.ID)
	if cur, _ := mgr.SnapshotTask(task.ID, ""); cur.Status != "completed" {
		t.Fatalf("expected completed, got %q (%s)", cur.Status, cur.Error)
	}
	if requests.Load() < 2 {
		t.Fatalf("expected >=2 full requests, got %d", requests.Load())
	}
}

// --- 任务组 ---

func TestCloudDownloadManager_GroupLifecycleAndPersistence(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	contentA := []byte("group file A content")
	contentB := []byte("group file B content")
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(contentA) }))
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(contentB) }))
	defer srvA.Close()
	defer srvB.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{SyncThreshold: 1, MaxConcurrent: 3, TaskTTL: time.Hour, FailedTaskTTL: time.Hour, AllowPrivate: true}
	mgr1, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(func() { mgr1.Close() })

	group, err := mgr1.SubmitAndStartGroup("persist-group", []cloudfilename.Entry{
		{URL: srvA.URL, Filename: "a.bin"},
		{URL: srvB.URL, Filename: "b.bin"},
	}, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	assertGroupTasksCompletedAndBound(t, mgr1, group.TaskIDs, group.ID)

	// 组状态 completed
	mgr1.UpdateGroupStatus(group.ID)
	g, ok := mgr1.GetGroup(group.ID, "")
	if !ok {
		t.Fatal("group not found")
	}
	if g.Status != "completed" || g.Completed != 2 {
		t.Fatalf("expected group completed(2/2), got %s (%d/%d)", g.Status, g.Completed, g.TotalTasks)
	}

	// 组持久化文件存在（按组 owner 落租户 meta/cloud/groups）
	if _, err := os.Stat(filepath.Join(mgr1.PersistDirFor(""), "groups", group.ID+".json")); err != nil {
		t.Fatalf("expected group persist file: %v", err)
	}

	// ArchiveFile 落库
	mgr1.SetGroupArchiveFile(group.ID, ".__cloud_archives__/g1.tar.gz")
	if g, _ := mgr1.GetGroup(group.ID, ""); g.ArchiveFile != ".__cloud_archives__/g1.tar.gz" {
		t.Fatalf("expected archive_file set, got %q", g.ArchiveFile)
	}

	// 模拟重启：新 manager 恢复组
	mgr1.Close()
	mgr2, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(func() { mgr2.Close() })
	assertGroupRecoveredAfterRestart(t, mgr2, group.ID, ".__cloud_archives__/g1.tar.gz")

	// 删除组：任务、文件、组记录全部清理
	if err := mgr2.DeleteGroup(group.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := mgr2.GetGroup(group.ID, ""); ok {
		t.Fatal("group should be deleted")
	}
	if tasks, _ := mgr2.ListTasks("", -1, 0, ""); len(tasks) != 0 {
		t.Fatalf("expected 0 tasks after group delete, got %d", len(tasks))
	}
	if usage := sm.UsageByCategory()[capacity.CategoryCloud]; usage != 0 {
		t.Fatalf("expected cloud usage 0 after group delete, got %d", usage)
	}
}

// assertGroupTasksCompletedAndBound 断言组内子任务均完成且 GroupID 绑定到指定组。
func assertGroupTasksCompletedAndBound(t *testing.T, mgr *CloudDownloadManager, taskIDs []string, groupID string) {
	t.Helper()
	for _, tid := range taskIDs {
		waitTaskDone(t, mgr, tid)
		if cur, _ := mgr.SnapshotTask(tid, ""); cur.Status != "completed" {
			t.Fatalf("expected completed task %s, got %q", tid, cur.Status)
		}
		// 子任务应带 GroupID
		mgr.mu.RLock()
		stored := mgr.tasks[tid]
		gid := stored.GroupID
		mgr.mu.RUnlock()
		if gid != groupID {
			t.Fatalf("expected task GroupID %q, got %q", groupID, gid)
		}
	}
}

// assertGroupRecoveredAfterRestart 断言组记录与子任务在重启后完整恢复。
func assertGroupRecoveredAfterRestart(t *testing.T, mgr *CloudDownloadManager, groupID, archiveFile string) {
	t.Helper()
	g, ok := mgr.GetGroup(groupID, "")
	if !ok {
		t.Fatal("group not recovered after restart")
	}
	if g.Status != "completed" || len(g.TaskIDs) != 2 || g.ArchiveFile != archiveFile {
		t.Fatalf("unexpected recovered group: %+v", g)
	}
	if tasks, _ := mgr.ListTasks("", -1, 0, ""); len(tasks) != 2 {
		t.Fatalf("expected 2 recovered tasks, got %d", len(tasks))
	}
}

func TestCloudDownloadManager_GroupDuplicateURLRejected(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, &CloudDownloadConfig{
		SyncThreshold: 1, MaxConcurrent: 3, TaskTTL: time.Hour, FailedTaskTTL: time.Hour, AllowPrivate: true,
	})
	t.Cleanup(func() { mgr.Close() })

	// 同一 URL 使用不同文件名 → 触发组内去重冲突（而非文件名冲突）
	_, err := mgr.SubmitAndStartGroup("dup", []cloudfilename.Entry{
		{URL: "https://example.com/a.zip", Filename: "one.zip"},
		{URL: "https://example.com/a.zip", Filename: "two.zip"},
	}, "", TaskParams{Save: true})
	if err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate URL error, got %v", err)
	}
	// 组创建失败后不应泄漏已创建的子任务（Critical #2 回归）
	if tasks, _ := mgr.ListTasks("", -1, 0, ""); len(tasks) != 0 {
		t.Fatalf("expected 0 tasks after failed group creation (rollback), got %d", len(tasks))
	}
	if usage := sm.UsageByCategory()[capacity.CategoryCloud]; usage != 0 {
		t.Fatalf("expected 0 cloud usage after failed group creation (rollback), got %d", usage)
	}
}

// TestCloudDownloadManager_CreateGroup_RollbackParamMismatchAbsorbed C1 I-1 回归：
// 同 URL 既有任务参数不匹配（吸收失败 → CreateTask 新建）时，createGroupEntry 必须返回
// absorbed=false（新建任务归 newTaskIDs → 组创建失败回滚时删除），而非旧实现的
// absorbed=true（只看 URL 不看参数 → 新建任务被误归 absorbed → 回滚只清 GroupID 不
// 删除 → 孤儿 pending 泄漏 1GiB 占位）。
func TestCloudDownloadManager_CreateGroup_RollbackParamMismatchAbsorbed(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, &CloudDownloadConfig{
		SyncThreshold: 1, MaxConcurrent: 3, TaskTTL: time.Hour, FailedTaskTTL: time.Hour, AllowPrivate: true,
	})
	t.Cleanup(func() { mgr.Close() })

	// 既有任务 X：Save:true + DownloadLocal:false + 无 transfer（非空洞）——
	// 与组内 Save:false + DownloadLocal:true 参数不匹配。
	if _, err := mgr.CreateTask("url", "https://example.com/i1.bin", "i1.bin", -1, "", TaskParams{Save: true}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	// 组内同 URL 参数不匹配 → createGroupEntry 应返回 absorbed=false（新建任务须回滚删除）。
	entry := cloudfilename.Entry{URL: "https://example.com/i1.bin", Filename: "i1.bin"}
	seen := map[string]bool{}
	_, absorbed, err := mgr.createGroupEntry(entry, "", "g2", seen, TaskParams{Save: false, DownloadLocal: true})
	if err != nil {
		t.Fatalf("createGroupEntry: %v", err)
	}
	if absorbed {
		t.Fatal("C1 I-1: 参数不匹配的新建任务必须 absorbed=false（否则回滚只清 GroupID 不删除 → 孤儿泄漏）")
	}
}

// TestCloudDownloadManager_GroupStatusAutoUpdatedOnCompletion 验证任务完成后
// 组状态自动刷新（无需显式调用 UpdateGroupStatus）——Important #6 回归。
func TestCloudDownloadManager_GroupStatusAutoUpdatedOnCompletion(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	content := []byte("auto group status")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(content) }))
	defer srv.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{SyncThreshold: 1, MaxConcurrent: 3, TaskTTL: time.Hour, FailedTaskTTL: time.Hour, AllowPrivate: true}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(func() { mgr.Close() })

	group, err := mgr.SubmitAndStartGroup("auto", []cloudfilename.Entry{
		{URL: srv.URL + "/a.bin", Filename: "a.bin"},
		{URL: srv.URL + "/b.bin", Filename: "b.bin"},
	}, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, tid := range group.TaskIDs {
		waitTaskDone(t, mgr, tid)
	}

	// 不调用 UpdateGroupStatus，直接读取组状态，应已由 refreshTaskGroup 自动刷新为 completed
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		g, _ := mgr.GetGroup(group.ID, "")
		return g.Status == "completed" && g.Completed == 2 && g.TotalTasks == 2
	}, func() string {
		g, _ := mgr.GetGroup(group.ID, "")
		return fmt.Sprintf("group status not auto-updated, got %s (%d/%d)", g.Status, g.Completed, g.TotalTasks)
	})
}

func TestCloudDownloadManager_GroupStatusPartialAndCancel(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	content := []byte("ok file")
	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(content) }))
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srvOK.Close()
	defer srv404.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{SyncThreshold: 1, MaxConcurrent: 3, TaskTTL: time.Hour, FailedTaskTTL: time.Hour, AllowPrivate: true}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(func() { mgr.Close() })

	group, err := mgr.SubmitAndStartGroup("partial", []cloudfilename.Entry{
		{URL: srvOK.URL, Filename: "ok.bin"},
		{URL: srv404.URL, Filename: "bad.bin"},
	}, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, tid := range group.TaskIDs {
		waitTaskDone(t, mgr, tid)
	}
	mgr.UpdateGroupStatus(group.ID)
	g, _ := mgr.GetGroup(group.ID, "")
	// 新逻辑：全部终止后，存在 failed → "failed"
	if g.Status != "failed" || g.Completed != 1 || g.Failed != 1 || g.Cancelled != 0 {
		t.Fatalf("expected failed(1 completed, 1 failed), got %s (completed=%d, failed=%d, cancelled=%d)", g.Status, g.Completed, g.Failed, g.Cancelled)
	}

	// 取消已完成/已失败任务：组状态不应被强制改为 cancelled（任务已终止，取消无效）
	if err := mgr.CancelGroup(group.ID, ""); err != nil {
		t.Fatal(err)
	}
	mgr.UpdateGroupStatus(group.ID)
	g, _ = mgr.GetGroup(group.ID, "")
	if g.Status != "failed" {
		t.Fatalf("expected failed after cancelling terminal tasks, got %q", g.Status)
	}
}

// TestCloudDownloadManager_GroupFilenameConflict 验证组创建前自动文件名冲突被拦截。
// 两个不同 URL 都推导出 index.html → 409 文件名冲突；指定不同保存文件名后可创建。
func TestCloudDownloadManager_GroupFilenameConflict(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, &CloudDownloadConfig{
		SyncThreshold: 1, MaxConcurrent: 3, TaskTTL: time.Hour, FailedTaskTTL: time.Hour, AllowPrivate: true,
	})
	t.Cleanup(func() { mgr.Close() })

	// 两个目录结尾 URL → 自动文件名都是 index.html → 冲突
	_, err := mgr.CreateGroup("conflict", []cloudfilename.Entry{
		{URL: "https://example.com/a/"},
		{URL: "https://example.com/b/"},
	}, "", TaskParams{Save: true})
	if err == nil || !strings.Contains(err.Error(), "filename conflict") {
		t.Fatalf("expected filename conflict error, got %v", err)
	}
	// 创建失败不应泄漏已创建的子任务与存储预留
	if tasks, _ := mgr.ListTasks("", -1, 0, ""); len(tasks) != 0 {
		t.Fatalf("expected 0 tasks after conflict, got %d", len(tasks))
	}
	if usage := sm.UsageByCategory()[capacity.CategoryCloud]; usage != 0 {
		t.Fatalf("expected 0 cloud usage after conflict, got %d", usage)
	}

	// 显式指定不同保存文件名可消除冲突
	group, err := mgr.CreateGroup("ok", []cloudfilename.Entry{
		{URL: "https://example.com/a/", Filename: "a-index.html"},
		{URL: "https://example.com/b/", Filename: "b-index.html"},
	}, "", TaskParams{Save: true})
	if err != nil {
		t.Fatalf("expected group creation after specifying filenames, got %v", err)
	}
	if group.TotalTasks != 2 {
		t.Fatalf("expected 2 tasks, got %d", group.TotalTasks)
	}

	// 显式 Filename 含路径分隔符 → ResolveFilename 返回不安全文件名错误（只校验不修改）
	_, err = mgr.CreateGroup("still-conflict", []cloudfilename.Entry{
		{URL: "https://example.com/c/", Filename: "a/b.zip"},
		{URL: "https://example.com/d/", Filename: "a_b.zip"},
	}, "", TaskParams{Save: true})
	if err == nil || !strings.Contains(err.Error(), "unsafe characters") {
		t.Fatalf("expected unsafe filename error, got %v", err)
	}

	// 清理后真正唯一的文件名可创建成功（保证清理规则一致生效）
	g2, err := mgr.CreateGroup("ok2", []cloudfilename.Entry{
		{URL: "https://example.com/e/", Filename: "c_d.zip"},
		{URL: "https://example.com/f/", Filename: "cd.zip"},
	}, "", TaskParams{Save: true})
	if err != nil {
		t.Fatalf("expected group creation after sanitize makes names unique, got %v", err)
	}

	// 清理已创建组（避免影响测试隔离）
	if err := mgr.DeleteGroup(group.ID, ""); err != nil {
		t.Fatalf("DeleteGroup %s: %v", group.ID, err)
	}
	if err := mgr.DeleteGroup(g2.ID, ""); err != nil {
		t.Fatalf("DeleteGroup %s: %v", g2.ID, err)
	}
}

// TestCloudDownloadManager_ListTasksPagination 验证 offset/limit 分页、排序与 total 统计。
func TestCloudDownloadManager_ListTasksPagination(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	// 创建 5 个任务（URL 去重避免自动合并）
	for i := range 5 {
		if _, err := mgr.CreateTask("url", fmt.Sprintf("https://example.com/f%d.zip", i), fmt.Sprintf("f%d.zip", i), int64(i+1)*100, "", TaskParams{Save: true}); err != nil {
			t.Fatal(err)
		}
	}

	// 全量
	all, total := mgr.ListTasks("", -1, 0, "")
	if total != 5 || len(all) != 5 {
		t.Fatalf("expected 5 tasks total=%d len=%d", total, len(all))
	}

	// limit=2：只取前 2 条，total 仍为 5
	page1, total := mgr.ListTasks("", 0, 2, "")
	if len(page1) != 2 || total != 5 {
		t.Fatalf("expected page1 len=2 total=5, got len=%d total=%d", len(page1), total)
	}
	if page1[0].ID == page1[1].ID {
		t.Fatal("expected distinct IDs on page")
	}

	// offset=2 limit=2：第二页
	page2, _ := mgr.ListTasks("", 2, 2, "")
	if len(page2) != 2 {
		t.Fatalf("expected page2 len=2, got %d", len(page2))
	}
	if page1[1].ID == page2[0].ID {
		t.Fatal("expected no overlap between pages")
	}

	// offset 超界 → 空 + total 不变
	empty, total := mgr.ListTasks("", 99, 10, "")
	if len(empty) != 0 || total != 5 {
		t.Fatalf("expected empty offset=99 total=5, got len=%d total=%d", len(empty), total)
	}
}

// TestCloudDownloadManager_ListGroupsPagination 验证组列表分页与 total。
func TestCloudDownloadManager_ListGroupsPagination(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	for i := range 4 {
		group := &CloudTaskGroup{
			ID:         fmt.Sprintf("g%d", i),
			Name:       fmt.Sprintf("group%d", i),
			Status:     "completed",
			CreatedAt:  time.Now().Add(time.Duration(i) * time.Second),
			UpdatedAt:  time.Now(),
			ExpiresAt:  time.Now().Add(time.Hour),
			TotalTasks: 1,
		}
		mgr.groupMu.Lock()
		mgr.groups[group.ID] = group
		mgr.groupMu.Unlock()
	}

	page, total := mgr.ListGroups("", 0, 2, "")
	if len(page) != 2 || total != 4 {
		t.Fatalf("expected page len=2 total=4, got len=%d total=%d", len(page), total)
	}
}

// TestCloudDownloadManager_ListTasksLimitOverflow 回归：limit=MaxInt64 时 offset+limit 溢出，
// 不得 panic（此前 slice bounds out of range）。
func TestCloudDownloadManager_ListTasksLimitOverflow(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 1024*1024, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, defaultCloudDownloadConfig())
	t.Cleanup(mgr.Close)

	for i := range 3 {
		if _, err := mgr.CreateTask("url", fmt.Sprintf("https://example.com/f%d.zip", i), fmt.Sprintf("f%d.zip", i), 100, "", TaskParams{Save: true}); err != nil {
			t.Fatal(err)
		}
	}

	// offset=1, limit=MaxInt64 → 不 panic，返回剩余 2 条，total=3
	tasks, total := mgr.ListTasks("", 1, math.MaxInt64, "")
	if len(tasks) != 2 || total != 3 {
		t.Fatalf("expected len=2 total=3, got len=%d total=%d", len(tasks), total)
	}

	// 组列表同
	group := &CloudTaskGroup{ID: "g0", Name: "g0", Status: "completed", TotalTasks: 1,
		CreatedAt: time.Now(), UpdatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	mgr.groupMu.Lock()
	mgr.groups["g0"] = group
	mgr.groupMu.Unlock()
	groups, gtotal := mgr.ListGroups("", 0, math.MaxInt64, "")
	if len(groups) != 1 || gtotal != 1 {
		t.Fatalf("expected groups len=1 total=1, got len=%d total=%d", len(groups), gtotal)
	}
}

// TestCloudDownloadManager_StorageFullAfterDownload_DeletesAndReleases 锁定审查 C 严重缺失 3
// 与 I-1 双轨双释放补测：全局 storageMgr max 设不足容纳实际下载量（创建期声明 totalSize 小、
// 实际 Content-Length 更大）→ 下载器正常写完（QW done(true)、Scope 边写边记）→ 完成路径
// `TryReserve(result.Size-reserved)` 失败分支 → 任务 failed("storage full after download") +
// 文件删除 + sm.Usage()==0 + Scope 精确归零（不泄漏）。
func TestCloudDownloadManager_StorageFullAfterDownload_DeletesAndReleases(t *testing.T) {
	t.Parallel()
	content := make([]byte, 100)
	for i := range content {
		content[i] = byte(i % 251)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(content)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(content)
	}))
	defer srv.Close()

	dir := t.TempDir()
	// 全局 storageMgr max=50：创建期预留 10 成功，但下载 100 后 TryReserve(90) 超限失败。
	sm := capacity.NewStorageManager(dir, 50, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold:   1,
		MaxConcurrent:   3,
		TaskTTL:         time.Hour,
		FailedTaskTTL:   time.Hour,
		AllowPrivate:    true,
		DownloadTimeout: 30 * time.Second,
		MaxRetries:      1,
	}
	// 顺序钉（确定性、跨平台）：删除钩子在删除发生的**那一刻**读取任务状态，断言此刻终态尚未
	// 发布——即「文件清理必先于 failed 对观察者可见」。若删除被放在 m.mu.Unlock() 之后（原实现），
	// 观察者（包括下面的 waitTaskDone + os.Stat）可能读到 failed 而文件仍在盘上（CI Windows
	// 上本测试 `stat err=<nil>` 的 flake 根因）。钩子在持锁临界区内被调用（同一 goroutine），
	// 直接读 mgr.tasks 即可，无需加锁。**RemoveFile 构造注入**（用户裁定 2026-10-07：
	// 禁止测试依赖全局函数/并发修改包级 seam，只能在创建时注入实例字段）。
	var statusAtRemove string
	var lastRemoveErr error
	var mgr *CloudDownloadManager
	var env *cloudTestEnv
	mgr, env = newCloudTestManager(t, dir, sm, cfg, CloudManagerOptions{
		RemoveFile: func(path string) error {
			for _, tsk := range mgr.tasks { // 本测试的管理器只有本任务
				statusAtRemove = tsk.Status
			}
			lastRemoveErr = os.Remove(path)
			return lastRemoveErr
		},
	})
	env.setOwnerQuota("alice", 1000) // 租户配额 1000 > 100，QW 写盘预留在 Scope 内成功

	// 已知大小 10 创建任务（预留 10），实际下载 100 → 完成路径补齐预留失败。
	task, err := mgr.SubmitAndStart("url", srv.URL, "big.bin", 10, nil, "alice", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	waitTaskDone(t, mgr, task.ID)

	assertStorageFullErrorAndLedger(t, mgr, task, statusAtRemove, lastRemoveErr, sm, env)
}

// assertStorageFullErrorAndLedger 校验 storage-full-after-download 的失败终态、文件删除、
// 双轨账本归零与删除幂等。
func assertStorageFullErrorAndLedger(t *testing.T, mgr *CloudDownloadManager, task *CloudTask, statusAtRemove string, lastRemoveErr error, sm *capacity.StorageManager, env *cloudTestEnv) {
	t.Helper()
	snap, ok := mgr.SnapshotTask(task.ID, "alice")
	if !ok {
		t.Fatal("任务消失")
	}
	if snap.Status != "failed" {
		t.Fatalf("storage-full-after-download 应 failed, got %q (%s)", snap.Status, snap.Error)
	}
	if !strings.Contains(snap.Error, "storage full after download") {
		t.Fatalf("错误文本=%q 应含 'storage full after download'", snap.Error)
	}
	assertStorageFullFileRemoved(t, mgr, task, lastRemoveErr)
	assertStorageFullRemoveOrdering(t, statusAtRemove)
	assertStorageFullLedgerZero(t, env, sm)
	assertStorageFullDeleteIdempotent(t, mgr, task, env)
}

// assertStorageFullFileRemoved 断言 storage-full 分支删除了最终文件且删除 seam 未被吞错。
func assertStorageFullFileRemoved(t *testing.T, mgr *CloudDownloadManager, task *CloudTask, lastRemoveErr error) {
	t.Helper()
	// 文件已删除（下载器已 rename 为最终文件，失败分支 os.Remove）。
	destPath := filepath.Join(mgr.TaskDirFor("alice", task.ID), "big.bin")
	if _, err := os.Stat(destPath); !os.IsNotExist(err) {
		t.Fatalf("storage-full 后最终文件应已删除, stat err=%v", err)
	}

	// 清理必须真正成功：seam 的最后一次调用的错误为 nil。旧实现把 removeTaskFile 的错误
	// 吞掉（只 log）随后发布 failed ⇒ Windows 上 os.Remove 遇共享违规时留下「failed 但文件
	// 还在盘上」的可观测不一致（CI run 34958930590 的 `stat err=<nil>`）。
	if lastRemoveErr != nil {
		t.Fatalf("storage-full 删除最终失败（错误被吞、文件残留）: %v", lastRemoveErr)
	}
}

// assertStorageFullRemoveOrdering 断言删除必须经由 seam 且发生在终态发布之前（顺序不变量）。
func assertStorageFullRemoveOrdering(t *testing.T, statusAtRemove string) {
	t.Helper()
	if statusAtRemove == "" {
		t.Fatal("删除 seam 未被调用：storage-full 分支未删除超大文件")
	}
	switch statusAtRemove {
	case "failed", "completed", "cancelled":
		t.Fatalf("文件删除发生在终态发布之后（删除时任务状态=%q）：观察者可能看到 failed 而文件仍残留", statusAtRemove)
	}
	if statusAtRemove != "downloading" {
		t.Fatalf("删除时任务状态=%q，预期 downloading（删除应发生在终态前）", statusAtRemove)
	}
}

// assertStorageFullLedgerZero 断言 storage-full-after-download 后全局与租户 Scope 双轨账本精确归零。
func assertStorageFullLedgerZero(t *testing.T, env *cloudTestEnv, sm *capacity.StorageManager) {
	t.Helper()
	// 全局 storageMgr 账本精确归零（创建期预留 10 已释放）。
	if got := sm.Usage(); got != 0 {
		t.Fatalf("storage-full 后 storageMgr Usage()=%d want 0", got)
	}
	if got := sm.UsageByCategory()[capacity.CategoryCloud]; got != 0 {
		t.Fatalf("storage-full 后 capacity.CategoryCloud=%d want 0", got)
	}

	// Scope 精确归零：QW 边写边记已 commit 100，releaseTaskScope 按 QuotaCommitted(100) 回拨。
	cloudB := env.quotaBucketFor("alice", "cloud")
	if cloudB == nil {
		t.Fatal("alice cloud 桶 Scope 应为非 nil")
	}
	if got := cloudB.Usage(); got != 0 {
		t.Fatalf("storage-full 后 cloud 桶 Usage()=%d want 0（双轨不泄漏）", got)
	}
	if got := cloudB.Reserved(); got != 0 {
		t.Fatalf("storage-full 后 cloud 桶 Reserved()=%d want 0", got)
	}
	if got := env.quotaFor("alice").Usage(); got != 0 {
		t.Fatalf("storage-full 后租户根 Usage()=%d want 0", got)
	}
}

// assertStorageFullDeleteIdempotent 断言删除任务不改变已归零账本（无二次释放、不反负）。
func assertStorageFullDeleteIdempotent(t *testing.T, mgr *CloudDownloadManager, task *CloudTask, env *cloudTestEnv) {
	t.Helper()
	// 幂等复查：删除任务不改变已归零账本（无二次释放、不反负）。
	if err := mgr.DeleteTask(task.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	cloudB := env.quotaBucketFor("alice", "cloud")
	if cloudB == nil {
		t.Fatal("alice cloud 桶 Scope 应为非 nil")
	}
	if got := cloudB.Usage(); got != 0 {
		t.Fatalf("删除后 cloud 桶 Usage()=%d want 0", got)
	}
	if got := cloudB.Reserved(); got != 0 {
		t.Fatalf("删除后 cloud 桶 Reserved()=%d want 0", got)
	}
}

// newStorageFullAfterDownloadFixture 搭建「实际下载量超出全局 storageMgr 预留」的确定性场景：
// 创建期声明 10 字节、实际响应 100 字节，使完成路径 TryReserve(90) 必然失败并进入
// storage-full-after-download 的「删文件 + failed」分支。
//
// remove 是删除实现（nil 表示保留真实 os.Remove）：**构造时注入**（RemoveFile opt，
// 用户裁定 2026-10-07）——下载 goroutine 由 SubmitAndStart 启动，创建时已固定删除
// 实现，用例确定性不受调度影响。
func newStorageFullAfterDownloadFixture(t *testing.T, remove func(string) error) (*CloudDownloadManager, *cloudTestEnv, *capacity.StorageManager, *CloudTask) {
	t.Helper()
	content := make([]byte, 100)
	for i := range content {
		content[i] = byte(i % 251)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(content)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(content)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	// 全局 storageMgr max=50：创建期预留 10 成功，下载 100 后 TryReserve(90) 超限失败。
	sm := capacity.NewStorageManager(dir, 50, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold:   1,
		MaxConcurrent:   3,
		TaskTTL:         time.Hour,
		FailedTaskTTL:   time.Hour,
		AllowPrivate:    true,
		DownloadTimeout: 30 * time.Second,
		MaxRetries:      1,
	}
	opts := []CloudManagerOptions{}
	if remove != nil {
		opts = append(opts, CloudManagerOptions{RemoveFile: remove})
	}
	mgr, env := newCloudTestManager(t, dir, sm, cfg, opts...)
	env.setOwnerQuota("alice", 1000) // 租户配额 1000 > 100，QW 写盘预留在 Scope 内成功
	task, err := mgr.SubmitAndStart("url", srv.URL, "big.bin", 10, nil, "alice", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	return mgr, env, sm, task
}

// TestCloudDownloadManager_StorageFullAfterDownload_RemoveRetriesTransientFailure 锁定
// Windows CI run 34958930590 的另一半根因：删除最终文件时 os.Remove 可能**瞬时**失败
// （Windows ERROR_SHARING_VIOLATION：句柄/杀软/索引器尚未释放），旧实现只 log 该错误
// 随后发布 failed ⇒ 观察者看到「任务 failed 但文件仍在盘上」。本用例注入「首次失败、
// 再次成功」的删除 seam，断言生产代码做了有界重试、重试后文件确实不存在。
func TestCloudDownloadManager_StorageFullAfterDownload_RemoveRetriesTransientFailure(t *testing.T) {
	t.Parallel()
	// RemoveFile 构造注入（实例字段，运行期不可变）——无包级 seam，可 t.Parallel。
	var attempts atomic.Int32
	// seam 在 fixture 内、创建 manager 之前安装：从下载 goroutine 启动那一刻起，所有删除都
	// 必须经过它（否则 goroutine 可能走真实 os.Remove，注入的瞬时失败不会被触发）。
	mgr, _, _, task := newStorageFullAfterDownloadFixture(t, func(path string) error {
		if attempts.Add(1) == 1 {
			// 瞬时占用：同一路径随后即可删除（Windows 共享违规）
			return &os.PathError{Op: "remove", Path: path, Err: syscall.Errno(32)}
		}
		return os.Remove(path)
	})

	waitTaskDone(t, mgr, task.ID)

	snap, ok := mgr.SnapshotTask(task.ID, "alice")
	if !ok {
		t.Fatal("任务消失")
	}
	if snap.Status != "failed" {
		t.Fatalf("storage-full-after-download 应 failed, got %q (%s)", snap.Status, snap.Error)
	}
	if got := attempts.Load(); got < 2 {
		t.Fatalf("删除只尝试了 %d 次：瞬时删除失败未被重试（错误被吞后仍发布 failed）", got)
	}
	destPath := filepath.Join(mgr.TaskDirFor("alice", task.ID), "big.bin")
	if _, err := os.Stat(destPath); !os.IsNotExist(err) {
		t.Fatalf("重试后最终文件应已删除, stat err=%v", err)
	}
	if strings.Contains(snap.Error, "cleanup incomplete") {
		t.Fatalf("重试成功不应把清理失败并入任务错误: %q", snap.Error)
	}
}

// TestCloudDownloadManager_StorageFullAfterDownload_RemoveFailureSurfaced 锁定「重试仍失败」
// 时的可观测性：删除最终失败必须把「清理未完成」并入 task.Error，否则用户只看到 failed，
// 无从得知文件仍占着磁盘。
func TestCloudDownloadManager_StorageFullAfterDownload_RemoveFailureSurfaced(t *testing.T) {
	t.Parallel()
	// RemoveFile 构造注入（实例字段，运行期不可变）——无包级 seam，可 t.Parallel。
	var attempts atomic.Int32
	mgr, _, _, task := newStorageFullAfterDownloadFixture(t, func(path string) error {
		attempts.Add(1)
		// 永久占用：重试耗尽仍失败（文件保持原样，模拟杀软/索引器长期持有句柄）
		return &os.PathError{Op: "remove", Path: path, Err: syscall.Errno(32)}
	})

	waitTaskDone(t, mgr, task.ID)

	snap, ok := mgr.SnapshotTask(task.ID, "alice")
	if !ok {
		t.Fatal("任务消失")
	}
	if snap.Status != "failed" {
		t.Fatalf("storage-full-after-download 应 failed, got %q (%s)", snap.Status, snap.Error)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("删除尝试次数=%d want 3（有界重试预算）", got)
	}
	if !strings.Contains(snap.Error, "cleanup incomplete") {
		t.Fatalf("重试耗尽后任务错误应含清理未完成信息（需对用户可观测）, got %q", snap.Error)
	}
	if !strings.Contains(snap.Error, "storage full after download") {
		t.Fatalf("任务错误仍应保留失败原因, got %q", snap.Error)
	}
	// 文件确实仍在盘上（注入的 failure 不删除）——失败原因因此必须可观测。
	destPath := filepath.Join(mgr.TaskDirFor("alice", task.ID), "big.bin")
	if _, err := os.Stat(destPath); err != nil {
		t.Fatalf("注入的失败不应删除文件, stat err=%v", err)
	}
	// 路径泄露守卫：task.Error 经 GET /api/cloud/tasks/{id} 原样返回客户端，不得包含服务端
	// 绝对路径（*os.PathError 的 %v = "remove <绝对路径>: <errno>"）；原始错误只进日志。
	if strings.Contains(snap.Error, destPath) {
		t.Fatalf("任务错误泄露服务端路径（对客户端可见）: %q", snap.Error)
	}
	if strings.Contains(snap.Error, mgr.TaskDirFor("alice", task.ID)) {
		t.Fatalf("任务错误泄露服务端任务目录（对客户端可见）: %q", snap.Error)
	}
	if strings.Contains(snap.Error, ".partial") || strings.Contains(snap.Error, "remove ") {
		t.Fatalf("任务错误泄露清理细节（对客户端可见）: %q", snap.Error)
	}
}

// TestCleanupFailureClass 钉住写入 task.Error 的清理失败文本：只含类别、**不含路径**
// （task.Error 经 GET /api/cloud/tasks/{id} 原样返回客户端 ⇒ *os.PathError 的 %v 会泄露
// 服务端绝对路径），且能识别 Windows 共享违规（CI `stat err=<nil>` flake 的根因错误）。
func TestCleanupFailureClass(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	type testCase struct {
		name string
		err  error
		want string
	}
	tests := []testCase{
		{"permission", &os.PathError{Op: "remove", Path: filepath.Join("storage", "t1", "big.bin"), Err: fs.ErrPermission}, "permission denied"},
		{"busy", &os.PathError{Op: "remove", Path: filepath.Join("storage", "t1", "big.bin"), Err: syscall.EBUSY}, "resource busy"},
		{"other", &os.PathError{Op: "remove", Path: filepath.Join("storage", "t1", "big.bin"), Err: errors.New("boom")}, "unknown error"},
	}
	if runtime.GOOS == "windows" {
		// Windows 共享违规（ERROR_SHARING_VIOLATION=32）：与 syscall.EBUSY 不等价，需单独识别。
		tests = append(tests, testCase{
			"sharing-violation",
			&os.PathError{Op: "remove", Path: `C:\storage\t1\big.bin`, Err: errSharingViolation},
			"resource busy",
		})
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := cleanupFailureClass(tc.err); got != tc.want {
				t.Fatalf("cleanupFailureClass=%q want %q", got, tc.want)
			}
			msg := cleanupIncompleteError("storage full after download", tc.err)
			if want := "storage full after download (cleanup incomplete: " + tc.want + ")"; msg != want {
				t.Fatalf("cleanupIncompleteError=%q want %q", msg, want)
			}
			if strings.Contains(msg, tc.err.(*os.PathError).Path) {
				t.Fatalf("任务错误泄露路径（对客户端可见）: %q", msg)
			}
		})
	}
	// 无错误时不附加任何清理信息（避免在清理成功时误解读）。
	if got := cleanupIncompleteError("storage full after download", nil); got != "storage full after download" {
		t.Fatalf("清理成功时不应附加信息, got %q", got)
	}
}

// TestCloudDownloadManager_FailTaskStorageFull_RemovesPartialBeforeFailed 钉住 failTask 的
// 「partial 超过占位且全局账本补不上」分支（与 storage-full-after-download 同一不变量的
// 孪生路径）：先删任务目录（.partial 一并清理）、后发布 failed，且全局/租户账本精确归零。
func TestCloudDownloadManager_FailTaskStorageFull_RemovesPartialBeforeFailed(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	content := make([]byte, 50)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 谎报 100：写 50 字节后连接意外结束 → 下载失败并保留 .partial
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(content)
	}))
	defer srv.Close()

	dir := t.TempDir()
	// 全局 max=20：创建期预留 10 成功，失败路径 actual(50) > reserved(10) 需补 40 ⇒ 超限。
	sm := capacity.NewStorageManager(dir, 20, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold:   1,
		MaxConcurrent:   3,
		TaskTTL:         time.Hour,
		FailedTaskTTL:   time.Hour,
		AllowPrivate:    true,
		DownloadTimeout: 30 * time.Second,
		MaxRetries:      1,
	}
	mgr, env := newCloudTestManager(t, dir, sm, cfg)
	env.setOwnerQuota("alice", 1000)

	task, err := mgr.SubmitAndStart("url", srv.URL, "partial.bin", 10, nil, "alice", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	waitTaskDone(t, mgr, task.ID)

	snap, ok := mgr.SnapshotTask(task.ID, "alice")
	if !ok {
		t.Fatal("任务消失")
	}
	if snap.Status != "failed" {
		t.Fatalf("partial 超占位且无法补留时应 failed, got %q (%s)", snap.Status, snap.Error)
	}
	if snap.ReservedSize != 0 {
		t.Fatalf("整目录删除后 ReservedSize=%d want 0", snap.ReservedSize)
	}
	// 观察者看到 failed 时磁盘不得再有残留（.partial 连同目录一起清理）。
	taskDir := mgr.TaskDirFor("alice", task.ID)
	if entries, readErr := os.ReadDir(taskDir); readErr == nil && len(entries) > 0 {
		t.Fatalf("failed 后任务目录应已清理, 残留 %d 项", len(entries))
	}
	if strings.Contains(snap.Error, "cleanup incomplete") {
		t.Fatalf("目录清理成功时不应报告清理未完成: %q", snap.Error)
	}
	if got := sm.Usage(); got != 0 {
		t.Fatalf("failed 后 storageMgr Usage()=%d want 0", got)
	}
	cloudB := env.quotaBucketFor("alice", "cloud")
	if cloudB == nil {
		t.Fatal("alice cloud 桶 Scope 应为非 nil")
	}
	if got := cloudB.Usage(); got != 0 {
		t.Fatalf("failed 后 cloud 桶 Usage()=%d want 0", got)
	}
	if got := cloudB.Reserved(); got != 0 {
		t.Fatalf("failed 后 cloud 桶 Reserved()=%d want 0", got)
	}
}

func TestCloudDownloadManager_SubmitAndStart_Dedup_SemanticMismatch(t *testing.T) {
	t.Parallel()
	// 阻塞服务器让首任务停留 downloading。
	blockCh := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "104857600") // 100MB
		w.WriteHeader(http.StatusOK)
		<-blockCh
	}))
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{
		SyncThreshold: 20 * 1024 * 1024,
		MaxConcurrent: 3,
		AllowPrivate:  true,
		TaskTTL:       24 * time.Hour,
		FailedTaskTTL: 1 * time.Hour,
	}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	t.Cleanup(mgr.Close)
	t.Cleanup(func() { close(blockCh); srv.Close() })

	// 首次：Save=true 无转存
	t1, err := mgr.SubmitAndStart("url", srv.URL, "d.bin", 104857600, nil, "", TaskParams{Save: true})
	if err != nil {
		t.Fatalf("first submit: %v", err)
	}
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		cur, found := mgr.SnapshotTask(t1.ID, "")
		return found && cur.Status == "downloading"
	}, "t1 应进入 downloading")

	// M3：同 URL 但 DownloadLocal 语义不同（t1 默认 DownloadLocal=false，t2 显式 true）
	// → 语义不一致，不吸收，各自独立新任务。
	t2, err := mgr.SubmitAndStart("url", srv.URL, "d.bin", 104857600, nil, "", TaskParams{Save: true, DownloadLocal: true})
	if err != nil {
		t.Fatalf("second submit: %v", err)
	}
	if t2.ID == t1.ID {
		t.Fatalf("M3: 语义不同的同 URL 不应去重吸收，t2==t1==%q", t1.ID)
	}
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool {
		cur, found := mgr.SnapshotTask(t2.ID, "")
		return found && cur.Status == "downloading"
	}, "t2 应进入 downloading")
	// 同 URL 且语义与 t1 一致（Save=true + DownloadLocal=false 默认）→ 吸收返回 t1。
	t3, err := mgr.SubmitAndStart("url", srv.URL, "d.bin", 0, nil, "", TaskParams{Save: true})
	if err != nil {
		t.Fatalf("third submit: %v", err)
	}
	t1snap, _ := mgr.SnapshotTask(t1.ID, "")
	if t3.ID != t1.ID {
		t.Fatalf("语义一致的同 URL 应去重吸收，t3=%q t1=%q t1status=%q", t3.ID, t1.ID, t1snap.Status)
	}
	// 任务5 审查：同 URL 但 IntegrityMustPass 不同（t1 默认 false，t4 显式 true）→ 不吸收，
	// 各自独立（force=true 请求不得被 force=false 任务吸收而丢失阻断语义）。
	t4, err := mgr.SubmitAndStart("url", srv.URL, "d.bin", 0, nil, "", TaskParams{Save: true, IntegrityMustPass: true})
	if err != nil {
		t.Fatalf("force submit: %v", err)
	}
	if t4.ID == t1.ID {
		t.Fatalf("force 不同的同 URL 不应去重吸收，t4==t1==%q", t1.ID)
	}
}
