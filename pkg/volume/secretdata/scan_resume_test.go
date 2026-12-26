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
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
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

// TestInvalidateIndexSnapshot_RemovesPartialScanCheckpoint 锁写路径失效：
// 快照失效必须连同 `.scan` 检查点一起清理（否则写后重启可能从旧检查点续扫，
// 漏掉写操作改变的文件/目录）。
func TestInvalidateIndexSnapshot_RemovesPartialScanCheckpoint(t *testing.T) {
	t.Parallel()
	backing := seedResumeBacking(t)
	snapPath := filepath.Join(t.TempDir(), "vol.idx")
	opts := resumeTestOpts(snapPath, nil)
	opts.TempDir = t.TempDir()
	fs, err := NewFS(syncpkg.NewLocalFS(backing, nil), opts)
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	t.Cleanup(func() {
		if fs.snapshotRebuildStop != nil {
			close(fs.snapshotRebuildStop)
		}
	})
	scanPath := snapPath + ".scan"
	if werr := os.WriteFile(scanPath, []byte("stale checkpoint"), 0o600); werr != nil {
		t.Fatalf("写 .scan: %v", werr)
	}
	fs.invalidateIndexSnapshot()
	if _, serr := os.Stat(scanPath); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("写路径失效后必须删除 .scan 检查点（err=%v）", serr)
	}
}

// TestSnapshotFastPath_CleansLeftoverPartialScan 锁完整快照命中时清理残留 `.scan`：
// 收口窗口崩溃会留下完整快照+旧检查点；命中快照后必须清除旧检查点，
// 避免后续写失效完整快照后误用它续扫。
func TestSnapshotFastPath_CleansLeftoverPartialScan(t *testing.T) {
	t.Parallel()
	backing := seedResumeBacking(t)
	snapPath := filepath.Join(t.TempDir(), "vol.idx")
	opts := resumeTestOpts(snapPath, nil)
	opts.TempDir = t.TempDir()
	fs1, err := NewFS(syncpkg.NewLocalFS(backing, nil), opts)
	if err != nil {
		t.Fatalf("首次 NewFS: %v", err)
	}
	if fs1.snapshotRebuildStop != nil {
		close(fs1.snapshotRebuildStop)
	}
	scanPath := snapPath + ".scan"
	if werr := os.WriteFile(scanPath, []byte("leftover checkpoint"), 0o600); werr != nil {
		t.Fatalf("写残留 .scan: %v", werr)
	}
	opts2 := resumeTestOpts(snapPath, nil)
	opts2.TempDir = t.TempDir()
	fs2, err := NewFS(syncpkg.NewLocalFS(backing, nil), opts2)
	if err != nil {
		t.Fatalf("快照命中 NewFS: %v", err)
	}
	t.Cleanup(func() {
		if fs2.snapshotRebuildStop != nil {
			close(fs2.snapshotRebuildStop)
		}
	})
	if _, serr := os.Stat(scanPath); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("完整快照命中后应清理残留 .scan（err=%v）", serr)
	}
}

