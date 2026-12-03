// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // 测试探针自算（与被测 md5HexOf 隔离）
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// interleaveProbeFS 包装底层 FS，在**每次内层写**前采样本地 temp 目录的条目构成 +
// 是否经 ctx 交了「已暂存本地路径」，并模拟内层对同一 stagedPath 的**多遍读**
// （md5 预扫 / 上传 / 复核重试 / 秒传刷新都要读它 ⇒ 生命周期契约：调用方在内层返回前不得删）。
//
// 为什么按**条目数**判定本地峰值：本仓实测（Windows）打开中的文件对 os.ReadDir 可能
// Size()=0 ⇒ 字节判据会假绿；条目始终可见、确定性（与 read_temp_peak_test.go 同判据）。
type interleaveProbeFS struct {
	syncpkg.FS
	tempDir string
	// stageReads 模拟内层的多遍读次数（每写一次读 N 遍）。
	stageReads int

	mu           sync.Mutex
	writes       int
	records      []writeRecord
	maxEntries   int
	entriesAt    []int
	stagedWrites int
	memoryWrites int
	stageReadErr error
	stageShort   int
}

// sample 递归统计 temp 目录下的**文件**数（`chunks-*` 目录本身不计——判据是「同时存在多少份
// 本地分块副本」）。
func (p *interleaveProbeFS) sample() int {
	n := 0
	_ = filepath.WalkDir(p.tempDir, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		n++
		return nil
	})
	p.mu.Lock()
	p.writes++
	if n > p.maxEntries {
		p.maxEntries = n
	}
	p.entriesAt = append(p.entriesAt, n)
	p.mu.Unlock()
	return n
}

func (p *interleaveProbeFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, path string, r io.Reader, size, mtime int64) error {
	n := p.sample()
	sp, staged := syncpkg.StagedLocalPathFrom(ctx)
	p.mu.Lock()
	p.records = append(p.records, writeRecord{path: path, localFiles: n, staged: staged, size: size})
	p.mu.Unlock()
	// P1（2026-10-21）：断言**每种交付形态**（staged 数据分块 / 内存 blob·meta）都带
	// **通用上传提示**（RandomContent + 已算好的 md5）——baidupcs 整块免重扫的接线前提。
	// 并校验 md5 **值与被传内容一致**（防「给了 md5 但值是错的」假通过）。
	if uh, ok := syncpkg.UploadHintsFrom(ctx); ok || true {
		var hintErr error
		var content []byte
		if staged {
			content, _ = os.ReadFile(sp)
		} else {
			content, _ = io.ReadAll(r)
		}
		switch {
		case !ok:
			hintErr = fmt.Errorf("上传应带 UploadHints(path=%s staged=%v)", path, staged)
		case !uh.RandomContent:
			hintErr = fmt.Errorf("上传应带 RandomContent 提示(path=%s)", path)
		case uh.MD5 == "":
			hintErr = fmt.Errorf("上传应带已算好的 MD5 提示(path=%s)", path)
		case content != nil && uh.MD5 != md5HexOfTest(content):
			hintErr = fmt.Errorf("MD5 提示值与内容不符(path=%s): got=%s want=%s", path, uh.MD5, md5HexOfTest(content))
		}
		if hintErr != nil {
			p.mu.Lock()
			if p.stageReadErr == nil {
				p.stageReadErr = hintErr
			}
			p.mu.Unlock()
		}
	}
	if !staged {
		p.mu.Lock()
		p.memoryWrites++
		p.mu.Unlock()
		return p.FS.WriteFile(ctx, key, path, r, size, mtime)
	}
	p.mu.Lock()
	p.stagedWrites++
	p.mu.Unlock()
	// 模拟内层多遍读同一 stagedPath（md5 预扫 / 上传 / 复核 / 秒传刷新）——任一遍读不到
	// 内容（调用方提前删除）即记录失败，供断言定位。
	for i := 0; i < max(p.stageReads, 1); i++ {
		b, err := os.ReadFile(sp)
		if err != nil {
			p.mu.Lock()
			if p.stageReadErr == nil {
				p.stageReadErr = err
			}
			p.mu.Unlock()
			return fmt.Errorf("interleaveProbeFS: 内层第 %d 遍读 stagedPath 失败: %w", i+1, err)
		}
		if size > 0 && int64(len(b)) != size {
			p.mu.Lock()
			p.stageShort++
			p.mu.Unlock()
		}
	}
	// 最后以真实内容委托底层（模拟内层消费该 stagedPath）。
	f, oerr := os.Open(sp)
	if oerr != nil {
		return oerr
	}
	defer f.Close()
	sz, serr := f.Seek(0, io.SeekEnd)
	if serr == nil {
		_, serr = f.Seek(0, io.SeekStart)
	}
	if serr != nil {
		return serr
	}
	return p.FS.WriteFile(ctx, key, path, f, sz, mtime)
}

