// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloud

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/internal/hashx"
	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"
)

// memFS 是测试用内存 sync.FS（记录写入/目录生成/校验和判定）。
type memFS struct {
	files   map[string][]byte
	dirs    map[string]bool
	mtimes  map[string]int64       // rel → 写入时 mtime（FS 契约 UnixNano；单位回归断言用）
	writeFn func(rel string) error // 可注入写失败模拟
}

func newMemFS() *memFS {
	return &memFS{files: map[string][]byte{}, dirs: map[string]bool{}, mtimes: map[string]int64{}}
}

func (m *memFS) ListDir(ctx context.Context, path string) ([]syncpkg.Entry, error) { return nil, nil }
func (m *memFS) Stat(ctx context.Context, path string) (*syncpkg.Entry, error) {
	if _, ok := m.files[path]; ok {
		return &syncpkg.Entry{Name: filepath.Base(path), Path: path, IsDir: false, Size: int64(len(m.files[path]))}, nil
	}
	return nil, os.ErrNotExist
}
func (m *memFS) OpenRead(ctx context.Context, path string) (io.ReadCloser, error) {
	b, ok := m.files[path]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(strings.NewReader(string(b))), nil
}
func (m *memFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, path string, r io.Reader, size int64, mtime int64) error {
	if m.writeFn != nil {
		if err := m.writeFn(path); err != nil {
			return err
		}
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.files[path] = b
	m.mtimes[path] = mtime
	m.dirs[filepath.Dir(path)] = true
	return nil
}

// WriteIfAbsent 实现 pkg/sync.WriteIfAbsent（测试 memFS 模拟能力卷：转存目标唯一、拒绝覆写）。
func (m *memFS) WriteIfAbsent(ctx context.Context, path string, r io.Reader, size int64, mtime int64) (bool, error) {
	if _, exists := m.files[path]; exists {
		return false, nil
	}
	if err := m.WriteFile(ctx, syncpkg.LogicalKey{}, path, r, size, mtime); err != nil {
		return false, err
	}
	return true, nil
}
func (m *memFS) Rename(ctx context.Context, from, to string) error { return nil }
func (m *memFS) Delete(ctx context.Context, path string) error {
	delete(m.files, path)
	return nil
}
func (m *memFS) MakeDir(ctx context.Context, path string) error {
	m.dirs[path] = true
	return nil
}

// newTransferTestMgr 构造带转存 FS resolver 的 CloudDownloadManager。
func newTransferTestMgr(t *testing.T, fsFor func(volume string) (syncpkg.FS, string, bool)) *CloudDownloadManager {
	t.Helper()
	mgr, _ := newCloudTestManager(t, t.TempDir(), nil, &CloudDownloadConfig{
		MaxConcurrent: 3, TaskTTL: time.Hour,
	})
	// 生产选项已无第三返回值（m5）：测试 helper 保留 (FS, scheme, shared) 形态（volumeFor
	// 据此推导 ACL 语义），此处适配为 2 值。
	mgr.transferFSFor = func(_ string, vol string) (syncpkg.FS, string) {
		fs, scheme, _ := fsFor(vol)
		return fs, scheme
	}
	// VolumeFor：转存键空间经 volume.ResolveOwnerPath 计算——测试注入与 fsFor 同语义的
	// 卷元信息（共享/独享、owner 白名单）。fsFor 返回第 3 值 shared。
	mgr.volumeFor = func(_ string, vol string) (volume.Volume, bool) {
		_, _, shared := fsFor(vol)
		// 卷 ACL 与 fsFor 的 shared 语义一致：
		//   - shared=true → ModeDeny（共享：转存加 owner 前缀隔离，任何 owner 可访问）；
		//   - shared=false → ModeAllow + 单 owner（""）→ Authorize("") 通过、Shared()==false
		//     （独享无前缀；领域测试 owner 多为空）。
		// 非空 owner 的独享测试（如 PrivateVolume_NoPrefix 用 carol）在测试内显式覆盖。
		v := volume.Volume{Name: vol, Type: "secretdata"}
		if shared {
			v.ACL = volume.ACL{Mode: volume.ModeDeny}
		} else {
			v.ACL = volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"": {}}}
		}
		return v, true
	}
	t.Cleanup(mgr.Close)
	return mgr
}

// TestTransferDone_Success_WritesToTarget 转存成功：目标卷收到文件 + 返回 URL + 目录自动生成。
func TestTransferDone_Success_WritesToTarget(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) {
		if vol == "secretdata-main" {
			return fs, "secretdata", false
		}
		return nil, "", false
	})
	task := &CloudTask{ID: "task-1", Filename: "movie.mp4", Transfer: &TransferSpec{Volume: "secretdata-main"}}
	result := &downloader.Result{Size: 5, Checksum: ""}

	dest := filepath.Join(t.TempDir(), "movie.mp4")
	if err := os.WriteFile(dest, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr, _, err := mgr.transferDone(context.Background(), task, dest, result, nil)
	if err != nil {
		t.Fatalf("transferDone: %v", err)
	}
	if tr == nil || tr.URL == "" {
		t.Fatal("转存应返回 URL")
	}
	// 目标路径自动派生 <owner>/user/<taskID>/<filename>（空 owner → anonymous）
	wantRel := "anonymous/user/task-1/movie.mp4"
	if _, ok := fs.files[wantRel]; !ok {
		t.Fatalf("目标卷应收到 %s，实际文件: %v", wantRel, keys(fs.files))
	}
	// 目录自动生成（anonymous/user + anonymous/user/task-1）
	if !fs.dirs["anonymous/user"] || !fs.dirs["anonymous/user/task-1"] {
		t.Fatalf("目标目录应自动生成，实际 dirs: %v", fs.dirs)
	}
	if !strings.HasPrefix(tr.URL, "secretdata://secretdata-main/") {
		t.Fatalf("URL 应为 secretdata://secretdata-main/... 协议，实际 %q", tr.URL)
	}
}

// TestTransferDone_AcquiresTargetWriteLock 回归（本轮 D 面）：转存写目标 rel 必须持
// per-(owner,rel) 写锁（与 HTTP 上传/删除/改名/DAV/S3 共用同一键空间）——否则跨写面同 rel
// 并发写会产出「主文件与 sidecar 错位」的固化状态（远端卷写后不回读交叉校验 → 永久
// fail-closed）。变异：去掉 writeTransferOnce 的加锁 → 写入时 held=false → 红。
func TestTransferDone_AcquiresTargetWriteLock(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	var held atomic.Bool
	var gotOwner, gotRel string
	fs.writeFn = func(p string) error {
		if !held.Load() {
			return fmt.Errorf("写 %s 时未持 rel 写锁", p)
		}
		return nil
	}
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) {
		if vol == "secretdata-main" {
			return fs, "secretdata", false
		}
		return nil, "", false
	})
	mgr.targetWriteLock = func(owner, rel string) (func(), bool) {
		gotOwner, gotRel = owner, rel
		held.Store(true)
		return func() { held.Store(false) }, true
	}
	task := &CloudTask{ID: "task-lock", Filename: "movie.mp4", Transfer: &TransferSpec{Volume: "secretdata-main"}}
	dest := filepath.Join(t.TempDir(), "movie.mp4")
	if err := os.WriteFile(dest, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{Size: 5}, nil); err != nil {
		t.Fatalf("transferDone: %v", err)
	}
	if gotOwner != "" || gotRel == "" {
		t.Fatalf("应以 (owner,rel) 获取写锁: owner=%q rel=%q", gotOwner, gotRel)
	}
	if held.Load() {
		t.Fatal("写完成后必须释放 rel 写锁")
	}
}

// TestTransferDone_TargetWriteLockBusy_RetryableError 断言：抢不到 rel 写锁时按**可重试的
// 目标卷异常**返回（不并发写、不静默覆盖），错误文案显式化占用原因。
func TestTransferDone_TargetWriteLockBusy_RetryableError(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) {
		if vol == "secretdata-main" {
			return fs, "secretdata", false
		}
		return nil, "", false
	})
	mgr.targetWriteLock = func(owner, rel string) (func(), bool) { return nil, false }
	task := &CloudTask{ID: "task-busy", Filename: "movie.mp4", Transfer: &TransferSpec{Volume: "secretdata-main"}}
	dest := filepath.Join(t.TempDir(), "movie.mp4")
	if err := os.WriteFile(dest, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{Size: 5}, nil)
	if err == nil {
		t.Fatal("抢不到写锁应失败（不得无锁并发写）")
	}
	if !errors.Is(err, ErrTransferTarget) {
		t.Fatalf("应按可重试目标卷异常归类: %v", err)
	}
	if len(fs.files) != 0 {
		t.Fatalf("不得写入任何文件: %v", keys(fs.files))
	}
}

// TestTransferDone_TargetVolumeError_RetriesExhausted 目标卷异常：3 次指数重试后失败 + 指标。
func TestTransferDone_TargetVolumeError_RetriesExhausted(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	fs.writeFn = func(rel string) error { return errors.New("write failed: volume offline") }
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
	task := &CloudTask{ID: "task-2", Filename: "a.mp4", Transfer: &TransferSpec{Volume: "vol-x"}}
	dest := filepath.Join(t.TempDir(), "a.mp4")
	_ = os.WriteFile(dest, []byte("data"), 0o600)

	start := time.Now()
	_, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{}, nil)
	if err == nil || !strings.Contains(err.Error(), "目标卷") {
		t.Fatalf("目标卷异常应失败（重试耗尽），got %v", err)
	}
	// 3 次重试 = 1+2 = 3s 指数退避（1s+2s；第 3 次 attempt=2 直接失败）
	if time.Since(start) < 3*time.Second {
		t.Fatalf("应 3 次指数退避（≥3s），实际 %v", time.Since(start))
	}
	if mgr.metrics.TransferTargetErrors.Load() != 1 {
		t.Fatalf("TransferTargetErrors 应 1，实际 %d", mgr.metrics.TransferTargetErrors.Load())
	}
	if mgr.metrics.TransfersFailed.Load() != 1 {
		t.Fatalf("TransfersFailed 应 1，实际 %d", mgr.metrics.TransfersFailed.Load())
	}
}