// TestResumeScan_StaleCheckpointSampleFallsBackToFullScan 锁续扫前的抽样 Stat 校验：
// `.scan` 已完成的条目在底层被删除（例如停机期间带外改写）时，抽样必须发现失效并
// 丢弃检查点回退全量扫描，不得把已删文件从旧快照复活进索引。
func TestResumeScan_StaleCheckpointSampleFallsBackToFullScan(t *testing.T) {
	t.Parallel()
	backing := seedResumeBacking(t)
	snapPath := filepath.Join(t.TempDir(), "vol.idx")
	opts := resumeTestOpts(snapPath, nil)
	opts.TempDir = t.TempDir()
	fs1, err := NewFS(syncpkg.NewLocalFS(backing, nil), opts)
	if err != nil {
		t.Fatalf("首次 NewFS: %v", err)
	}
	cs := fs1.snapshotContainers.Load()
	if cs == nil || len(*cs) == 0 {
		t.Fatal("首次扫描后应有 snapshotContainers")
	}
	full := fs1.buildIndexSnapshot(append([]string(nil), (*cs)...))
	const targetRel = "d1/a.txt"
	targetIdx := -1
	for i := range full.Entries {
		if full.Entries[i].Rel == targetRel {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		t.Fatalf("快照中缺少目标条目 %q", targetRel)
	}
	partial := *full
	partial.Partial = true
	partial.ScanPhase = scanCheckpointPhaseFileMetas
	partial.DoneContainers = append([]string(nil), full.Containers...)
	fs1.writeSnapshotFile(fs1.partialScanPath(), &partial, true)
	// 模拟停机期间底层 meta 被删除：检查点里该条目已失效。
	target := full.Entries[targetIdx]
	metaPath := filepath.Join(backing, filepath.FromSlash(target.DirSeg), target.MetaName)
	if rerr := os.Remove(metaPath); rerr != nil {
		t.Fatalf("删除底层 meta %s: %v", metaPath, rerr)
	}
	// 删完整快照，使下次启动必须走 `.scan` 路径（否则会先命中完整快照再因抽样失败回退）。
	if rerr := os.Remove(snapPath); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		t.Fatalf("删除完整快照: %v", rerr)
	}
	if fs1.snapshotRebuildStop != nil {
		close(fs1.snapshotRebuildStop)
	}
	opts2 := resumeTestOpts(snapPath, nil)
	opts2.TempDir = t.TempDir()
	resumed, err := NewFS(syncpkg.NewLocalFS(backing, nil), opts2)
	if err != nil {
		t.Fatalf("失效检查点回退全量扫描 NewFS: %v", err)
	}
	t.Cleanup(func() {
		if resumed.snapshotRebuildStop != nil {
			close(resumed.snapshotRebuildStop)
		}
	})
	if _, stale := resumed.index[targetRel]; stale {
		t.Fatalf("抽样失败后不得复活性旧条目 %q", targetRel)
	}
	if _, serr := os.Stat(snapPath + ".scan"); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("回退全量扫描完成应删除旧 .scan（err=%v）", serr)
	}
}

// flakyFileMetaFS 让每个文件 meta 的首次 OpenRead 失败一次（模拟远端瞬时限流/抖动），
// 重试后成功；用于锁严格模式下的文件 meta 退避重试。
type flakyFileMetaFS struct {
	syncpkg.FS
	mu     sync.Mutex
	failed map[string]bool
}

func (f *flakyFileMetaFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	if shardseal.ClassifyName(path.Base(p)) == shardseal.KindFileMeta {
		f.mu.Lock()
		if f.failed == nil {
			f.failed = map[string]bool{}
		}
		if !f.failed[p] {
			f.failed[p] = true
			f.mu.Unlock()
			return nil, errors.New("injected transient meta read error")
		}
		f.mu.Unlock()
	}
	return f.FS.OpenRead(ctx, p)
}

// TestLoadIndex_StrictMetaRetriesTransientFailure 锁续扫严格模式下单文件 meta 瞬时失败
// 会退避重试（不因一次远端抖动直接中止整卷恢复）。
func TestLoadIndex_StrictMetaRetriesTransientFailure(t *testing.T) {
	t.Parallel()
	backing := seedResumeBacking(t)
	opts := resumeTestOpts(filepath.Join(t.TempDir(), "vol.idx"), nil)
	opts.TempDir = t.TempDir()
	opts.metaRetryAttempts = 3
	opts.metaRetryBase = time.Millisecond
	fs, err := NewFS(&flakyFileMetaFS{FS: syncpkg.NewLocalFS(backing, nil)}, opts)
	if err != nil {
		t.Fatalf("瞬时 meta 读取失败应重试后成功: %v", err)
	}
	t.Cleanup(func() {
		if fs.snapshotRebuildStop != nil {
			close(fs.snapshotRebuildStop)
		}
	})
	if len(fs.index) < 4 {
		t.Fatalf("重试成功后索引条目数=%d，期望 >=4", len(fs.index))
	}
}

// phaseFailFS 在某个路径第二次 ListDirNames 时注入错误（模拟 Phase 1 远端限流），
// 用于验证 Phase 0 容器清单检查点（`.scan` phase=containers）可在重启跳过 dirContainers。
type phaseFailFS struct {
	syncpkg.FS
	mu      sync.Mutex
	counts  map[string]int
	calls   int
	failErr error
}

