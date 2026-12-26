// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// scan_resume_test.go 覆盖装配期索引扫描的断点续扫：
//   - 目录阶段 + 已完成容器的文件 meta 写入 `.scan` Partial 检查点/审计进度；
//   - 扫描中途失败（远端限流/中断）后重新 NewFS 从检查点续扫，跳过已完成容器；
//   - 续扫成功后删除 `.scan`、写完整快照、审计作用域 MarkDone；
//   - 取消/超时 ctx 能真正中断 loadIndex（NewFS 可选 ctx 参数）。

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// scanFaultFS 包装底层 FS：统计 ListDirNames 调用次数，并可在第 failAt 次注入错误
// （模拟网盘限流/网络故障导致扫描中断）。
type scanFaultFS struct {
	syncpkg.FS
	mu      sync.Mutex
	listN   int
	failAt  int
	failErr error
}

func (f *scanFaultFS) ListDirNames(ctx context.Context, path string) ([]syncpkg.Entry, error) {
	f.mu.Lock()
	f.listN++
	n := f.listN
	f.mu.Unlock()
	if f.failAt > 0 && n == f.failAt {
		return nil, f.failErr
	}
	if nl, ok := syncpkg.AssertNameLister(f.FS); ok {
		return nl.ListDirNames(ctx, path)
	}
	return f.ListDir(ctx, path)
}

func (f *scanFaultFS) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listN
}

// fakeScanJournal 记录扫描检查点/MarkDone 调用（验证审计 WAL 接入点）。
type fakeScanJournal struct {
	mu    sync.Mutex
	saves []string
	done  bool
}

func (j *fakeScanJournal) Save(_ context.Context, phase string, done, total int) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.saves = append(j.saves, phase)
	return nil
}

func (j *fakeScanJournal) MarkDone(context.Context) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.done = true
	return nil
}

func (j *fakeScanJournal) snapshot() (int, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.saves), j.done
}

// resumeTestOpts 返回断点续扫测试选项（小块 + mock KDF + 每容器检查点）。
func resumeTestOpts(snapPath string, journal interface {
	Save(context.Context, string, int, int) error
	MarkDone(context.Context) error
}) Options {
	opts := Options{
		Secret:              []byte("test-secret-key-000"),
		Algorithm:           testAlgo,
		Block:               shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128},
		TempDir:             "",
		IndexSnapshotPath:   snapPath,
		scanCheckpointEvery: 1,
		scanResumeDisabled:  false,
		listRetryAttempts:   1,
		listRetryBase:       time.Millisecond,
	}
	if journal != nil {
		opts.ScanJournal = journal
	}
	return opts
}

// seedResumeBacking 写入多个目录/文件，返回 backing 目录。
func seedResumeBacking(t *testing.T) string {
	t.Helper()
	backing := t.TempDir()
	inner := syncpkg.NewLocalFS(backing, nil)
	opts := resumeTestOpts("", nil)
	opts.TempDir = t.TempDir()
	fs, err := NewFS(inner, opts)
	if err != nil {
		t.Fatalf("seed NewFS: %v", err)
	}
	ctx := context.Background()
	for _, rel := range []string{"d1/a.txt", "d2/b.txt", "d3/c.txt", "d4/d.txt"} {
		content := data(96)
		if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(content), int64(len(content)), time.Now().UnixNano()); err != nil {
			t.Fatalf("seed WriteFile(%s): %v", rel, err)
		}
	}
	return backing
}