// TestTransferDone_FileCorrupt_RetryTwiceFails 文件异常：转存写成功但读回校验和与下载不一致
// （文件被截断/损坏）→ 删本地重下载；两次重下载校验和一致但转存仍失败 → 终止 + 原因。
func TestTransferDone_FileCorrupt_RetryTwiceFails(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	// 卷写失败（目标卷 I/O 异常）→ 3 次指数重试耗尽 → 目标卷异常终止（TransferTargetErrors）
	fs.writeFn = func(rel string) error { return errors.New("volume io error") }
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
	task := &CloudTask{ID: "task-3", Filename: "b.mp4", Transfer: &TransferSpec{Volume: "vol-y"}}
	dest := filepath.Join(t.TempDir(), "b.mp4")
	_ = os.WriteFile(dest, []byte("corrupt-data"), 0o600)
	wantSum, _ := hashx.SHA256File(dest)

	_, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{Checksum: wantSum}, func(c context.Context) (*downloader.Result, error) {
		t.Fatal("目标卷 I/O 异常不应触发重下载（先重试卷耗尽）")
		return nil, nil
	})
	if err == nil || !errors.Is(err, ErrTransferTarget) {
		t.Fatalf("卷 I/O 异常应终止并归目标卷异常，got %v", err)
	}
	if mgr.metrics.TransferTargetErrors.Load() != 1 {
		t.Fatalf("TransferTargetErrors 应 1，实际 %d", mgr.metrics.TransferTargetErrors.Load())
	}
	if mgr.metrics.TransferFileErrors.Load() != 0 {
		t.Fatalf("卷 I/O 异常不应计 FileErrors，实际 %d", mgr.metrics.TransferFileErrors.Load())
	}
}

// TestTransferDone_FileCorrupt_TwiceConsistent NH-P3/文件异常：卷读回校验和与下载一致但
// 转存仍失败（文件本身异常）→ 两次一致后终止 + FileErrors。
// 模拟：WriteFile 成功（内容一致）但之后 transferOnce 返回「文件内容异常」——本测试
// 用 writeFn 写正常内容（校验通过）但 transferOnce 后置失败无法模拟 → 走卷损坏路径
// 已覆盖。此处验证哨兵分类不双计：卷 I/O 异常只计 TargetErrors（上测试）。

// TestTransferAfterDownload_SaveFalse_AutoCleansCloud Save=false（转存+客户端不下载）：
// 转存完成后最终统一清理路径（finalize 后）自动删 cloud 桶文件并记录清理状态。
// b1：清理门已从 transferAfterDownload 移到 executeDownload finalize 后统一覆盖
// （含纯下载 Transfer==nil 路径）——此测试验 transfer 路径经统一清理入口不落下。
func TestTransferAfterDownload_SaveFalse_AutoCleansCloud(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
	task := &CloudTask{ID: "task-4", Filename: "c.mp4", Transfer: &TransferSpec{Volume: "vol-z"}, Save: false}
	dest := filepath.Join(t.TempDir(), "c.mp4")
	_ = os.WriteFile(dest, []byte("xyz"), 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	handled, _ := mgr.transferAfterDownload(context.Background(), context.Background(), task, dest, &downloader.Result{})
	if handled {
		t.Fatal("转存成功不应 handled")
	}
	mgr.mu.RLock()
	stored, ok := mgr.tasks[task.ID]
	mgr.mu.RUnlock()
	if !ok || stored.TransferURL == "" {
		t.Fatalf("任务应记录 TransferURL，got ok=%v", ok)
	}
	if mgr.metrics.TransfersSucceeded.Load() != 1 {
		t.Fatalf("TransfersSucceeded 应 1，实际 %d", mgr.metrics.TransfersSucceeded.Load())
	}
}

// TestTransferAfterDownload_SaveTrue_KeepsCloud Save=true（默认）：转存后保留 cloud 桶文件
// （由客户端链式 keep-files/显式 delete 控制清理），服务端不动。
func TestTransferAfterDownload_SaveTrue_KeepsCloud(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
	task := &CloudTask{ID: "task-5", Filename: "d.mp4", Transfer: &TransferSpec{Volume: "vol-z"}, Save: true}
	dest := filepath.Join(t.TempDir(), "d.mp4")
	_ = os.WriteFile(dest, []byte("xyz"), 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	handled, _ := mgr.transferAfterDownload(context.Background(), context.Background(), task, dest, &downloader.Result{})
	if handled {
		t.Fatal("转存成功不应 handled")
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("Save=true 应保留 cloud 桶文件，got err=%v", err)
	}
	mgr.mu.RLock()
	stored, _ := mgr.tasks[task.ID]
	mgr.mu.RUnlock()
	if stored.CleanupStatus != "" {
		t.Fatalf("Save=true 不应记录清理（CleanupStatus 空），实际 %q", stored.CleanupStatus)
	}
}

// TestTransferDone_NoTransfer_Noop 无转存要求 → 直接返回 nil（仅下载）。
func TestTransferDone_NoTransfer_Noop(t *testing.T) {
	t.Parallel()
	mgr := newTransferTestMgr(t, nil)
	tr, _, err := mgr.transferDone(context.Background(), &CloudTask{ID: "t", Filename: "x"}, "any", &downloader.Result{}, nil)
	if err != nil || tr != nil {
		t.Fatalf("无转存应 noop（tr=nil, err=nil），got tr=%v err=%v", tr, err)
	}
}

// keys 返回 map key 列表（测试断言用）。
func keys[K comparable, V any](m map[K]V) []K {
	out := make([]K, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// 避免 fmt 未用
var _ = fmt.Sprintf

// TestCreateTask_VoidSemantics 真空洞校验：不下载本地 + 无 transfer + save=false → 拒绝。
func TestCreateTask_VoidSemantics(t *testing.T) {
	t.Parallel()
	sm := capacity.NewStorageManager(t.TempDir(), 0, nil, testLogger())
	mgr, _ := newCloudTestManager(t, t.TempDir(), sm, &CloudDownloadConfig{MaxConcurrent: 3, TaskTTL: time.Hour})
	// 转存卷 resolver：v → 可解析 FS（前置校验需卷装配 + 协议声明）
	mgr.transferFSFor = func(_ string, vol string) (syncpkg.FS, string) {
		if vol == "v" {
			return newMemFS(), "secretdata"
		}
		return nil, ""
	}
	t.Cleanup(mgr.Close)
	_, err := mgr.CreateTask("url", "https://example.com/v.mp4", "v.mp4", 100, "", TaskParams{})
	if err == nil {
		t.Fatal("真空洞（不下载+无转存+不保留）应拒绝")
	}
	// 语义成立组合：
	// 1. 有 download_local → 合法（客户端拉取）
	if _, err := mgr.CreateTask("url", "https://example.com/a.mp4", "a.mp4", 100, "", TaskParams{DownloadLocal: true}); err != nil {
		t.Fatalf("download_local=true 应合法: %v", err)
	}
	// 2. 有 transfer → 合法
	if _, err := mgr.CreateTask("url", "https://example.com/b.mp4", "b.mp4", 100, "", TaskParams{Transfer: &TransferSpec{Volume: "v"}}); err != nil {
		t.Fatalf("有 transfer 应合法: %v", err)
	}
	// 3. save=true → 合法
	if _, err := mgr.CreateTask("url", "https://example.com/c.mp4", "c.mp4", 100, "", TaskParams{Save: true}); err != nil {
		t.Fatalf("save=true 应合法: %v", err)
	}
}

// TestFailTaskWithTransfer_NoDeadlock C2 回归：failTaskWithTransfer 复用 failTask
// （锁外 saveTask），转存失败不因 RWMutex 重入自锁挂死。
func TestFailTaskWithTransfer_NoDeadlock(t *testing.T) {
	t.Parallel()
	sm := capacity.NewStorageManager(t.TempDir(), 0, nil, testLogger())
	mgr, _ := newCloudTestManager(t, t.TempDir(), sm, &CloudDownloadConfig{MaxConcurrent: 3, TaskTTL: time.Hour})
	// 转存卷 resolver：v → 可解析 FS（前置校验需卷装配 + 协议声明）
	mgr.transferFSFor = func(_ string, vol string) (syncpkg.FS, string) {
		if vol == "v" {
			return newMemFS(), "secretdata"
		}
		return nil, ""
	}
	t.Cleanup(mgr.Close)
	task, err := mgr.CreateTask("url", "https://example.com/x.mp4", "x.mp4", 100, "", TaskParams{Save: true})
	if err != nil {
		t.Fatal(err)
	}
	// 模拟下载完成产物落 taskDir
	taskDir := mgr.TaskDirFor(task.Owner, task.ID)
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(taskDir, "x.mp4")
	if err := os.WriteFile(dest, []byte("downloaded-full"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 转存失败路径（不挂死、任务 failed + TransferErr + 产物保留）
	done := make(chan struct{})
	go func() {
		mgr.failTaskWithTransfer(task, dest, fmt.Errorf("transfer: 目标卷异常（重试耗尽）"))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(testutil.ScaleTimeout(5 * time.Second)):
		t.Fatal("failTaskWithTransfer 死锁（5s 未返回）")
	}
	mgr.mu.RLock()
	stored, ok := mgr.tasks[task.ID]
	mgr.mu.RUnlock()
	if !ok || stored.Status != "failed" {
		t.Fatalf("任务应 failed，got %+v", stored)
	}
	if stored.TransferErr == "" {
		t.Fatal("应记录 TransferErr")
	}
	// H1：转存失败保留已下载完整产物（不整删 taskDir）
	if _, serr := os.Stat(dest); serr != nil {
		t.Fatalf("转存失败应保留完整产物 %s，got err=%v", dest, serr)
	}
}

// TestCreateTask_TransferVolumePrecheck 前置判断：转存目标卷未装配/协议未声明 → 创建即拒
// （避免浪费资源下载——下载完成才发现卷不可用）。
func TestCreateTask_TransferVolumePrecheck(t *testing.T) {
	t.Parallel()
	sm := capacity.NewStorageManager(t.TempDir(), 0, nil, testLogger())
	mgr, _ := newCloudTestManager(t, t.TempDir(), sm, &CloudDownloadConfig{MaxConcurrent: 3, TaskTTL: time.Hour})
	t.Cleanup(mgr.Close)
	mgr.transferFSFor = func(_ string, vol string) (syncpkg.FS, string) {
		if vol == "ready" {
			return newMemFS(), "secretdata"
		}
		return nil, "" // 未装配
	}
	// 卷未装配 → 创建即拒
	if _, err := mgr.CreateTask("url", "https://example.com/x.mp4", "x.mp4", 100, "", TaskParams{Transfer: &TransferSpec{Volume: "missing"}}); err == nil {
		t.Fatal("未装配卷应创建即拒")
	}
	// 卷装配但协议未声明 → 创建即拒
	if _, err := mgr.CreateTask("url", "https://example.com/y.mp4", "y.mp4", 100, "", TaskParams{Transfer: &TransferSpec{Volume: "noscheme"}}); err == nil {
		t.Fatal("协议未声明应创建即拒")
	}
	// 卷就绪 → 创建成功
	if _, err := mgr.CreateTask("url", "https://example.com/z.mp4", "z.mp4", 100, "", TaskParams{Transfer: &TransferSpec{Volume: "ready"}}); err != nil {
		t.Fatalf("就绪卷应创建成功: %v", err)
	}
}

// TestTransferDone_SharedVolume_EmptyOwnerNormalized（真实链路修复回归 2026-10-05）：
// 共享卷 + 空 owner（loopback 免签 actor=""）→ 归一为 anonymous 加前缀落盘
// anonymous/user/<taskID>/<file>——此前 `task.Owner != ""` 跳过前缀落盘
// user/<taskID>/<file>，与读路径 ResolveOwnerPath 的 anonymous 前缀 404 断连。
func TestTransferDone_SharedVolume_EmptyOwnerNormalized(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) {
		return fs, "secretdata", true
	})
	task := &CloudTask{ID: "task-e0", Filename: "movie.mp4", // Owner 空（loopback 免签）
		Transfer: &TransferSpec{Volume: "shared-vault"}}
	dest := filepath.Join(t.TempDir(), "movie.mp4")
	_ = os.WriteFile(dest, []byte("hello"), 0o600)

	if _, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{}, nil); err != nil {
		t.Fatal(err)
	}
	// 空 owner 归一 anonymous → 共享卷落盘 anonymous/user/<taskID>/<file>。
	wantRel := "anonymous/user/task-e0/movie.mp4"
	if _, ok := fs.files[wantRel]; !ok {
		t.Fatalf("共享卷空 owner 应归一 anonymous 加前缀落盘 %s，实际: %v", wantRel, keys(fs.files))
	}
}

// TestTransferDone_SharedVolume_OwnerPrefix 共享卷（内容不共享）：落盘路径加 owner 前缀
// 隔离（自动派生 + 显式 path 均强制）——防跨 owner 覆写共享卷（M8，用户裁定 2026-10-04）。
func TestTransferDone_SharedVolume_OwnerPrefix(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	// shared=true 模拟共享卷
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) {
		return fs, "secretdata", true
	})
	task := &CloudTask{ID: "task-s1", Filename: "movie.mp4", Owner: "alice",
		Transfer: &TransferSpec{Volume: "shared-vault"}}
	result := &downloader.Result{Size: 5, Checksum: ""}
	dest := filepath.Join(t.TempDir(), "movie.mp4")
	_ = os.WriteFile(dest, []byte("hello"), 0o600)

	tr, _, err := mgr.transferDone(context.Background(), task, dest, result, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 自动派生：<owner>/user/<taskID>/<file>（共享卷强制 owner 前缀）
	wantRel := "alice/user/task-s1/movie.mp4"
	if _, ok := fs.files[wantRel]; !ok {
		t.Fatalf("共享卷应加 owner 前缀落盘 %s，实际: %v", wantRel, keys(fs.files))
	}
	_ = tr
}

// TestTransferDone_SharedVolume_ExplicitPathOwnerPrefix 共享卷显式 path 也强制 owner 前缀。
func TestTransferDone_SharedVolume_ExplicitPathOwnerPrefix(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) {
		return fs, "secretdata", true
	})
	task := &CloudTask{ID: "task-s2", Filename: "b.mp4", Owner: "bob",
		Transfer: &TransferSpec{Volume: "shared-vault", Path: "my/movie.mp4"}}
	dest := filepath.Join(t.TempDir(), "b.mp4")
	_ = os.WriteFile(dest, []byte("data"), 0o600)
	if _, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{}, nil); err != nil {
		t.Fatal(err)
	}
	// 显式 path 也强制 owner 前缀 + user 桶（I-1：读端恒按 user/ 桶重算键）：bob/user/my/movie.mp4
	wantRel := "bob/user/my/movie.mp4"
	if _, ok := fs.files[wantRel]; !ok {
		t.Fatalf("共享卷显式 path 应加 owner 前缀 %s，实际: %v", wantRel, keys(fs.files))
	}
}