func (f *phaseFailFS) ListDirNames(ctx context.Context, p string) ([]syncpkg.Entry, error) {
	f.mu.Lock()
	f.calls++
	if f.counts == nil {
		f.counts = map[string]int{}
	}
	f.counts[p]++
	failing := f.failErr != nil && p != "" && f.counts[p] == 2
	f.mu.Unlock()
	if failing {
		return nil, f.failErr
	}
	if nl, ok := syncpkg.AssertNameLister(f.FS); ok {
		return nl.ListDirNames(ctx, p)
	}
	return f.ListDir(ctx, p)
}

func (f *phaseFailFS) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *phaseFailFS) countFor(p string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[p]
}

// TestLoadIndex_ResumesContainersCheckpointSkipsTreeWalk 锁 Phase 0 检查点：
// 容器树列举完成后立即落 `.scan`（phase=containers）；随后 Phase 1 中断重启，
// 下次应直接复用容器清单跳过 dirContainers 递归列举（远端调用数明显少于全量）。
func TestLoadIndex_ResumesContainersCheckpointSkipsTreeWalk(t *testing.T) {
	t.Parallel()
	backing := seedResumeBacking(t)
	snapPath := filepath.Join(t.TempDir(), "vol.idx")
	fault := &phaseFailFS{FS: syncpkg.NewLocalFS(backing, nil), failErr: errors.New("injected phase1 rate limit")}
	faultOpts := resumeTestOpts(snapPath, nil)
	faultOpts.TempDir = t.TempDir()
	if _, ferr := NewFS(fault, faultOpts); ferr == nil {
		t.Fatal("Phase 1 注入限流后 NewFS 应失败（fail-closed）")
	} else if !errors.Is(ferr, fault.failErr) {
		t.Fatalf("错误应包含注入的限流原因: %v", ferr)
	}
	if _, serr := os.Stat(snapPath + ".scan"); serr != nil {
		t.Fatalf("Phase 0 完成必须已落容器清单检查点: %v", serr)
	}

	// 参考全量扫描（独立快照路径，不命中 Phase 0 检查点）。
	refCount := &phaseFailFS{FS: syncpkg.NewLocalFS(backing, nil)}
	refOpts := resumeTestOpts(filepath.Join(t.TempDir(), "ref.idx"), nil)
	refOpts.TempDir = t.TempDir()
	refFS, err := NewFS(refCount, refOpts)
	if err != nil {
		t.Fatalf("参考全量扫描失败: %v", err)
	}
	t.Cleanup(func() {
		if refFS.snapshotRebuildStop != nil {
			close(refFS.snapshotRebuildStop)
		}
	})

	resumeCount := &phaseFailFS{FS: syncpkg.NewLocalFS(backing, nil)}
	resumeOpts := resumeTestOpts(snapPath, nil)
	resumeOpts.TempDir = t.TempDir()
	resumed, err := NewFS(resumeCount, resumeOpts)
	if err != nil {
		t.Fatalf("从容器清单检查点续扫失败: %v", err)
	}
	t.Cleanup(func() {
		if resumed.snapshotRebuildStop != nil {
			close(resumed.snapshotRebuildStop)
		}
	})
	if len(resumed.index) != len(refFS.index) {
		t.Fatalf("续扫索引条目数=%d，期望 %d", len(resumed.index), len(refFS.index))
	}
	if resumeCount.callCount() >= refCount.callCount() {
		t.Fatalf("Phase 0 检查点未跳过容器树列举（续扫 calls=%d，全量=%d）", resumeCount.callCount(), refCount.callCount())
	}
	if _, serr := os.Stat(snapPath + ".scan"); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("续扫完成后应删除 .scan 检查点（err=%v）", serr)
	}
}