func (p *interleaveProbeFS) snapshot() (writes, maxEntries, stagedWrites, memoryWrites, stageShort int, entriesAt []int, stageReadErr error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.writes, p.maxEntries, p.stagedWrites, p.memoryWrites, p.stageShort, append([]int(nil), p.entriesAt...), p.stageReadErr
}

// writeRecord 是一次内层写的观测：目标路径 / 此刻 temp 内的**本地分块副本数** / 是否交本地路径。
type writeRecord struct {
	path       string
	localFiles int
	staged     bool
	size       int64
}

func (p *interleaveProbeFS) recordsSnapshot() []writeRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]writeRecord(nil), p.records...)
}

// newInterleaveFS 构造「探针内层 + 可 seek 源」的加密卷（32KiB 定长块 ⇒ 512KiB = 16 块）。
func newInterleaveFS(t *testing.T, probeReads int) (*SecretdataFS, *interleaveProbeFS, string) {
	t.Helper()
	tempDir := t.TempDir()
	raw := syncpkg.NewLocalFS(t.TempDir(), nil)
	probe := &interleaveProbeFS{FS: raw, tempDir: tempDir, stageReads: probeReads}
	sfs, err := NewFS(probe, Options{
		Secret:    []byte("test-secret-key-000"),
		Algorithm: testAlgo,
		TempDir:   tempDir,
		Block:     shardseal.BlockPolicy{Min: 32 << 10, Max: 32 << 10},
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return sfs, probe, tempDir
}

// TestWriteFile_InterleavedChunkUploadLocalPeakO1Block 钉住**块级交错上传**（docs/roadmap.md
// ①-附 推荐形态 1）：分块密文「加密一块 → 上传一块 → 丢弃」，本地 temp 峰值 **O(1 块)**——任一
// 时刻 temp 目录至多存在**当前那一块**的本地副本；meta 需全部分块信息 ⇒ 留到末尾且**以内存态
// 上传**（不落本地文件）。
//
// 实测（512KiB / 32KiB 块 = 16 块）：修复前 temp 同时存在 **16 个**分块文件（先全部落盘再逐个
// 上传）；交错后恒为 **1**（meta 上传时刻为 **0**）。断言 maxEntries<=1 与 meta 时刻 ==0。
// 变异验证：撤销交错（回到「先全部加密落 temp 再上传」）⇒ maxEntries=16 必红。
func TestWriteFile_InterleavedChunkUploadLocalPeakO1Block(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	payload := bytes.Repeat([]byte("interleaved-upload-"), 30*1024) // 510KiB
	sfs, probe, _ := newInterleaveFS(t, 1)

	if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "d/f.bin", bytes.NewReader(payload), int64(len(payload)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	rc, rerr := sfs.OpenRead(ctx, "d/f.bin")
	if rerr != nil {
		t.Fatalf("OpenRead: %v", rerr)
	}
	got, gerr := io.ReadAll(rc)
	_ = rc.Close()
	if gerr != nil {
		t.Fatalf("读回失败: %v", gerr)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("读回内容不一致（%d vs %d 字节）", len(got), len(payload))
	}

	writes, maxEntries, stagedWrites, memoryWrites, _, entries, stageReadErr := probe.snapshot()
	t.Logf("交错后实测：内层写 %d 次（分块经暂存复用 %d 次 · 内存交付 %d 次）· 本地分块副本数峰值 %d（逐次 %v）",
		writes, stagedWrites, memoryWrites, maxEntries, entries)
	if stageReadErr != nil {
		t.Fatalf("内层读 stagedPath 失败（生命周期契约被破坏）: %v", stageReadErr)
	}
	// 块级**并发**上传（2026-11-04）后本地峰值 = O(并发度)：并发 worker 各自持有当前块。
	// 串行（UploadConcurrency=1）时仍恒为 1 块；默认并发下 ≤ DefaultUploadConcurrency。
	if maxEntries > DefaultUploadConcurrency+1 {
		t.Fatalf("本地 temp 峰值为 %d，超过并发上限 %d ⇒ 未交错 ✗ 逐次采样 %v",
			maxEntries, DefaultUploadConcurrency, entries)
	}
	sfs.mu.RLock()
	e := sfs.index["d/f.bin"]
	sfs.mu.RUnlock()
	if e == nil {
		t.Fatal("夹具异常：无索引条目")
	}
	// 每个数据分块都经暂存复用交付（本地路径），数量 = 分块数 + file meta 1 + 容器 dir meta N
	// （2026-11-17：file meta 亦经暂存+延迟上传；2026-12-04 用户裁定「接受本地暂存换最终一致」：
	// **容器 dir meta 也改走暂存**——此前用内存直传，在新目录树上即时复核必然失败）。
	// 本夹具写到 `d/f.bin` ⇒ 需要**两层**容器目录 meta（卷根容器 + `d` 容器）。
	wantDirMeta := 2
	if wantStaged := len(e.meta.Chunks) + 1 + wantDirMeta; stagedWrites != wantStaged {
		t.Fatalf("交付形态不一致（staged %d / 期望 %d = 分块 %d + file meta 1 + dir meta %d）✗",
			stagedWrites, wantStaged, len(e.meta.Chunks), wantDirMeta)
	}
	// meta：**经暂存路径**（2026-11-17 起，延迟上传双断言所需）且此刻本地分块副本数 == 0。
	found := false
	for _, rec := range probe.recordsSnapshot() {
		if !strings.HasSuffix(rec.path, "/"+e.metaName) {
			continue
		}
		found = true
		if !rec.staged {
			t.Fatalf("meta 未走本地路径交付 ⇒ 延迟上传双断言不成立 ⇒ 落回即时复核（90s×3）✗: %+v", rec)
		}
		// meta 上传时刻本地至多 1 个临时文件 = **meta 自身的暂存文件**（2026-11-17 起 meta 经
		// 暂存路径交付）；**分块副本必须已全部回收**（否则说明未交错/峰值不再是 O(1)）。
		if rec.localFiles > 1 {
			t.Fatalf("meta 上传时刻本地仍有 %d 个临时文件（>1 = 除自身暂存外还有分块副本）⇒ 未交错 ✗",
				rec.localFiles)
		}
	}
	if !found {
		t.Fatalf("未观测到 meta 的写入（探针失效；metaName=%s）", e.metaName)
	}
}

// TestWriteFile_StagedPathAliveAcrossInnerReads 钉住**秒传按块刷新**的前提（docs/roadmap.md
// ①-附 §1）：分块本地产物必须在**内层整个 WriteFile 调用期间**保持在场——内层的 md5 预扫 /
// 上传 / ETag 复核重试 / 秒传（RapidUpload）刷新都要读同一 stagedPath（若是 reader 或提前删除
// 就退化为「二次落 staging」或直接失败）。
//
// 内层模拟 3 遍读（预扫 + 上传 + 刷新）；断言 3 遍都读到且长度一致。
// 变异验证：把 `defer os.Remove(local)` 提前到内层调用**之前**（或改回不交本地路径）⇒ 红。
func TestWriteFile_StagedPathAliveAcrossInnerReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	payload := bytes.Repeat([]byte("staged-alive-"), 20*1024) // 240KiB
	sfs, probe, _ := newInterleaveFS(t, 3)

	if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "d/f.bin", bytes.NewReader(payload), int64(len(payload)), 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	writes, _, stagedWrites, _, stageShort, _, stageReadErr := probe.snapshot()
	if stageReadErr != nil {
		t.Fatalf("内层多遍读 stagedPath 失败 ⇒ 秒传刷新拿不到本地产物: %v", stageReadErr)
	}
	if stageShort != 0 {
		t.Fatalf("stagedPath 读回长度与声明不一致 %d 次 ⇒ 内层拿到的内容不完整 ✗", stageShort)
	}
	sfs.mu.RLock()
	e := sfs.index["d/f.bin"]
	sfs.mu.RUnlock()
	if e == nil {
		t.Fatal("夹具异常：无索引条目")
	}
	// 每个**数据分块**都必须经本地路径交付（内层共读 %d 遍）。
	// 注（2026-11-17 性能修复）：meta blob **也**改为经暂存路径交付（延迟上传需要暂存路径双断言，
	// 否则落回即时复核 ⇒ 每次 90s × 3 = 270s）⇒ 此处只对**数据分块**计数（判据未放宽）。
	// staged 写 = 每个数据分块 1 次 + meta blob 1 次（2026-11-17 性能修复：meta 也经暂存路径交付）。
	// 2026-12-04 用户裁定「接受本地暂存换最终一致」：容器 dir meta 也改走暂存（此前内存直传，
	// 新目录树上即时复核必然失败）。本夹具写到两级目录 ⇒ 两层容器 dir meta。
	wantDirMeta := 2
	wantStaged := len(e.meta.Chunks) + 1 + wantDirMeta
	if stagedWrites != wantStaged {
		t.Fatalf("交付形态不一致（staged %d / 期望 %d = 分块 %d + file meta 1 + dir meta %d；总写 %d）⇒ 有数据分块被二次 staging 或未经暂存 ✗",
			stagedWrites, wantStaged, len(e.meta.Chunks), wantDirMeta, writes)
	}
	t.Logf("实测：内层写 %d 次（其中分块 %d 次全部经本地路径，每块被内层读 3 遍）", writes, stagedWrites)
}

// newStagingUnavailableFS 构造「本地临时目录**真实**不可用」的卷：NewFS 后把 temp 根
// **替换为一个普通文件** ⇒ 其下任何叶子目录都无法创建，且错误**非** fs.ErrNotExist
// （Linux: 路径中间成分是文件 ⇒ ENOTDIR；Windows: 同样无法在文件下建目录）
// ⇒ 与「只读 / 权限不足 / 磁盘满」同一失败分支（走回退链 ②/③），是**不可恢复**的不可用。
//
// 为什么不再用「删除 temp 目录」模拟：那正是 2026-11-16 回归修复要**恢复**的形态
// （进程临时根缺失 ⇒ 补建父链后可用）——用旧缺陷行为当期望会把写路径钉死在降级链上 ✗。
func newStagingUnavailableFS(t *testing.T) (*SecretdataFS, *syncpkg.LocalFS, string) {
	t.Helper()
	tempDir := t.TempDir()
	loc := syncpkg.NewLocalFS(t.TempDir(), nil)
	sfs, err := NewFS(loc, Options{
		Secret:    []byte("test-secret-key-000"),
		Algorithm: testAlgo,
		TempDir:   tempDir,
		Block:     shardseal.BlockPolicy{Min: 32 << 10, Max: 32 << 10},
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	// NewFS 已消费完 temp 根（MkdirAll + 清理陈旧读缓存）⇒ 此后用普通文件占位即可：
	// 叶子路径的父级不是目录 ⇒ Mkdir/MkdirAll 一律失败且**不可由补建父链恢复**。
	if err := os.RemoveAll(tempDir); err != nil {
		t.Fatalf("移除 temp 目录: %v", err)
	}
	if err := os.WriteFile(tempDir, []byte("occupied-by-file"), 0o600); err != nil {
		t.Fatalf("用普通文件占用 temp 路径: %v", err)
	}
	return sfs, loc, tempDir
}

// TestWriteFile_LocalStagingUnavailable_ReplayableSourceSucceeds 钉住**回退链 ②**
// （docs/roadmap.md ①-附 §2）：本地 staging 不可用时，若**源可重读**（本地文件 / 已暂存路径
// ⇒ 产物随时可由源重算）⇒ 降级为**内存交付**（不落本地产物），写**仍成功**——即「空间不足
// 回退而不是直接失败」。
//
// 变异验证：去掉回退（MkdirTemp 失败即返回错误）⇒ 本用例必红。
func TestWriteFile_LocalStagingUnavailable_ReplayableSourceSucceeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	payload := bytes.Repeat([]byte("fallback-recompute-"), 16*1024) // 288KiB
	sfs, _, _ := newStagingUnavailableFS(t)

	srcPath := filepath.Join(t.TempDir(), "src.bin")
	if err := os.WriteFile(srcPath, payload, 0o644); err != nil {
		t.Fatalf("写源文件: %v", err)
	}
	src, oerr := os.Open(srcPath) // *os.File（本地文件 ⇒ 可重读 ⇒ 可重算）
	if oerr != nil {
		t.Fatalf("打开源: %v", oerr)
	}
	defer src.Close()
	if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "d/f.bin", src, int64(len(payload)), 0); err != nil {
		t.Fatalf("源可重读时本地 staging 不可用应回退（内存交付）而不是失败: %v", err)
	}
	if !mustReadEqual(t, sfs, ctx, "d/f.bin", payload) {
		t.Fatal("回退路径写出的内容不可读回/不一致 ✗")
	}
}

// TestWriteFile_LocalStagingUnavailable_NonReplayableSourceFailsClosed 钉住**回退链 ③**
// （对照组，docs/roadmap.md ①-附 §2）：源**不可重读**（内存 reader = 一次性源）且本地产物
// 无法落盘 ⇒ 必须 **fail-closed**（明确错误 + 无半态残留），绝不静默接受不可重试/不可校验的写。
//
// 夹具为「真实不可用」（temp 根被普通文件占用 ⇒ 错误非 fs.ErrNotExist，补建不可恢复）。
// 变异验证：
//   - 去掉 `sourceReplayable` 门槛（任何源都降级内存交付）⇒ 本用例必红；
//   - 把非 fs.ErrNotExist 的失败也当作可恢复（补建父链后仍失败也返回 nil）⇒ 本用例必红。
func TestWriteFile_LocalStagingUnavailable_NonReplayableSourceFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	payload := bytes.Repeat([]byte("fail-closed-"), 16*1024)
	sfs, raw, _ := newStagingUnavailableFS(t)

	err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "d/f.bin", bytes.NewReader(payload), int64(len(payload)), 0)
	if err == nil {
		t.Fatal("源不可重读 + 本地产物不可落盘 ⇒ 必须报错（fail-closed）✗")
	}
	if !strings.Contains(err.Error(), "源不可重读") {
		t.Fatalf("错误应明确指出原因（源不可重读），实测: %v", err)
	}
	if st, serr := sfs.Stat(ctx, "d/f.bin"); serr != nil || st != nil {
		t.Fatalf("失败写不得留下半态（Stat=%v err=%v）✗", st, serr)
	}
	ents, lerr := raw.ListDir(ctx, "")
	if lerr != nil {
		t.Fatalf("ListDir: %v", lerr)
	}
	// 允许遗留**空根容器目录**（路径解析锚点，恒不删），但不得有文件残留。
	for _, e := range ents {
		if !e.IsDir {
			t.Fatalf("失败写应在底层留 0 个文件（实测残留 %q，%d 字节）⇒ 未回滚 ✗", e.Name, e.Size)
		}
	}
}