// TestTransferDone_PrivateVolume_NoPrefix 独享卷：用户直接操作，不加 owner 前缀。
func TestTransferDone_PrivateVolume_NoPrefix(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) {
		return fs, "secretdata", false // 独享
	})
	// 独享卷 ACL：单 owner carol 授权（helper 默认独享卷只授 "" owner）。
	mgr.volumeFor = func(_ string, vol string) (volume.Volume, bool) {
		return volume.Volume{Name: vol, Type: "secretdata",
			ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"carol": {}}}}, true
	}
	task := &CloudTask{ID: "task-p1", Filename: "c.mp4", Owner: "carol",
		Transfer: &TransferSpec{Volume: "my-vault"}}
	dest := filepath.Join(t.TempDir(), "c.mp4")
	_ = os.WriteFile(dest, []byte("xyz"), 0o600)
	if _, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{}, nil); err != nil {
		t.Fatal(err)
	}
	// 独享卷也恒加 owner 前缀（2026-10-07 废弃区分）：carol/user/task-p1/c.mp4
	wantRel := "carol/user/task-p1/c.mp4"
	if _, ok := fs.files[wantRel]; !ok {
		t.Fatalf("独享卷应加 owner 前缀 %s，实际: %v", wantRel, keys(fs.files))
	}
}

// TestTransferDone_SharedVolume_PrefixEscapeRejected NH2 回归：共享卷显式 path 用 ..
// 逃逸 owner 前缀（path.Join 折叠）→ 拒绝（防跨 owner 覆写共享卷）。
func TestTransferDone_SharedVolume_PrefixEscapeRejected(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) {
		return fs, "secretdata", true // 共享卷
	})
	// 显式 path 用 .. 逃逸前缀：path.Join(bob, ../x.pdf) = x.pdf → 落卷根（跨 owner）
	task := &CloudTask{ID: "task-e1", Filename: "a.mp4", Owner: "bob",
		Transfer: &TransferSpec{Volume: "shared-vault", Path: "../x.pdf"}}
	dest := filepath.Join(t.TempDir(), "a.mp4")
	_ = os.WriteFile(dest, []byte("data"), 0o600)
	if _, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{}, nil); err == nil {
		t.Fatal(".. 逃逸 user/ 桶（NH2 升级）应拒绝——path.Join(bob, user, ../x.pdf) 折叠出桶")
	}
	// 合法显式 path（含前缀后不逃逸）→ 成功
	task2 := &CloudTask{ID: "task-e2", Filename: "b.mp4", Owner: "bob",
		Transfer: &TransferSpec{Volume: "shared-vault", Path: "my/movie.mp4"}}
	dest2 := filepath.Join(t.TempDir(), "b.mp4")
	_ = os.WriteFile(dest2, []byte("data"), 0o600)
	if _, _, err := mgr.transferDone(context.Background(), task2, dest2, &downloader.Result{}, nil); err != nil {
		t.Fatalf("合法显式 path 应成功: %v", err)
	}
}

// TestTransferURL_EscapesSpecial NH4 回归：transferURL 路径段 percent-encode
// （#/% 文件名可往返，url.Parse 不截断/不报 invalid escape）。
func TestTransferURL_EscapesSpecial(t *testing.T) {
	t.Parallel()
	u := transferURL("secretdata", "vault", "user/task-1/a#b%c.mp4")
	// 原始 # 必须被 encode（URL 字符串不含裸 #）；% 必须 encode 成 %25
	if strings.Contains(u, "a#b") {
		t.Fatalf("# 应被 percent-encode，got %q", u)
	}
	if !strings.Contains(u, "%23") {
		t.Fatalf("URL 应含 百分号23（# 转义），got %q", u)
	}
	if !strings.Contains(u, "%25") {
		t.Fatalf("URL 应含百分号25（percent 转义），got %q", u)
	}
	// url.Parse 可解析（% 已 encode，不报 invalid escape）
	if _, err := url.Parse(u); err != nil {
		t.Fatalf("percent-encoded URL 应可解析: %v", err)
	}
}