// TestLoadIndex_ResumesDirMetasCheckpointSkipsScannedContainers 锁 Phase 1 目录 meta 检查点：
// 已完成容器（dirScans）重启后不再重复 ListDir/解密；结果索引与全量一致。
func TestLoadIndex_ResumesDirMetasCheckpointSkipsScannedContainers(t *testing.T) {
	t.Parallel()
	backing := seedResumeBacking(t)
	// 先做一次全量扫描拿到容器清单与 Phase 1 结果（用于构造检查点）。
	seedOpts := resumeTestOpts("", nil)
	seedOpts.TempDir = t.TempDir()
	seedFS, err := NewFS(syncpkg.NewLocalFS(backing, nil), seedOpts)
	if err != nil {
		t.Fatalf("seed NewFS: %v", err)
	}
	cs := seedFS.snapshotContainers.Load()
	if cs == nil || len(*cs) < 2 {
		t.Fatalf("seed 容器清单过少: %v", cs)
	}
	containers := append([]string(nil), (*cs)...)
	scans, err := scanAllContainerDirMetas(context.Background(), seedFS, containers)
	if err != nil {
		t.Fatalf("获取 seed dirScans: %v", err)
	}
	if len(scans) != len(containers) {
		t.Fatalf("dirScans=%d，container=%d", len(scans), len(containers))
	}
	doneCount := len(containers) / 2
	doneScans := scans[:doneCount]
	doneNames := make([]string, 0, doneCount)
	for _, sc := range doneScans {
		doneNames = append(doneNames, sc.container)
	}
	if seedFS.snapshotRebuildStop != nil {
		close(seedFS.snapshotRebuildStop)
	}

	// 参考全量调用数。
	refCount := &phaseFailFS{FS: syncpkg.NewLocalFS(backing, nil)}
	refOpts := resumeTestOpts(filepath.Join(t.TempDir(), "ref.idx"), nil)
	refOpts.TempDir = t.TempDir()
	refFS, err := NewFS(refCount, refOpts)
	if err != nil {
		t.Fatalf("参考全量扫描失败: %v", err)
	}
	t.Cleanup(func() {
		if refFS.snapshotRebuildStop != nil {
			close(refFS.snapshotRebuildStop)
		}
	})
	if len(refFS.index) == 0 {
		t.Fatal("参考扫描索引为空")
	}

	// 写入 Phase 1 检查点（DirScans 已完成一半容器，DirSegs/Entries 为空）并构造恢复环境。
	snapPath := filepath.Join(t.TempDir(), "vol.idx")
	partial := &indexSnapshot{
		Version: indexSnapshotVersion, Algorithm: seedOpts.Algorithm,
		SecretFP: snapshotSecretFP(seedOpts.Secret), Containers: containers,
		Dirs: []string{}, DirSegs: map[string]string{}, DirIDs: map[string]string{},
		Partial: true, ScanPhase: scanCheckpointPhaseDirMetas, DoneContainers: doneNames,
	}
	for _, sc := range doneScans {
		partial.DirScans = append(partial.DirScans, indexSnapshotDirScan{
			Container: sc.container, DM: sc.dm, HasFiles: sc.hasFiles, DirPhys: sc.dirPhys,
		})
	}
	seedFS.writeSnapshotFile(snapPath+".scan", partial, true)

	resumeCount := &phaseFailFS{FS: syncpkg.NewLocalFS(backing, nil)}
	resumeOpts := resumeTestOpts(snapPath, nil)
	resumeOpts.TempDir = t.TempDir()
	resumed, err := NewFS(resumeCount, resumeOpts)
	if err != nil {
		t.Fatalf("从目录 meta 检查点续扫失败: %v", err)
	}
	t.Cleanup(func() {
		if resumed.snapshotRebuildStop != nil {
			close(resumed.snapshotRebuildStop)
		}
	})
	if len(resumed.index) != len(refFS.index) {
		t.Fatalf("续扫索引条目数=%d，期望 %d", len(resumed.index), len(refFS.index))
	}
	// 已完成容器只在 Phase 3（文件 meta 加载）列一次；若 Phase 1 未跳过会再加一次。
	doneContainer := doneNames[0]
	if got := resumeCount.countFor(doneContainer); got > 1 {
		t.Fatalf("已完成容器 %q 被重复列举 %d 次（Phase 1 未跳过检查点）", doneContainer, got)
	}
	if _, serr := os.Stat(snapPath + ".scan"); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("续扫完成后应删除 .scan 检查点（err=%v）", serr)
	}
}