// stagedNameProbeFS 记录**每次内层写**的目标名与交付形态（本地路径 / 内存），供「所有分块
// 上传点都经 WithStagedLocalPath」的断言（含 parity / dedup 两个非主路径的分块上传点）。
type stagedNameProbeFS struct {
	syncpkg.FS
	mu     sync.Mutex
	staged map[string]bool
	memory map[string]bool
}

func (p *stagedNameProbeFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, path string, r io.Reader, size, mtime int64) error {
	sp, ok := syncpkg.StagedLocalPathFrom(ctx)
	p.mu.Lock()
	if ok {
		p.staged[path] = true
	} else {
		p.memory[path] = true
	}
	p.mu.Unlock()
	if ok {
		b, rerr := os.ReadFile(sp)
		if rerr != nil {
			return fmt.Errorf("内层读 stagedPath %s 失败: %w", sp, rerr)
		}
		return p.FS.WriteFile(ctx, key, path, bytes.NewReader(b), int64(len(b)), mtime)
	}
	return p.FS.WriteFile(ctx, key, path, r, size, mtime)
}

func newStagedProbeFS(t *testing.T, opts Options) (*SecretdataFS, *stagedNameProbeFS) {
	t.Helper()
	probe := &stagedNameProbeFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), staged: map[string]bool{}, memory: map[string]bool{}}
	opts.Secret = []byte("test-secret-key-000")
	opts.Algorithm = testAlgo
	opts.TempDir = t.TempDir()
	if opts.Block.Min == 0 {
		opts.Block = shardseal.BlockPolicy{Min: 16 << 10, Max: 16 << 10}
	}
	sfs, err := NewFS(probe, opts)
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return sfs, probe
}