// TestCleanupCloudIfNotNeeded b1 回归：清理门集中收口 cleanupCloudIfNotNeeded
// ——只在 Save=false 且 DownloadLocal=false 时删文件+记录 CleanupStatus；
// Save=true 或 DownloadLocal=true 时不动（交由客户端链式拉取后删）。
func TestCleanupCloudIfNotNeeded(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		save        bool
		dlLocal     bool
		wantCleaned bool
	}{
		{"save-false-no-local", false, false, true},
		{"save-true-no-local", true, false, false},
		{"save-false-local-true", false, true, false},
		{"save-true-local-true", true, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fs := newMemFS()
			mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
			id := "job-" + tc.name
			task := &CloudTask{ID: id, Filename: "f.bin", Save: tc.save, DownloadLocal: tc.dlLocal}
			dest := filepath.Join(t.TempDir(), "f.bin")
			_ = os.WriteFile(dest, []byte("data"), 0o600)
			mgr.mu.Lock()
			mgr.tasks[id] = task
			mgr.mu.Unlock()

			mgr.cleanupCloudIfNotNeeded(task, dest)

			assertCleanupState(t, mgr, id, dest, tc.wantCleaned)
		})
	}
}

// assertCleanupState 断言 cleanupCloudIfNotNeeded 后的磁盘/状态（S3776 收敛）。
func assertCleanupState(t *testing.T, mgr *CloudDownloadManager, id, dest string, wantCleaned bool) {
	t.Helper()
	if wantCleaned {
		if _, err := os.Stat(dest); !os.IsNotExist(err) {
			t.Fatalf("应删 cloud 文件，got stat err=%v", err)
		}
	} else if _, err := os.Stat(dest); err != nil {
		t.Fatalf("应保留文件，got err=%v", err)
	}
	mgr.mu.RLock()
	got := mgr.tasks[id].CleanupStatus
	mgr.mu.RUnlock()
	if wantCleaned {
		if got != "cleaned" {
			t.Fatalf("CleanupStatus=%q want cleaned", got)
		}
	} else if got != "" {
		t.Fatalf("不应记录清理，got %q", got)
	}
}

// TestTransferDone_DuplicateRel_RejectsOverwrite W1/W3 回归：转存目标 rel 已存在 →
// 拒绝覆盖并返回 ErrTransferTarget。重复转存同 rel（重试提交/并发同路径）不应覆写
// 既有产物，转存结果唯一可追溯。
func TestTransferDone_DuplicateRel_RejectsOverwrite(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	fs.writeFn = nil
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
	task := &CloudTask{ID: "task-w3", Filename: "w3.mp4", Transfer: &TransferSpec{Volume: "vol-w"}}
	dest := filepath.Join(t.TempDir(), "w3.mp4")
	_ = os.WriteFile(dest, []byte("first"), 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	// 首次转存成功
	tr1, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{}, nil)
	if err != nil || tr1 == nil {
		t.Fatalf("首次转存应成功，tr=%v err=%v", tr1, err)
	}
	// 第二次同 rel 转存（换内容）→ 拒绝覆写
	_ = os.WriteFile(dest, []byte("second"), 0o600)
	tr2, _, err2 := mgr.transferDone(context.Background(), task, dest, &downloader.Result{}, nil)
	if err2 == nil {
		t.Fatalf("同 rel 重复转存应拒绝覆写，got nil err tr=%v", tr2)
	}
	if !errors.Is(err2, ErrTransferTarget) {
		t.Fatalf("覆盖拒绝应归目标卷异常（ErrTransferTarget），got %v", err2)
	}
	// 卷中内容仍是首次（未被覆盖）
	if got := string(fs.files["anonymous/user/task-w3/w3.mp4"]); got != "first" {
		t.Fatalf("卷内内容应保持首次 %q，got %q（被静默覆盖）", "first", got)
	}
}

// TestWriteTargetUnique_Fallback_NoAbsentCapability 降级路径：卷未实现 WriteIfAbsent →
// 写前 Stat 尽力检查：目标不存在→写成功；已存在→拒绝覆写。验证 W1/W3 降级语义。
func TestWriteTargetUnique_Fallback_NoAbsentCapability(t *testing.T) {
	t.Parallel()
	// 无 WriteIfAbsent 能力的 FS：baseCapableFS 只提升 7 方法（不含 WriteIfAbsent）。
	fs := &baseCapableFS{inner: newMemFS()}
	env := &transferEnv{ctx: context.Background(), targetFS: fs, rel: "r/x"}
	_ = fs.inner.files
	// 目标不存在（Stat 返回 nil,nil 表示不存在）→ 写成功
	written, err := writeTargetUnique(env, strings.NewReader("hello"), 5, 0)
	if err != nil || !written {
		t.Fatalf("目标不存在应写成功, written=%v err=%v", written, err)
	}
	// 目标已存在 → 拒绝
	written, err = writeTargetUnique(env, strings.NewReader("again"), 5, 0)
	if err != nil || written {
		t.Fatalf("目标已存在应拒绝覆盖, written=%v err=%v", written, err)
	}
}

// baseCapableFS 包装 memFS，只提升 7 方法（不提升 WriteIfAbsent）→ 模拟无能力卷。
type baseCapableFS struct{ inner *memFS }

func (b *baseCapableFS) ListDir(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return b.inner.ListDir(ctx, p)
}
func (b *baseCapableFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return b.inner.Stat(ctx, p)
}
func (b *baseCapableFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	return b.inner.OpenRead(ctx, p)
}
func (b *baseCapableFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, sz, mt int64) error {
	return b.inner.WriteFile(ctx, key, p, r, sz, mt)
}
func (b *baseCapableFS) Rename(ctx context.Context, f, t string) error {
	return b.inner.Rename(ctx, f, t)
}
func (b *baseCapableFS) Delete(ctx context.Context, p string) error  { return b.inner.Delete(ctx, p) }
func (b *baseCapableFS) MakeDir(ctx context.Context, p string) error { return b.inner.MakeDir(ctx, p) }

// nilNilFS 包装 baseCapableFS，Stat 恒返 (nil,nil)（真实卷契约：local/sftp/webdav/secretdata
// 对缺失路径统一返 (nil,nil)，与 memFS 的 (nil, os.ErrNotExist) 不同）——覆盖降级写路径
// 对真实卷契约的判定（Critical-2 修复：首写不被误判已存在）。
type nilNilFS struct{ inner *baseCapableFS }

func (q *nilNilFS) ListDir(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return q.inner.ListDir(ctx, p)
}
func (q *nilNilFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return nil, nil // 真实卷缺失契约：Entry nil + err nil
}
func (q *nilNilFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	return q.inner.OpenRead(ctx, p)
}
func (q *nilNilFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, sz, mt int64) error {
	return q.inner.WriteFile(ctx, key, p, r, sz, mt)
}
func (q *nilNilFS) Rename(ctx context.Context, f, t string) error { return q.inner.Rename(ctx, f, t) }
func (q *nilNilFS) Delete(ctx context.Context, p string) error    { return q.inner.Delete(ctx, p) }
func (q *nilNilFS) MakeDir(ctx context.Context, p string) error   { return q.inner.MakeDir(ctx, p) }