// TestLoadIndex_ResumesFromScanCheckpoint 锁：中途失败保留 .scan 检查点与审计进度；
// 下次启动从检查点续扫（跳过已完成容器并最终完整可见）。
func TestLoadIndex_ResumesFromScanCheckpoint(t *testing.T) {
	t.Parallel()
	backing := seedResumeBacking(t)

	// 1) 参考全量扫描：拿到完整 ListDirNames 调用次数与期望索引键数。
	refCounter := &scanFaultFS{FS: syncpkg.NewLocalFS(backing, nil)}
	refSnap := filepath.Join(t.TempDir(), "ref.idx")
	refOpts := resumeTestOpts(refSnap, nil)
	refOpts.TempDir = t.TempDir()
	refFS, err := NewFS(refCounter, refOpts)
	if err != nil {
		t.Fatalf("参考全量扫描失败: %v", err)
	}
	refKeys := len(refFS.index)
	if refKeys < 4 {
		t.Fatalf("参考扫描文件条目数=%d，期望 >=4", refKeys)
	}
	totalCalls := refCounter.calls()
	if totalCalls < 4 {
		t.Fatalf("参考 ListDirNames 调用次数=%d，期望 >=4", totalCalls)
	}

	// 2) 模拟中断：在倒数第二次 ListDirNames 注入限流错误（此时已有若干容器完成并落检查点）。
	snapPath := filepath.Join(t.TempDir(), "vol.idx")
	fault := &scanFaultFS{
		FS:      syncpkg.NewLocalFS(backing, nil),
		failAt:  totalCalls - 1,
		failErr: errors.New("injected rate limit 31034"),
	}
	journal1 := &fakeScanJournal{}
	faultOpts := resumeTestOpts(snapPath, journal1)
	faultOpts.TempDir = t.TempDir()
	if _, nerr := NewFS(fault, faultOpts); nerr == nil {
		t.Fatal("注入限流错误后 NewFS 应失败（fail-closed，不得静默不完整挂载）")
	} else if !errors.Is(nerr, fault.failErr) {
		t.Fatalf("错误应包含注入的限流原因: %v", nerr)
	}
	scanFile := snapPath + ".scan"
	if _, serr := os.Stat(scanFile); serr != nil {
		t.Fatalf("中断后必须保留 .scan 检查点: %v", serr)
	}
	if n, done := journal1.snapshot(); n == 0 || done {
		t.Fatalf("中断后审计作用域应有进度且未 MarkDone（saves=%d done=%v）", n, done)
	}

	// 3) 重新打开（干净底层）：应从检查点续扫，跳过已完成容器并成功收口。
	resumeCounter := &scanFaultFS{FS: syncpkg.NewLocalFS(backing, nil)}
	journal2 := &fakeScanJournal{}
	resumeOpts := resumeTestOpts(snapPath, journal2)
	resumeOpts.TempDir = t.TempDir()
	resumed, err := NewFS(resumeCounter, resumeOpts)
	if err != nil {
		t.Fatalf("续扫 NewFS 失败: %v", err)
	}
	if got := len(resumed.index); got != refKeys {
		t.Fatalf("续扫后索引条目数=%d，期望 %d", got, refKeys)
	}
	// 已完成容器不应重新列目录 ⇒ 续扫调用数应显著少于全量扫描。
	if resumeCounter.calls() >= totalCalls {
		t.Fatalf("续扫未跳过已完成容器（calls=%d，全量=%d）", resumeCounter.calls(), totalCalls)
	}
	if _, serr := os.Stat(scanFile); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("续扫完成后应删除 .scan 检查点（err=%v）", serr)
	}
	if _, serr := os.Stat(snapPath); serr != nil {
		t.Fatalf("续扫完成后应写完整快照: %v", serr)
	}
	if n, done := journal2.snapshot(); n == 0 || !done {
		t.Fatalf("续扫完成后审计作用域应 MarkDone（saves=%d done=%v）", n, done)
	}
	// 续扫结果可读：内容与写入一致。
	rc, err := resumed.OpenRead(context.Background(), "d2/b.txt")
	if err != nil {
		t.Fatalf("续扫后 OpenRead d2/b.txt: %v", err)
	}
	got, rerr := readAllClose(rc)
	if rerr != nil || !bytes.Equal(got, data(96)) {
		t.Fatalf("续扫后内容不一致（len=%d err=%v）", len(got), rerr)
	}
}

// TestNewFS_ScanMetaGateCapped 锁装配期文件 meta 并发闸上界（≤ maxContainerScanParallel=4）
// 防止远程卷大量文件时瞬时并发过高触发网盘限流。
func TestNewFS_ScanMetaGateCapped(t *testing.T) {
	t.Parallel()
	fs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil), Options{
		Secret:    []byte("test-secret-key-000"),
		Algorithm: testAlgo,
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	if fs.scanMetaGate == nil {
		t.Fatal("scanMetaGate 必须初始化")
	}
	if cap(fs.scanMetaGate) > maxContainerScanParallel || cap(fs.scanMetaGate) < 1 {
		t.Fatalf("scanMetaGate 容量=%d，应在 1..%d", cap(fs.scanMetaGate), maxContainerScanParallel)
	}
}

func readAllClose(rc interface {
	Read([]byte) (int, error)
	Close() error
}) ([]byte, error) {
	var buf bytes.Buffer
	_, rerr := buf.ReadFrom(rc)
	cerr := rc.Close()
	if rerr != nil {
		return nil, rerr
	}
	return buf.Bytes(), cerr
}

// ctxProbeFS 的 ListDir 仅在 ctx 取消时返回 ctx.Err；否则超时返回哨兵错误（证明 NewFS 未传 ctx）。
type ctxProbeFS struct {
	syncpkg.FS
}

func (f *ctxProbeFS) ListDir(ctx context.Context, _ string) ([]syncpkg.Entry, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(200 * time.Millisecond):
		return nil, errors.New("ctx 未传入 loadIndex")
	}
}

// TestLoadIndex_NewFSCtxPropagatesCancellation 锁 NewFS 可选 ctx 真正传给 loadIndex。
func TestLoadIndex_NewFSCtxPropagatesCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opts := resumeTestOpts("", nil)
	opts.TempDir = t.TempDir()
	start := time.Now()
	_, err := NewFS(&ctxProbeFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}, opts, ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("NewFS(ctx canceled) 应返回 context.Canceled，got %v", err)
	}
	if time.Since(start) > 150*time.Millisecond {
		t.Fatalf("取消 ctx 未真正中断扫描（耗时 %v）", time.Since(start))
	}
}