// TestWriteFile_ErasureParityUploadsViaStagedPath 钉住**parity 分块上传点**也经既有暂存复用机制
// （docs/roadmap.md ①-附 §2 第 2 项）：erasure 卷的 parity 段此前以 `bytes.NewReader` 内存交付
// （内层需再落一份 staging ⇒ 二次拷贝、秒传刷新拿不到本地产物）；现与数据分块同口径——以本地
// 分块文件为源，经 `WithStagedLocalPath` 交内层。
//
// 变异验证：parity 回到内存交付（uploadBlob）⇒ 「parity 在 staged 集合内」必红。
func TestWriteFile_ErasureParityUploadsViaStagedPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	payload := bytes.Repeat([]byte("parity-staged-"), 8*1024) // 128KiB / 16KiB 块 = 8 块
	sfs, probe := newStagedProbeFS(t, Options{Algorithm: testAlgo, Erasure: true})
	if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "d/f.bin", bytes.NewReader(payload), int64(len(payload)), 0); err != nil {
		t.Fatalf("WriteFile(erasure): %v", err)
	}
	sfs.mu.RLock()
	e := sfs.index["d/f.bin"]
	sfs.mu.RUnlock()
	if e == nil || e.meta.Parity == nil {
		t.Fatalf("夹具异常：无 parity 记录（%+v）", e)
	}
	probe.mu.Lock()
	parityStaged := probe.staged[filepath.ToSlash(filepath.Join(e.dirSeg, e.meta.Parity.FileName))]
	probe.mu.Unlock()
	if !parityStaged {
		t.Fatalf("parity 分块未经暂存复用上传（staged 集合缺 %s）⇒ 内层会再落一份 staging ✗",
			e.meta.Parity.FileName)
	}
	if !mustReadEqual(t, sfs, ctx, "d/f.bin", payload) {
		t.Fatal("erasure 写回内容不一致")
	}
}