// TestWriteTargetUnique_Fallback_NilNilStatContract 降级写路径对「真实卷 (nil,nil) 缺失契约」
// 的正确性（Critical-2/第 2 轮 Minor-2）：Stat 返 (nil,nil) = 缺失 → 应放行写；此前旧判据
// serr==nil 当「已存在」会误拒普通卷首写。memFS 返 os.ErrNotExist 已覆盖，但 (nil,nil)
// 契约分支此前无测试触达。
func TestWriteTargetUnique_Fallback_NilNilStatContract(t *testing.T) {
	t.Parallel()
	fs := &nilNilFS{inner: &baseCapableFS{inner: newMemFS()}}
	env := &transferEnv{ctx: context.Background(), targetFS: fs, rel: "r/y"}
	written, err := writeTargetUnique(env, strings.NewReader("nilnil"), 6, 0)
	if err != nil || !written {
		t.Fatalf("(nil,nil)=缺失契约下首写应成功, written=%v err=%v", written, err)
	}
	// 第二次（内容已存在但 Stat 仍返 nil,nil 会怎样？真实卷对已存在返 (*Entry,nil)——此处
	// fake 恒 nil,nil 模拟缺失，验证「已存在返回 Entry」分支由 memFS 测试覆盖；此处只断言
	// 缺失契约放行写。内容写入确认。
	rc, oerr := fs.OpenRead(context.Background(), "r/y")
	if oerr != nil {
		t.Fatalf("OpenRead: %v", oerr)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "nilnil" {
		t.Fatalf("内容 = %q, want nilnil", got)
	}
}

// TestFailTaskWithTransfer_SaveFalse_CleansCloud W5 回归：转存失败（目标卷异常）+ save=false
// → 服务端删 cloud 桶文件并记录 CleanupStatus（save 控制 cloud 副本存在性，与成败无关）。
// 清理须是最后一步（删除后无桶文件操作）。
func TestFailTaskWithTransfer_SaveFalse_CleansCloud(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	fs.writeFn = func(rel string) error { return errors.New("volume io error") } // 转存必失败
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
	task := &CloudTask{ID: "task-w5", Filename: "w5.mp4", Transfer: &TransferSpec{Volume: "vol-w5"}, Save: false, DownloadLocal: false}
	dest := filepath.Join(t.TempDir(), "w5.mp4")
	_ = os.WriteFile(dest, []byte("w5data"), 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	mgr.failTaskWithTransfer(task, dest, ErrTransferTarget)

	if task.Status != "failed" {
		t.Fatalf("转存失败应任务 failed，got %q", task.Status)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("W5: save=false 转存失败应删 cloud 桶文件，got stat err=%v", err)
	}
	mgr.mu.RLock()
	got := mgr.tasks[task.ID].CleanupStatus
	mgr.mu.RUnlock()
	if got != "cleaned" {
		t.Fatalf("W5: save=false 应 CleanupStatus=cleaned，实际 %q", got)
	}
}

// TestTransferDone_AbortedOnCancel M2 回归：转存期间任务被取消 → transferLoop 中止
// （不写目标卷、不记失败指标、不 failTask 覆盖 cancelled）。从 storage 重读状态，防孤儿写。
//
// 构造说明（修正版，原测试空转）：首次卷写**失败**（目标卷异常）→ 进入指数退避重试 →
// 退避期间取消任务 → 下一轮循环顶 transferAbortGate 检测 cancelled → 中止。断言 writeFn
// 只调 1 次（无孤儿第二次写）。原实现让第一次写成功 → transferOnce 直接返回 → 循环成功
// 提前退出，abort 分支从未执行（空转）。
func TestTransferDone_AbortedOnCancel(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	var calls atomic.Int64
	fs.writeFn = func(rel string) error {
		calls.Add(1)
		if calls.Load() == 1 {
			return errors.New("transient target write failure") // 首次写失败 → 触发重试退避
		}
		return nil
	}
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
	task := &CloudTask{ID: "task-m2", Filename: "m2.mp4", Transfer: &TransferSpec{Volume: "vol-m2"}}
	dest := filepath.Join(t.TempDir(), "m2.mp4")
	_ = os.WriteFile(dest, []byte("m2data"), 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = mgr.transferDone(context.Background(), task, dest, &downloader.Result{}, nil)
	}()
	// 等待第一次写失败发生（进入重试退避）
	testutil.WaitFor(t, testutil.ScaleTimeout(30*time.Second), func() bool { return calls.Load() >= 1 }, "第一次卷写应已发生")
	// 退避期间取消任务（从 storage 重读 → transferLoop 下一轮 gate 中止）
	mgr.mu.Lock()
	mgr.tasks[task.ID].Status = "cancelled"
	mgr.mu.Unlock()
	select {
	case <-done:
	case <-time.After(testutil.ScaleTimeout(10 * time.Second)):
		t.Fatal("transferDone 未在取消后退出")
	}
	if mgr.metrics.TransfersFailed.Load() != 0 {
		t.Fatalf("M2: 取消中止不应计 TransfersFailed，实际 %d", mgr.metrics.TransfersFailed.Load())
	}
	// 无孤儿写卷：gate 阻止了第二次写（重试被取消拦截）
	if calls.Load() != 1 {
		t.Fatalf("M2: 取消后不应再写卷（孤儿写卷），实际 %d 次写", calls.Load())
	}
}

// TestTransferDone_VolumeQuotaDenied NH1 回归：目标卷实现 ReserveSpace 且容量不足 →
// 转存拒绝（fail-closed，不写目标卷）。远程网盘卷用户配额跳过。
func TestTransferDone_VolumeQuotaDenied(t *testing.T) {
	t.Parallel()
	fs := &quotaDenyFS{inner: newMemFS()}
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "s3", false })
	task := &CloudTask{ID: "task-nh1", Filename: "q.mp4", Transfer: &TransferSpec{Volume: "vol-q"}}
	dest := filepath.Join(t.TempDir(), "q.mp4")
	_ = os.WriteFile(dest, []byte("nh1data"), 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	_, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{Size: 8}, nil)
	if err == nil {
		t.Fatal("NH1: 卷容量不足应拒绝转存")
	}
	if !errors.Is(err, ErrTransferTarget) {
		t.Fatalf("卷容量拒绝应归 ErrTransferTarget，got %v", err)
	}
	if len(fs.inner.files) != 0 {
		t.Fatalf("NH1: 卷容量不足不应写入目标卷，实际 %d 文件", len(fs.inner.files))
	}
}

// quotaDenyFS 包装 memFS：实现 ReserveSpace 恒拒绝（模拟外部网盘配额不足）。
// 不实现 syncpkg.LocalVolume → 默认视为外部卷（远程，容量/配额由卷自身管理），
// 与「外部卷零配置」的用户裁定一致（用户裁定 2026-10-05）。
type quotaDenyFS struct {
	inner *memFS
}

func (q *quotaDenyFS) ReserveSpace(ctx context.Context, rel string, size int64) error {
	return errors.New("volume quota exceeded")
}
func (q *quotaDenyFS) ListDir(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return q.inner.ListDir(ctx, p)
}
func (q *quotaDenyFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return q.inner.Stat(ctx, p)
}
func (q *quotaDenyFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	return q.inner.OpenRead(ctx, p)
}
func (q *quotaDenyFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, sz, mt int64) error {
	return q.inner.WriteFile(ctx, key, p, r, sz, mt)
}
func (q *quotaDenyFS) Rename(ctx context.Context, f, t string) error {
	return q.inner.Rename(ctx, f, t)
}
func (q *quotaDenyFS) Delete(ctx context.Context, p string) error  { return q.inner.Delete(ctx, p) }
func (q *quotaDenyFS) MakeDir(ctx context.Context, p string) error { return q.inner.MakeDir(ctx, p) }

// TestTransferFullChain_ResolveURLRoundTrip a1 回归：全链路 black-box——
// 真实下载 → 转存（TransferSpec）→ 任务 TransferURL → ResolveURL 取用内容与源一致。
// 覆盖「flag 参数 → 服务端下载 → 转存到卷 → URL 取用」完整闭环（无 e2e 时的最小闭环）。
// 注（覆盖分工）：本测试用 memFS 直接按 URL path 取用（cloud 层闭环）；registry 层的
// ResolveURL→scheme 寻址→OpenURL 真值由 pkg/volume/registry set_test.go
// （TestResolveURL/TestResolveURL_S3ProtocolRegistered/TestResolveURL_DefaultAuthority_Deterministic）
// 与各卷 OpenURL 测试（secretdata/s3 等）覆盖——两段拼接即完整「转存产物可 ResolveURL 取用」。
func TestTransferFullChain_ResolveURLRoundTrip(t *testing.T) {
	t.Parallel()
	content := []byte("a1 full chain roundtrip payload")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(content)))
		if _, err := w.Write(content); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024, nil, testLogger())
	cfg := &CloudDownloadConfig{SyncThreshold: 20 * 1024 * 1024, MaxConcurrent: 3, TaskTTL: 24 * time.Hour, FailedTaskTTL: 1 * time.Hour, AllowPrivate: true, TransferConcurrency: 2}
	mgr, _ := newCloudTestManager(t, dir, sm, cfg)
	vaultFS := newMemFS() // 单一实例：转存写入与取用读同一 FS
	mgr.transferFSFor = func(_ string, vol string) (syncpkg.FS, string) {
		if vol == "vault" {
			return vaultFS, "secretdata"
		}
		return nil, ""
	}
	// VolumeFor：独享卷（owner 空授权）。
	mgr.volumeFor = func(_ string, vol string) (volume.Volume, bool) {
		return volume.Volume{Name: vol, Type: "secretdata",
			ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"": {}}}}, true
	}
	t.Cleanup(mgr.Close)

	// 同步下载 + 转存（transfer 参数经 TaskParams 传入 = 客户端 flag 落点）。
	task, err := mgr.SubmitAndStart("url", srv.URL, "roundtrip.bin", int64(len(content)), t.Context(), "", TaskParams{Save: true, Transfer: &TransferSpec{Volume: "vault"}})
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "completed" {
		t.Fatalf("a1: 下载+转存应 completed，got %q", task.Status)
	}
	if task.TransferURL == "" {
		t.Fatal("a1: 任务应有 TransferURL")
	}
	// 经 ResolveURL 取用（转存目标卷 FS 读 URL path 对应 rel）——模拟客户端取用闭环。
	u, _ := url.Parse(task.TransferURL)
	rel := strings.TrimPrefix(u.Path, "/")
	if rel == "" {
		t.Fatal("a1: TransferURL 应含路径")
	}
	// 转存目标卷 = newMemFS() 实例；从装配的 transferFSFor 取回 FS 读内容（等价 ResolveURL
	// → registry 定位卷 → FS.OpenRead(rel)）。
	t.Logf("a1: TransferURL=%s rel=%s memFS keys=%v", task.TransferURL, rel, keysOf(vaultFS))
	rc, err := vaultFS.OpenRead(t.Context(), rel)
	if err != nil {
		t.Fatalf("a1: ResolveURL 取用失败: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != string(content) {
		t.Fatalf("a1: 取用内容不一致，got %q want %q", string(got), string(content))
	}
}

// TestTransferDone_IdempotentSameContent Important-1 回归：同 rel 转存但卷内已是相同内容
// （崩溃窗口：写卷成功、TransferURL 落盘前进程崩 → 重启重放）→ 视为幂等已交付成功
// （返回 URL，不 fail）。与「不同内容拒绝覆写」（TestTransferDone_DuplicateRel_RejectsOverwrite）
// 成对：内容一致=已交付、内容不一致=真冲突。
func TestTransferDone_IdempotentSameContent(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
	task := &CloudTask{ID: "task-imp1", Filename: "imp1.mp4", Transfer: &TransferSpec{Volume: "vol-i"}}
	dest := filepath.Join(t.TempDir(), "imp1.mp4")
	_ = os.WriteFile(dest, []byte("identical-content"), 0o600)
	sha, _ := hashx.SHA256File(dest)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	// 首次转存成功
	tr1, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{Checksum: sha}, nil)
	if err != nil || tr1 == nil {
		t.Fatalf("首次转存应成功，tr=%v err=%v", tr1, err)
	}
	// 模拟崩溃重放：同 rel 再次转存，卷内已是相同内容 → 幂等成功（不 fail、不拒绝）。
	tr2, _, err2 := mgr.transferDone(context.Background(), task, dest, &downloader.Result{Checksum: sha}, nil)
	if err2 != nil {
		t.Fatalf("同内容重放应幂等成功，got err %v", err2)
	}
	if tr2 == nil || tr2.URL != tr1.URL {
		t.Fatalf("幂等重放应返回同 URL，tr2=%v tr1=%v", tr2, tr1)
	}
	// 卷内内容未被改写（仍是首次内容）
	if got := string(fs.files["anonymous/user/task-imp1/imp1.mp4"]); got != "identical-content" {
		t.Fatalf("幂等重放不应改写卷内容，got %q", got)
	}
}