// TestLoadIndex_ScanCheckpointPathOnlyResumesWithoutFullSnapshot 锁远端默认边界：
// 仅配置 ScanCheckpointPath（不配置 IndexSnapshotPath）时，中断可续扫、成功后删除 .scan，
// 但不写完整索引快照（避免远端带外改写后的陈旧快照被跨重启信任）。
func TestLoadIndex_ScanCheckpointPathOnlyResumesWithoutFullSnapshot(t *testing.T) {
	t.Parallel()
	backing := seedResumeBacking(t)
	checkpointPath := filepath.Join(t.TempDir(), "vol.scan")
	fault := &phaseFailFS{FS: syncpkg.NewLocalFS(backing, nil), failErr: errors.New("injected limit")}
	faultOpts := resumeTestOpts("", nil)
	faultOpts.TempDir = t.TempDir()
	faultOpts.ScanCheckpointPath = checkpointPath
	if _, ferr := NewFS(fault, faultOpts); ferr == nil {
		t.Fatal("注入限流后 NewFS 应失败")
	}
	if _, serr := os.Stat(checkpointPath); serr != nil {
		t.Fatalf("中断后应保留检查点 %s: %v", checkpointPath, serr)
	}
	resumeOpts := resumeTestOpts("", nil)
	resumeOpts.TempDir = t.TempDir()
	resumeOpts.ScanCheckpointPath = checkpointPath
	resumed, err := NewFS(syncpkg.NewLocalFS(backing, nil), resumeOpts)
	if err != nil {
		t.Fatalf("从检查点续扫失败: %v", err)
	}
	t.Cleanup(func() {
		if resumed.snapshotRebuildStop != nil {
			close(resumed.snapshotRebuildStop)
		}
	})
	if len(resumed.index) < 4 {
		t.Fatalf("续扫索引条目数=%d，期望 >=4", len(resumed.index))
	}
	if _, serr := os.Stat(checkpointPath); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("续扫完成后应删除检查点（err=%v）", serr)
	}
	if _, serr := os.Stat(strings.TrimSuffix(checkpointPath, ".scan")); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("仅检查点模式不得写完整快照（err=%v）", serr)
	}
}

// TestLoadIndex_IgnoresBadScanCheckpoints 覆盖无效/不匹配 `.scan` 检查点的 fail-safe 回退：
// 损坏文件 / Partial=false（误拷完整快照）/ 顶层容器集合不匹配 / dir_metas 含未知容器，
// 均应回退全量扫描并最终清理检查点，索引结果与全量一致。
func TestLoadIndex_IgnoresBadScanCheckpoints(t *testing.T) {
	t.Parallel()
	backing := seedResumeBacking(t)
	// 参考全量索引条目数。
	refOpts := resumeTestOpts("", nil)
	refOpts.TempDir = t.TempDir()
	refFS, err := NewFS(syncpkg.NewLocalFS(backing, nil), refOpts)
	if err != nil {
		t.Fatalf("参考全量 NewFS: %v", err)
	}
	wantEntries := len(refFS.index)
	if wantEntries == 0 {
		t.Fatal("参考索引为空")
	}

	// 工具 fs：用于写加密的坏检查点与拿容器清单。
	writerOpts := resumeTestOpts("", nil)
	writerOpts.TempDir = t.TempDir()
	writer, err := NewFS(syncpkg.NewLocalFS(backing, nil), writerOpts)
	if err != nil {
		t.Fatalf("writer NewFS: %v", err)
	}
	cs := writer.snapshotContainers.Load()
	if cs == nil || len(*cs) == 0 {
		t.Fatal("writer 缺少容器清单")
	}
	containers := append([]string(nil), (*cs)...)
	baseSnap := func() *indexSnapshot {
		return &indexSnapshot{
			Version: indexSnapshotVersion, Algorithm: writerOpts.Algorithm,
			SecretFP: snapshotSecretFP(writerOpts.Secret), Containers: containers,
			DirSegs: map[string]string{}, DirIDs: map[string]string{},
			Partial: true,
		}
	}
	cases := []struct {
		name  string
		write func(p string)
	}{
		{"corrupt_garbage", func(p string) { _ = os.WriteFile(p, []byte("not a snapshot"), 0o600) }},
		{"partial_false", func(p string) {
			s := baseSnap()
			s.Partial = false
			s.ScanPhase = scanCheckpointPhaseContainers
			writer.writeSnapshotFile(p, s, true)
		}},
		{"root_mismatch", func(p string) {
			s := baseSnap()
			s.ScanPhase = scanCheckpointPhaseContainers
			s.Containers = []string{"ghost-container-does-not-exist"}
			writer.writeSnapshotFile(p, s, true)
		}},
		{"dir_metas_unknown_container", func(p string) {
			s := baseSnap()
			s.ScanPhase = scanCheckpointPhaseDirMetas
			s.DirScans = []indexSnapshotDirScan{{Container: "ghost-container-does-not-exist"}}
			writer.writeSnapshotFile(p, s, true)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snapPath := filepath.Join(t.TempDir(), "vol.idx")
			tc.write(snapPath + ".scan")
			opts := resumeTestOpts(snapPath, nil)
			opts.TempDir = t.TempDir()
			fs, nerr := NewFS(syncpkg.NewLocalFS(backing, nil), opts)
			if nerr != nil {
				t.Fatalf("坏检查点应回退全量扫描而非失败: %v", nerr)
			}
			t.Cleanup(func() {
				if fs.snapshotRebuildStop != nil {
					close(fs.snapshotRebuildStop)
				}
			})
			if len(fs.index) != wantEntries {
				t.Fatalf("回退后索引条目数=%d，期望 %d", len(fs.index), wantEntries)
			}
			if _, serr := os.Stat(snapPath + ".scan"); !errors.Is(serr, os.ErrNotExist) {
				t.Fatalf("完成后应删除检查点（err=%v）", serr)
			}
		})
	}
}