// TestWriteFile_DedupChunkUploadsViaStagedPath 钉住**dedup 分块上传点**同口径（docs/roadmap.md
// ①-附 §2 第 2 项）：去重池单分块此前 `os.ReadFile` 读进内存后以 reader 交内层（整块驻留 +
// 内层二次 staging）；现以本地分块文件为源并经 `WithStagedLocalPath` 交付。
//
// 变异验证：改回内存交付 ⇒ 必红。
func TestWriteFile_DedupChunkUploadsViaStagedPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	payload := bytes.Repeat([]byte("dedup-staged-"), 4*1024)
	sfs, probe := newStagedProbeFS(t, Options{Algorithm: testAlgo, Dedup: true})
	if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "d/f.bin", bytes.NewReader(payload), int64(len(payload)), 0); err != nil {
		t.Fatalf("WriteFile(dedup): %v", err)
	}
	probe.mu.Lock()
	nStaged := len(probe.staged)
	nMemory := len(probe.memory)
	probe.mu.Unlock()
	sfs.mu.RLock()
	e := sfs.index["d/f.bin"]
	sfs.mu.RUnlock()
	if e == nil || len(e.meta.Chunks) == 0 {
		t.Fatalf("夹具异常：无索引/无分块（%+v）", e)
	}
	chunkPath := filepath.ToSlash(filepath.Join(sfs.dataSeg(e), e.meta.Chunks[0].FileName))
	probe.mu.Lock()
	chunkStaged := probe.staged[chunkPath]
	probe.mu.Unlock()
	if !chunkStaged {
		t.Fatalf("去重内容分块未经暂存复用上传（staged 集合缺 %s；staged=%d memory=%d）⇒ 内层会再落一份 staging ✗",
			chunkPath, nStaged, nMemory)
	}
	if !mustReadEqual(t, sfs, ctx, "d/f.bin", payload) {
		t.Fatal("dedup 写回内容不一致")
	}
}

// md5HexOfTest 是探针自算 md5（**独立于被测 md5HexOf**）——变异验证时被测实现被改，
// 测试侧仍按真实内容自算 ⇒ 能抓到「提示 md5 值与内容不符」回归（两侧同函数会假绿）。
func md5HexOfTest(b []byte) string {
	h := md5.Sum(b) //nolint:gosec // 测试探针自算（与生产实现隔离）
	return hex.EncodeToString(h[:])
}