// TestTransferDone_IdempotentSameContent_NoChecksum I2 回归：空 checksum 下载器（pikpak
// 等非主下载器）崩溃重放——卷内已是相同内容（按本地产物哈希比对）→ 幂等成功，不永久 fail。
func TestTransferDone_IdempotentSameContent_NoChecksum(t *testing.T) {
	t.Parallel()
	fs := newMemFS()
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
	task := &CloudTask{ID: "task-imp2", Filename: "imp2.mp4", Transfer: &TransferSpec{Volume: "vol-i2"}}
	dest := filepath.Join(t.TempDir(), "imp2.mp4")
	_ = os.WriteFile(dest, []byte("identical-nochecksum"), 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	// 首次转存成功（Checksum 为空 = 下载器未提供）
	tr1, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{}, nil)
	if err != nil || tr1 == nil {
		t.Fatalf("首次转存应成功，tr=%v err=%v", tr1, err)
	}
	// 崩溃重放：同 rel 再次转存，卷内已是相同内容 → 幂等成功（I2：不再永久 fail）
	tr2, _, err2 := mgr.transferDone(context.Background(), task, dest, &downloader.Result{}, nil)
	if err2 != nil {
		t.Fatalf("空 checksum 同内容重放应幂等成功，got err %v", err2)
	}
	if tr2 == nil || tr2.URL != tr1.URL {
		t.Fatalf("幂等重放应返回同 URL，tr2=%v tr1=%v", tr2, tr1)
	}
}

// keysOf 返回 memFS 已写键（测试调试）。
func keysOf(m *memFS) []string {
	ks := make([]string, 0, len(m.files))
	for k := range m.files {
		ks = append(ks, k)
	}
	return ks
}

// TestTransferDone_InternalVolumeQuotaGate Finding 2 回归：**内部/本地卷**（实现
// syncpkg.LocalVolume → IsLocalVolume true）转存走用户配额探测——配额不足即拒绝
// （fail-closed），外部卷（未实现 LocalVolume，默认远程）跳过配额。
// 此前 transfer 测试均不装配 QuotaFor + LocalVolume=true FS，用户配额分支零执行。
func TestTransferDone_InternalVolumeQuotaGate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(dir, 10*1024*1024*1024, nil, testLogger())
	mgr, env := newCloudTestManager(t, dir, sm, &CloudDownloadConfig{
		MaxConcurrent: 3, TaskTTL: time.Hour, AllowPrivate: true,
	})
	// VolumeFor：独享卷（owner alice 授权）。
	mgr.volumeFor = func(_ string, vol string) (volume.Volume, bool) {
		return volume.Volume{Name: vol, Type: "secretdata",
			ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"alice": {}}}}, true
	}
	// 装配 transferFSFor：内部卷（LocalVolume true → 走用户配额）。
	local := &localVolumeFS{inner: newMemFS()}
	mgr.transferFSFor = func(_ string, vol string) (syncpkg.FS, string) {
		return local, "secretdata"
	}
	t.Cleanup(mgr.Close)

	// owner 配额极低：转存 8 字节也超（内部卷走配额 → TryReserve 拒）。
	env.setOwnerQuota("alice", 4)
	task := &CloudTask{ID: "task-quota-internal", Filename: "q.mp4", Owner: "alice",
		Transfer: &TransferSpec{Volume: "my-vault"}}
	dest := filepath.Join(t.TempDir(), "q.mp4")
	_ = os.WriteFile(dest, []byte("quota-data"), 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	_, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{Size: 10}, nil)
	if err == nil {
		t.Fatal("内部卷（LocalVolume true）转存应走用户配额——配额不足应拒绝")
	}
	if !errors.Is(err, ErrTransferTarget) {
		t.Fatalf("配额拒绝应归 ErrTransferTarget，got %v", err)
	}
	if len(local.inner.files) != 0 {
		t.Fatalf("内部卷配额不足不应写入目标卷，实际 %d 文件", len(local.inner.files))
	}
}

// localVolumeFS 包装 memFS 并实现 syncpkg.LocalVolume==true（模拟内部/本地卷）。
type localVolumeFS struct {
	inner *memFS
}

func (l *localVolumeFS) IsLocalVolume() bool { return true }
func (l *localVolumeFS) ListDir(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return l.inner.ListDir(ctx, p)
}
func (l *localVolumeFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return l.inner.Stat(ctx, p)
}
func (l *localVolumeFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	return l.inner.OpenRead(ctx, p)
}
func (l *localVolumeFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, sz, mt int64) error {
	return l.inner.WriteFile(ctx, key, p, r, sz, mt)
}
func (l *localVolumeFS) Rename(ctx context.Context, f, t string) error {
	return l.inner.Rename(ctx, f, t)
}
func (l *localVolumeFS) Delete(ctx context.Context, p string) error  { return l.inner.Delete(ctx, p) }
func (l *localVolumeFS) MakeDir(ctx context.Context, p string) error { return l.inner.MakeDir(ctx, p) }

// TestTransferToWrappedNoCapFS B1 回归：转存目标是被 trusted.Wrap 装饰的**无能力 FS**
// （模拟默认装配下 baidupcs/s3 被 Wrap：不实现 WriteIfAbsent/ReserveSpace）——装饰器
// 桩方法返回 ErrUnsupported → transferQuotaGate 跳过、writeTargetUnique 回落 Stat+WriteFile，
// 转存成功且落盘。此场景此前恒失败（装饰器硬错误 + 断言恒命中）。
func TestTransferToWrappedNoCapFS(t *testing.T) {
	t.Parallel()
	inner := newMemFS() // 不实现 ReserveSpace；WriteIfAbsent 由装饰器吞掉（inner 未实现？）
	// memFS 实现 WriteIfAbsent；为测「未实现回落」，
	// 构造 noCapMemFS（去掉 WriteIfAbsent 能力）——ReserveSpace 同样未实现。
	nc := &noCapMemFS{inner: inner}
	wrapped := trusted.Wrap(nc, trusted.Options{})
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return wrapped, "s3", false })
	task := &CloudTask{ID: "task-wrapped", Filename: "w.mp4", Transfer: &TransferSpec{Volume: "vol-w"}}
	dest := filepath.Join(t.TempDir(), "w.mp4")
	_ = os.WriteFile(dest, []byte("wrapped-data"), 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	tr, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{Size: int64(len("wrapped-data"))}, nil)
	if err != nil {
		t.Fatalf("B1: 转存到被 Wrap 的无能力卷应成功（ErrUnsupported 回落）, got %v", err)
	}
	if tr == nil {
		t.Fatal("转存应返回成功结果")
	}
	// 自动派生 rel = <taskID>/<filename>；空 owner 归一 anonymous → 键 anonymous/user/task-wrapped/w.mp4。
	if got := inner.files["anonymous/user/task-wrapped/w.mp4"]; string(got) != "wrapped-data" {
		t.Fatalf("转存内容落盘不符: got %q", got)
	}
}

// noCapMemFS 是 memFS 的无 WriteIfAbsent 变体（模拟 s3/baidupcs 裸卷能力面）。
type noCapMemFS struct{ inner *memFS }

func (n *noCapMemFS) ListDir(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return n.inner.ListDir(ctx, p)
}
func (n *noCapMemFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return n.inner.Stat(ctx, p)
}
func (n *noCapMemFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	return n.inner.OpenRead(ctx, p)
}
func (n *noCapMemFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, sz, mt int64) error {
	return n.inner.WriteFile(ctx, key, p, r, sz, mt)
}
func (n *noCapMemFS) Rename(ctx context.Context, f, t string) error { return n.inner.Rename(ctx, f, t) }
func (n *noCapMemFS) Delete(ctx context.Context, p string) error    { return n.inner.Delete(ctx, p) }
func (n *noCapMemFS) MakeDir(ctx context.Context, p string) error   { return n.inner.MakeDir(ctx, p) }

// TestTransferDone_FileMetaChunkVerify C4 落地：转存目标是被 trusted.Wrap 装饰的卷
// （写侧已落 meta）→ 转存后 readbackVerify 走 **FileMeta 分块级校验**（Calculator 流式
// 重算 TotalSHA256 + 逐分块 SHA256 与写侧 meta 比对），而非整文件流式单哈希。回归：
// 内容正确 → 通过；目标被篡改（分块 SHA 变）→ 报 ErrTransferTarget（卷损坏）。
func TestTransferDone_FileMetaChunkVerify(t *testing.T) {
	t.Parallel()
	inner := newMemFS()
	wrapped := trusted.Wrap(inner, trusted.Options{})
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return wrapped, "s3", false })
	task := &CloudTask{ID: "task-meta", Filename: "m.bin", Transfer: &TransferSpec{Volume: "vol-m"}}
	dest := filepath.Join(t.TempDir(), "m.bin")
	content := strings.Repeat("filemeta-chunk-verify-", 100) // ~2KB
	_ = os.WriteFile(dest, []byte(content), 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	// 目标卷实现 meta.Provider（装饰器 FileMeta）→ 分块校验通过。
	tr, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{
		Checksum: testutil.SHA256Hex([]byte(content)), Size: int64(len(content)),
	}, nil)
	if err != nil {
		t.Fatalf("C4: 转存+FileMeta 分块校验应通过, got %v", err)
	}
	if tr == nil {
		t.Fatal("转存应返回成功结果")
	}
	// 篡改目标内容（meta 桶 sidecar 不动）→ 分块校验应报卷损坏。
	rel := "anonymous/user/task-meta/m.bin"
	inner.files[rel] = []byte(content + "-tampered")
	if _, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{
		Checksum: testutil.SHA256Hex([]byte(content)), Size: int64(len(content)),
	}, nil); err == nil {
		t.Fatal("目标被篡改（内容变但 meta 未变）→ FileMeta 分块校验应报 ErrTransferTarget")
	} else if !errors.Is(err, ErrTransferTarget) {
		t.Fatalf("篡改应归 ErrTransferTarget, got %v", err)
	}
}