// TestCheckpointIntervalAdaptive 锁检查点间隔默认自适应（避免大卷每 16 容器全量写放大）；
// 测试注入 scanCheckpointEvery 优先不变。
func TestCheckpointIntervalAdaptive(t *testing.T) {
	t.Parallel()
	fs := &SecretdataFS{}
	if got := fs.checkpointInterval(0); got != defaultScanCheckpointEvery {
		t.Fatalf("total0=%d，want %d", got, defaultScanCheckpointEvery)
	}
	if got := fs.checkpointInterval(128); got != defaultScanCheckpointEvery {
		t.Fatalf("total128=%d，want %d", got, defaultScanCheckpointEvery)
	}
	if got := fs.checkpointInterval(1000); got != 125 {
		t.Fatalf("total1000=%d，want 125", got)
	}
	fs.opts.scanCheckpointEvery = 3
	if got := fs.checkpointInterval(1000); got != 3 {
		t.Fatalf("注入间隔应优先，got %d", got)
	}
}

// concurrentFileMetaFS 记录文件 meta OpenRead 的最大并发数（验证 Phase 3 批量并发）。
type concurrentFileMetaFS struct {
	syncpkg.FS
	mu      sync.Mutex
	active  int
	maxOpen int
	reached chan struct{}
	once    sync.Once
}

func newConcurrentFileMetaFS(inner syncpkg.FS) *concurrentFileMetaFS {
	return &concurrentFileMetaFS{FS: inner, reached: make(chan struct{})}
}

func (f *concurrentFileMetaFS) OpenRead(ctx context.Context, p string) (io.ReadCloser, error) {
	if shardseal.ClassifyName(path.Base(p)) == shardseal.KindFileMeta {
		f.mu.Lock()
		f.active++
		if f.active > f.maxOpen {
			f.maxOpen = f.active
		}
		if f.active >= 2 {
			f.once.Do(func() { close(f.reached) })
		}
		f.mu.Unlock()
		select {
		case <-f.reached:
		case <-time.After(150 * time.Millisecond):
		}
		rc, err := f.FS.OpenRead(ctx, p)
		f.mu.Lock()
		f.active--
		f.mu.Unlock()
		return rc, err
	}
	return f.FS.OpenRead(ctx, p)
}

func (f *concurrentFileMetaFS) maxConcurrent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maxOpen
}

// TestLoadIndex_FileMetasBatchConcurrent 锁 Phase 3 批内并发：多容器文件 meta 读取
// 不再退化为单容器串行（错开 throttle 上界 maxContainerScanParallel）。
func TestLoadIndex_FileMetasBatchConcurrent(t *testing.T) {
	t.Parallel()
	backing := seedResumeBacking(t)
	opts := resumeTestOpts(filepath.Join(t.TempDir(), "vol.idx"), nil)
	opts.TempDir = t.TempDir()
	wrapped := newConcurrentFileMetaFS(syncpkg.NewLocalFS(backing, nil))
	fs, err := NewFS(wrapped, opts)
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	t.Cleanup(func() {
		if fs.snapshotRebuildStop != nil {
			close(fs.snapshotRebuildStop)
		}
	})
	if len(fs.index) < 4 {
		t.Fatalf("索引条目=%d，期望 >=4", len(fs.index))
	}
	if wrapped.maxConcurrent() < 2 {
		t.Fatalf("Phase 3 文件 meta 加载未并发（maxConcurrent=%d）", wrapped.maxConcurrent())
	}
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