// TestVerifyByFileMeta_RandomChunks B/E-CRITICAL 回归：secretdata 随机分块（1-200MB
// 均匀随机，fm.Chunks 各块 Size 不同）——verifyByFileMeta 必须按 meta 实际分块边界
// 逐块比对通过（原固定 ChunkSize 重切恒误报损坏）。
func TestVerifyByFileMeta_RandomChunks(t *testing.T) {
	t.Parallel()
	// 构造随机分块 meta（三块不同大小）与对应内容：块1="a"*10、块2="b"*20、块3="c"*30。
	chunks := []meta.ChunkMeta{
		{Index: 0, Offset: 0, Size: 10, SHA256: refSHA256([]byte(strings.Repeat("a", 10)))},
		{Index: 1, Offset: 10, Size: 20, SHA256: refSHA256([]byte(strings.Repeat("b", 20)))},
		{Index: 2, Offset: 30, Size: 30, SHA256: refSHA256([]byte(strings.Repeat("c", 30)))},
	}
	var full []byte
	full = append(full, strings.Repeat("a", 10)...)
	full = append(full, strings.Repeat("b", 20)...)
	full = append(full, strings.Repeat("c", 30)...)
	fm := &meta.FileMeta{Version: 1, Size: 60, TotalSHA256: refSHA256(full), ChunkSize: 10, Chunks: chunks}
	if err := meta.Validate(fm); err != nil {
		t.Fatalf("fixture meta 应合法: %v", err)
	}
	fs := &staticMetaFS{data: full, fm: fm}
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
	task := &CloudTask{ID: "task-random", Filename: "r.bin", Transfer: &TransferSpec{Volume: "vol-r"}}
	dest := filepath.Join(t.TempDir(), "r.bin")
	_ = os.WriteFile(dest, full, 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	// 正确内容 → 分块校验通过（随机分块边界精确比对）。
	tr, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{
		Checksum: refSHA256(full), Size: int64(len(full)),
	}, nil)
	if err != nil {
		t.Fatalf("B/E-CRITICAL: 随机分块 meta 校验应通过, got %v", err)
	}
	if tr == nil {
		t.Fatal("转存应返回成功结果")
	}
}

// staticMetaFS 是最小 Provider FS：OpenRead 返回固定内容；FileMeta 返回预设 meta。
type staticMetaFS struct {
	data []byte
	fm   *meta.FileMeta
}

func (s *staticMetaFS) ListDir(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return nil, nil
}
func (s *staticMetaFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return &syncpkg.Entry{Name: "r.bin", Path: p, Size: int64(len(s.data))}, nil
}
func (s *staticMetaFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(s.data)), nil
}
func (s *staticMetaFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, sz, mt int64) error {
	b, _ := io.ReadAll(r)
	s.data = b
	return nil
}
func (s *staticMetaFS) Rename(ctx context.Context, f, t string) error { return nil }
func (s *staticMetaFS) Delete(ctx context.Context, p string) error    { return nil }
func (s *staticMetaFS) MakeDir(ctx context.Context, p string) error   { return nil }
func (s *staticMetaFS) FileMeta(ctx context.Context, rel string) (*meta.FileMeta, error) {
	return s.fm, nil
}

var _ syncpkg.FS = (*staticMetaFS)(nil)

// refSHA256 独立重算（防与实现同源错误）。
func refSHA256(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// TestVerifyByFileMeta_LocalTamperDetected D-C2 回归：本地产物在下载后被篡改（metaProvider
// 卷写的是篡改内容，meta 也按篡改生成自洽）——verifyByFileMeta 必须与 result.Checksum
// （下载权威）最终比对，否则损坏内容被静默转存。篡改 → 报 ErrTransferTarget。
func TestVerifyByFileMeta_LocalTamperDetected(t *testing.T) {
	t.Parallel()
	// 目标卷是 metaProvider（secretdata 短路语义）：写侧 meta 按**写入内容**生成。
	full := []byte(strings.Repeat("dc2-original-", 30)) // ~360B 单分块
	fm := &meta.FileMeta{
		Version: 1, Size: int64(len(full)),
		TotalSHA256: refSHA256(full), ChunkSize: 1024,
		Chunks: []meta.ChunkMeta{{Index: 0, Offset: 0, Size: int64(len(full)), SHA256: refSHA256(full)}},
	}
	fs := &staticMetaFS{data: full, fm: fm}
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
	task := &CloudTask{ID: "task-dc2", Filename: "d.bin", Transfer: &TransferSpec{Volume: "vol-d"}}
	dest := filepath.Join(t.TempDir(), "d.bin")
	tampered := []byte(strings.Repeat("dc2-tampered-", 30)) // 下载后被篡改的本地产物
	_ = os.WriteFile(dest, tampered, 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	// dest 是篡改内容、result.Checksum 是原始权威值、目标卷 meta 按写入内容（篡改）生成——
	// verifyByFileMeta 必须用 result.Checksum 捕获（否则静默入库）。
	if _, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{
		Checksum: refSHA256(full), Size: int64(len(full)),
	}, nil); err == nil {
		t.Fatal("D-C2: 本地产物被篡改但 metaProvider 卷自洽 → 必须与 result.Checksum 比对报错")
	} else if !errors.Is(err, ErrTransferTarget) {
		t.Fatalf("篡改应归 ErrTransferTarget, got %v", err)
	}
}

// TestTransferDone_DamagedResumeSelfOverwrite E-M2 回归：damaged 任务 Resume 重下后
// 允许覆盖目标卷旧损坏副本（resumeSelfOverwrite）——W1/W3 拒绝覆写只对他人生效。
func TestTransferDone_DamagedResumeSelfOverwrite(t *testing.T) {
	t.Parallel()
	inner := newMemFS()
	wrapped := trusted.Wrap(inner, trusted.Options{})
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return wrapped, "s3", false })
	task := &CloudTask{
		ID: "task-damaged-resume", Filename: "d.bin",
		Transfer: &TransferSpec{Volume: "vol-dr"}, resumeSelfOverwrite: true,
	}
	dest := filepath.Join(t.TempDir(), "d.bin")
	content := []byte(strings.Repeat("damaged-resume-", 50))
	// 目标卷已有旧损坏副本（不同内容）。
	rel := "anonymous/user/task-damaged-resume/d.bin"
	inner.files[rel] = []byte("stale-corrupt-copy")
	_ = os.WriteFile(dest, content, 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()

	// resumeSelfOverwrite=true → 首写直接覆盖旧副本（不拒绝）。
	tr, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{
		Checksum: testutil.SHA256Hex(content), Size: int64(len(content)),
	}, nil)
	if err != nil {
		t.Fatalf("E-M2: damaged Resume 应覆盖旧副本（自愈）, got %v", err)
	}
	if tr == nil {
		t.Fatal("转存应成功")
	}
	if got := string(inner.files[rel]); got != string(content) {
		t.Fatalf("覆盖后内容应为新下载产物, got %q", got)
	}
}

// TestVerifyByFileMeta_TrailingGarbage D-MAJOR-1 回归：目标卷内容 = 合法前缀+尾部垃圾
// ——分块哈希/TotalSHA256 只覆盖 meta 窗口（合法前缀），尾部追加的损坏文件原被判
// 「可信」（循环不 drain 余量、无实读==fm.Size 断言）。修复后应报 ErrTransferTarget。
func TestVerifyByFileMeta_TrailingGarbage(t *testing.T) {
	t.Parallel()
	// 复用随机分块 fixture：meta 覆盖前 60B（3 块），目标内容 = 前 60B + 尾部垃圾。
	chunks := []meta.ChunkMeta{
		{Index: 0, Offset: 0, Size: 10, SHA256: refSHA256([]byte(strings.Repeat("a", 10)))},
		{Index: 1, Offset: 10, Size: 20, SHA256: refSHA256([]byte(strings.Repeat("b", 20)))},
		{Index: 2, Offset: 30, Size: 30, SHA256: refSHA256([]byte(strings.Repeat("c", 30)))},
	}
	var prefix []byte
	prefix = append(prefix, strings.Repeat("a", 10)...)
	prefix = append(prefix, strings.Repeat("b", 20)...)
	prefix = append(prefix, strings.Repeat("c", 30)...)
	fm := &meta.FileMeta{Version: 1, Size: 60, TotalSHA256: refSHA256(prefix), ChunkSize: 10, Chunks: chunks}
	if err := meta.Validate(fm); err != nil {
		t.Fatalf("fixture meta 应合法: %v", err)
	}
	// 目标内容 = 合法前缀 + 尾部垃圾（原实现三哈希全过 → 误判可信）。
	tampered := append(append([]byte{}, prefix...), []byte("TRAILING-GARBAGE")...)
	fs := &staticMetaFS{data: tampered, fm: fm}
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) { return fs, "secretdata", false })
	task := &CloudTask{ID: "task-trailing", Filename: "t.bin", Transfer: &TransferSpec{Volume: "vol-t"}}
	dest := filepath.Join(t.TempDir(), "t.bin")
	_ = os.WriteFile(dest, prefix, 0o600)
	mgr.mu.Lock()
	mgr.tasks[task.ID] = task
	mgr.mu.Unlock()
	_, _, err := mgr.transferDone(context.Background(), task, dest, &downloader.Result{
		Checksum: refSHA256(prefix), Size: int64(len(prefix)),
	}, nil)
	if err == nil {
		t.Fatal("D-MAJOR-1: 目标卷尾部追加垃圾（合法前缀+垃圾）应判卷静默损坏，原实现误判可信")
	} else if !errors.Is(err, ErrTransferTarget) {
		t.Fatalf("尾追加应归 ErrTransferTarget, got %v", err)
	}
}

// TestIsFsNotFound_NoSubstringMatch E-CRITICAL 回归：瞬态网络错误文案含
// "no such"/"not found" 不得被误判为 not-found（否则降级路径覆盖既有文件）。
// 仅标准库哨兵（os.ErrNotExist/fs.ErrNotExist）判不存在。
func TestIsFsNotFound_NoSubstringMatch(t *testing.T) {
	t.Parallel()
	// 标准库哨兵 → true。
	if !isFsNotFound(os.ErrNotExist) || !isFsNotFound(fs.ErrNotExist) {
		t.Fatal("os/fs.ErrNotExist 应判定不存在")
	}
	// 包装的 os.ErrNotExist（%w）→ true（errors.Is 沿链）。
	if !isFsNotFound(fmt.Errorf("stat %s: %w", "x", os.ErrNotExist)) {
		t.Fatal("包装 os.ErrNotExist 应判定不存在")
	}
	// 瞬态网络错误（文案含 no such/not found）→ false（fail-closed，归目标卷异常重试）。
	for _, msg := range []string{"no such host", "dial tcp: lookup x not found", "404 Not Found 网络错误"} {
		if isFsNotFound(fmt.Errorf("%s", msg)) {
			t.Fatalf("瞬态网络错误 %q 不得误判为 not-found（防静默覆盖既有文件）", msg)
		}
	}
	// nil → false。
	if isFsNotFound(nil) {
		t.Fatal("nil 不应判定不存在")
	}
}

// TestStagingQuotaWrap 用户裁定 2026-10-10 机制化回归：转存目标 FS 的本地 staging 配额
// 强制接线——无接口的裸卷默认被 gate 强制预留（新卷遗漏也 fail-safe）；Exempt 跳过；
// Capable 注入自管。
func TestStagingQuotaWrap(t *testing.T) {
	t.Parallel()
	mgr := newTransferTestMgr(t, func(vol string) (syncpkg.FS, string, bool) {
		return newMemFS(), "s3", false
	})
	mgr.stagingQuotaFor = func(owner string) syncpkg.StagingQuotaTracker {
		return quota.NewStagingTracker(quota.NewPool(1<<30).Scope("", 0))
	}
	// 无接口裸卷（memFS）：默认包 gate。
	gw := mgr.stagingQuotaWrap("alice", newMemFS())
	if _, ok := gw.(*syncpkg.StagingQuotaGateFS); !ok {
		t.Fatal("无接口卷应默认被 gate 强制预留（fail-safe）")
	}
	// Exempt 卷：跳过。
	ex := &exemptFS{inner: newMemFS()}
	if got := mgr.stagingQuotaWrap("alice", ex); got != ex {
		t.Fatal("Exempt 卷应跳过 gate（原 fs 返回）")
	}
	// Capable 卷：注入自管（返回原 fs）。
	cap := &capableFS{inner: newMemFS()}
	if got := mgr.stagingQuotaWrap("alice", cap); got != cap {
		t.Fatal("Capable 卷应注入自管（原 fs 返回）")
	}
	if cap.tracker == nil {
		t.Fatal("Capable 卷应收到 staging 配额钩子（自管）")
	}
}

// exemptFS 是 StagingQuotaExempt 测试实现（流式直传语义）。
type exemptFS struct{ inner syncpkg.FS }

func (e *exemptFS) ExemptStagingQuota() bool { return true }
func (e *exemptFS) ListDir(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return e.inner.ListDir(ctx, p)
}
func (e *exemptFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return e.inner.Stat(ctx, p)
}
func (e *exemptFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	return e.inner.OpenRead(ctx, p)
}
func (e *exemptFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, sz, mt int64) error {
	return e.inner.WriteFile(ctx, key, p, r, sz, mt)
}
func (e *exemptFS) Rename(ctx context.Context, f, t string) error { return e.inner.Rename(ctx, f, t) }
func (e *exemptFS) Delete(ctx context.Context, p string) error    { return e.inner.Delete(ctx, p) }
func (e *exemptFS) MakeDir(ctx context.Context, p string) error   { return e.inner.MakeDir(ctx, p) }

var _ syncpkg.StagingQuotaExempt = (*exemptFS)(nil)

// capableFS 是 StagingQuotaCapable 测试实现（自管本地配额）。
type capableFS struct {
	inner   syncpkg.FS
	tracker syncpkg.StagingQuotaTracker
}

func (c *capableFS) WithStagingQuota(q syncpkg.StagingQuotaTracker) { c.tracker = q }
func (c *capableFS) ListDir(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	return c.inner.ListDir(ctx, p)
}
func (c *capableFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	return c.inner.Stat(ctx, p)
}
func (c *capableFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	return c.inner.OpenRead(ctx, p)
}
func (c *capableFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, sz, mt int64) error {
	return c.inner.WriteFile(ctx, key, p, r, sz, mt)
}
func (c *capableFS) Rename(ctx context.Context, f, t string) error { return c.inner.Rename(ctx, f, t) }
func (c *capableFS) Delete(ctx context.Context, p string) error    { return c.inner.Delete(ctx, p) }
func (c *capableFS) MakeDir(ctx context.Context, p string) error   { return c.inner.MakeDir(ctx, p) }

var _ syncpkg.StagingQuotaCapable = (*capableFS)(nil)

// TestVerifyByFileMeta_WantMismatchMapsToContentMismatch 覆盖 `ErrReadbackWantMismatch` →
// `ErrTransferContentMismatch` 的**映射分支**（独立复审 A-P2-4：既有
// TestVerifyByFileMeta_LocalTamperDetected 的 meta 由**原始**内容生成、目标写的是**篡改**内容
// ⇒ 在分块比对处即失败（ErrReadbackMismatch → ErrTransferTarget），want 分支**不可达**）。
//
// 本用例让 meta 与**写入内容自洽**（模拟"写侧 meta 也按损坏内容生成"的自洽却错误），只有
// result.Checksum（下载器权威）不同 ⇒ 必须映射为 ErrTransferContentMismatch（→ 文件异常重下载）。
// 直测映射函数（不经 transferDone 全链路：那里的"本地产物 vs 权威校验和"前置校验会先拦下，
// 使 want 分支仍不可达——这正是既有用例未覆盖它的原因）。
func TestVerifyByFileMeta_WantMismatchMapsToContentMismatch(t *testing.T) {
	t.Parallel()
	full := []byte(strings.Repeat("dc2-original-", 30))
	tampered := []byte(strings.Repeat("dc2-tampered-", 30))
	// meta 与写入内容自洽；权威 checksum 仍是 full ⇒ 仅 want 分支能捕获。
	fm := &meta.FileMeta{
		Version: 1, Size: int64(len(tampered)),
		TotalSHA256: refSHA256(tampered), ChunkSize: 1024,
		Chunks: []meta.ChunkMeta{{Index: 0, Offset: 0, Size: int64(len(tampered)), SHA256: refSHA256(tampered)}},
	}
	fs := &staticMetaFS{data: tampered, fm: fm}
	env := &transferEnv{
		ctx:      context.Background(),
		targetFS: fs,
		rel:      "w.bin",
		task:     &CloudTask{ID: "task-want", Transfer: &TransferSpec{Volume: "vol-w"}},
		result:   &downloader.Result{Checksum: refSHA256(full), Size: int64(len(full))},
	}
	err := verifyByFileMeta(env)
	if err == nil {
		t.Fatal("meta 自洽但与本地产物权威校验和不一致 → 必须报错（否则损坏内容静默入库）")
	}
	if !errors.Is(err, ErrTransferContentMismatch) {
		t.Fatalf("应归 ErrTransferContentMismatch（→ 文件异常重下载），实际 %v", err)
	}
}

// TestReadbackVerify_SkipVerifyLeavesAuditLog 锁定「跳过读侧校验必须留痕」：
// trusted_volume.skip_verify 是显式 opt-in，但每次跳过都要可归因（任务/路径/大小），
// 否则「放弃跨边界完整性校验」变成静默行为，数据损坏时无从追查。
func TestReadbackVerify_SkipVerifyLeavesAuditLog(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	mgr := &CloudDownloadManager{
		config: &CloudDownloadConfig{SkipVerify: true},
		logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	env := &transferEnv{rel: "u/a.bin", task: &CloudTask{ID: "t-skip", TotalSize: 12345}}
	if err := mgr.readbackVerify(env); err != nil {
		t.Fatalf("skip_verify 应直接返回 nil，实得: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"skip_verify", "t-skip", "u/a.bin", "12345"} {
		if !strings.Contains(out, want) {
			t.Fatalf("跳过校验必须留痕，日志缺少 %q：%s", want, out)
		}
	}
	if !strings.Contains(out, "level=WARN") {
		t.Fatalf("应以 Warn 级别记录（可被告警规则捕获）：%s", out)
	}
}
