// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair_test.go 钉住「只修复缺失分块」（2026-12-04 用户要求）。
//
// 前提：meta 里每块都有 OrigSHA256 / EncSHA256 / EncMD5（真实 meta 已存）。
// 语义：读该块明文 → 双摘要校验 → 重算同名同字节密文 → 只上传这一块。
// 安全：明文不符/重算不符 ⇒ 拒绝写入（绝不写错块）；v1 随机档 ⇒ 不支持。

import (
	"bytes"
	"context"
	"io"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// testConvMultiChunkBlock 是「多分块」夹具共用的分块策略（4–8 KiB）。
//
// 单一事实源：夹具与代价预算检查都引用它，避免「改了 Block 忘了改预算」或反向漂移。
// 历史（2026-12-07）：这里曾是 64–128 B ⇒ ~680 KiB payload 产生 **约 7000 个分块**
// （每块一个独立 blob 文件），单例 46–50s，把 CI 的 `Test Heavy (windows)` 拖到 1140s。
var testConvMultiChunkBlock = shardseal.BlockPolicy{Mode: "random", Min: 4 << 10, Max: 8 << 10}

// writeConvMultiChunk 写一个多分块文件，返回 (fs, root, payload)。
func writeConvMultiChunk(t *testing.T) (*SecretdataFS, string, []byte) {
	t.Helper()
	root := t.TempDir()
	fs, err := NewFS(syncpkg.NewLocalFS(root, nil), Options{
		Secret:    convTestSecret,
		Algorithm: shardseal.AlgorithmNameConvergent,
		// **分块大小 4–8 KiB**（2026-12-07）：此前 64–128 B，对 ~680 KiB payload 意味着约
		// **7000 个分块**（`Block.Min/Max` 是**块（chunk）**大小，每块一个独立 blob 文件：
		// confine + 写 + rename）；而本组用例只需「多分块」这一性质（哪一块缺失、只修它、
		// 其余不变）。分块数由 checkTestChunkBudget 兜底（见 testfixture_budget_internal_test.go）。
		// 实测（各 2 次）：`TestRepairMissingChunks_RepairsOnlyMissing` 50.6/46.1s → 2.90/3.19s。
		// 见 docs/testing/ci-hotspot-analysis.md §18。
		Block:   testConvMultiChunkBlock,
		TempDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	payload := bytes.Repeat([]byte("repair-one-chunk-"), 40<<10)
	// 夹具代价预算：分块数由「payload / 平均分块」决定（见 §18——别再把它当 blocklet 填）。
	if berr := checkTestChunkBudget(int64(len(payload)), testConvMultiChunkBlock); berr != nil {
		t.Fatalf("夹具预算: %v", berr)
	}
	if werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "a/b.bin", bytes.NewReader(payload), int64(len(payload)), 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	return fs, root, payload
}

// TestRepairMissingChunks_RepairsOnlyMissing 删一个分块 ⇒ 只修复它，其余不变，数据可读。
func TestRepairMissingChunks_RepairsOnlyMissing(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	_ = rep
	fs, root, payload := writeConvMultiChunk(t)
	fs.mu.RLock()
	e := fs.index["a/b.bin"]
	container := e.dirSeg
	mm := e.meta
	fs.mu.RUnlock()
	if len(mm.Chunks) < 2 {
		t.Fatalf("夹具应多分块（got %d）", len(mm.Chunks))
	}
	victim := mm.Chunks[1]
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(container), victim.FileName)); err != nil {
		t.Fatalf("删除分块: %v", err)
	}

	repaired, still, err := fs.RepairMissingChunks(context.Background(), "a/b.bin",
		func(off, size int64) ([]byte, error) { return payload[off : off+size], nil })
	if err != nil {
		t.Fatalf("RepairMissingChunks: %v", err)
	}
	if len(repaired) != 1 || repaired[0] != victim.Index {
		t.Fatalf("应只修复缺失的那块（got %+v want index %d）", repaired, victim.Index)
	}
	if len(still) != 0 {
		t.Fatalf("复核应无残留缺失：%+v", still)
	}
	// 全块回归 + 数据可读。
	if again, _ := fs.missingChunkIdx(context.Background(), container, mm); len(again) != 0 {
		t.Fatalf("修复后仍缺块：%+v", again)
	}
	rc, rerr := fs.OpenRead(context.Background(), "a/b.bin")
	if rerr != nil {
		t.Fatalf("修复后应可读：%v", rerr)
	}
	defer func() { _ = rc.Close() }()
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(rc, got); err != nil {
		t.Fatalf("读回失败：%v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("修复后内容与原始不一致")
	}
}

// TestRepairMissingChunks_RefusesWrongPlaintext 明文不是该块 ⇒ 拒绝（不写错块）。
func TestRepairMissingChunks_RefusesWrongPlaintext(t *testing.T) {
	t.Parallel()
	fs, root, payload := writeConvMultiChunk(t)
	fs.mu.RLock()
	e := fs.index["a/b.bin"]
	container := e.dirSeg
	mm := e.meta
	fs.mu.RUnlock()
	victim := mm.Chunks[1]
	victimPath := filepath.Join(root, filepath.FromSlash(container), victim.FileName)
	if err := os.Remove(victimPath); err != nil {
		t.Fatalf("删除分块: %v", err)
	}

	_, _, err := fs.RepairMissingChunks(context.Background(), "a/b.bin",
		func(off, size int64) ([]byte, error) {
			bad := make([]byte, size)
			copy(bad, payload[off:off+size])
			bad[0] ^= 0xFF // 篡改一字节
			return bad, nil
		})
	if err == nil {
		t.Fatal("明文摘要不符必须拒绝（fail-closed）")
	}
	if _, serr := os.Stat(victimPath); !os.IsNotExist(serr) {
		t.Fatalf("拒绝时不得写入任何块：%v", serr)
	}
}

// TestRepairMissingChunks_UnsupportedForV1 v1 随机档 ⇒ 不支持（不得假装可复现）。
// TestRepairMissingChunks_SupportedForV1 非收敛档（v1 随机档）**也支持**只修缺失分块：
// meta 记录了 blob 名与明文区间 ⇒ 重新加密 + 回写 meta（2026-12-07 用户指出）。
func TestRepairMissingChunks_SupportedForV1(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	fs, err := NewFS(syncpkg.NewLocalFS(root, nil), Options{
		Secret: convTestSecret, Algorithm: testAlgo, TempDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	if fs.convergent {
		t.Fatal("夹具前提：testAlgo 应为非收敛")
	}
	payload := bytes.Repeat([]byte("v1-"), 4000)
	if werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "v1.bin", bytes.NewReader(payload), int64(len(payload)), 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	fs.mu.RLock()
	e := fs.index["v1.bin"]
	fs.mu.RUnlock()
	victim := e.meta.Chunks[0]
	if derr := fs.inner.Delete(context.Background(), path.Join(fs.dataSeg(e), victim.FileName)); derr != nil {
		t.Fatalf("删分块: %v", derr)
	}
	repaired, still, rerr := fs.RepairMissingChunks(context.Background(), "v1.bin",
		func(off, size int64) ([]byte, error) { return payload[off : off+size], nil })
	if rerr != nil {
		t.Fatalf("v1 修复应成功：%v", rerr)
	}
	if len(repaired) != 1 || len(still) != 0 {
		t.Fatalf("应修 1 块无残留：repaired=%v still=%v", repaired, still)
	}
}

// TestRepairChunksFromLocalSource_BacksUpThenRepairs 先备份（meta blob + 清单）再修；
// 源文件本身只读（备份内容可回滚）。
func TestRepairChunksFromLocalSource_BacksUpThenRepairs(t *testing.T) {
	t.Parallel()
	fs, root, payload := writeConvMultiChunk(t)
	srcPath := filepath.Join(t.TempDir(), "source.bin")
	if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
		t.Fatalf("写源文件: %v", err)
	}
	backupRoot := t.TempDir()
	fs.mu.RLock()
	e := fs.index["a/b.bin"]
	container, metaName := e.dirSeg, e.metaName
	mm := e.meta
	fs.mu.RUnlock()
	victim := mm.Chunks[1]
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(container), victim.FileName)); err != nil {
		t.Fatalf("删除分块: %v", err)
	}

	rep, err := fs.RepairChunksFromLocalSource(context.Background(), "a/b.bin", srcPath, backupRoot, false)
	if err != nil {
		t.Fatalf("RepairChunksFromLocalSource: %v", err)
	}
	if len(rep.Repaired) != 1 || rep.Repaired[0] != victim.Index {
		t.Fatalf("应只修缺失块：%+v", rep)
	}
	if len(rep.StillMissing) != 0 {
		t.Fatalf("复核应无残留：%+v", rep.StillMissing)
	}
	// 备份必须存在：meta blob + manifest
	if rep.BackupDir == "" {
		t.Fatal("必须返回备份目录（用户要求原始文件不能丢失）")
	}
	if _, serr := os.Stat(filepath.Join(rep.BackupDir, "meta.blob.bak")); serr != nil {
		t.Fatalf("备份缺 meta blob: %v", serr)
	}
	mf, merr := os.ReadFile(filepath.Join(rep.BackupDir, "manifest.json"))
	if merr != nil {
		t.Fatalf("备份缺清单: %v", merr)
	}
	if !bytes.Contains(mf, []byte(victim.FileName)) {
		t.Fatal("清单必须含分块计划（含缺失块名）")
	}
	// 源文件字节不得被修改（只读使用）
	after, aerr := os.ReadFile(srcPath)
	if aerr != nil || !bytes.Equal(after, payload) {
		t.Fatal("源文件不得被修改")
	}
	// 数据恢复可读
	rc, rerr := fs.OpenRead(context.Background(), "a/b.bin")
	if rerr != nil {
		t.Fatalf("修复后应可读：%v", rerr)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(rc, got); err != nil {
		t.Fatalf("读回失败: %v", err)
	}
	_ = rc.Close()
	if !bytes.Equal(got, payload) {
		t.Fatal("修复后内容不一致")
	}
	_ = metaName
}

// TestRepairChunksFromLocalSource_AbortsOnSizeMismatch 源大小不符 ⇒ 中止（不备份不写）。
func TestRepairChunksFromLocalSource_AbortsOnSizeMismatch(t *testing.T) {
	t.Parallel()
	fs, root, payload := writeConvMultiChunk(t)
	bad := filepath.Join(t.TempDir(), "bad.bin")
	if err := os.WriteFile(bad, payload[:len(payload)-1], 0o600); err != nil {
		t.Fatalf("写错源: %v", err)
	}
	fs.mu.RLock()
	e := fs.index["a/b.bin"]
	container := e.dirSeg
	mm := e.meta
	fs.mu.RUnlock()
	victimPath := filepath.Join(root, filepath.FromSlash(container), mm.Chunks[1].FileName)
	if err := os.Remove(victimPath); err != nil {
		t.Fatalf("删除分块: %v", err)
	}
	backupRoot := t.TempDir()
	_, err := fs.RepairChunksFromLocalSource(context.Background(), "a/b.bin", bad, backupRoot, false)
	if err == nil {
		t.Fatal("源大小不符必须中止")
	}
	// 未写任何块 + 未产生备份
	if _, serr := os.Stat(victimPath); !os.IsNotExist(serr) {
		t.Fatal("中止后不得写入分块")
	}
	ents, _ := os.ReadDir(backupRoot)
	if len(ents) != 0 {
		t.Fatalf("中止后不应产生备份目录: %d", len(ents))
	}
}

// TestRepairChunksFromLocalSource_DryRunNoWrite dry-run 只报计划。
func TestRepairChunksFromLocalSource_DryRunNoWrite(t *testing.T) {
	t.Parallel()
	fs, root, payload := writeConvMultiChunk(t)
	srcPath := filepath.Join(t.TempDir(), "s.bin")
	if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
		t.Fatalf("写源: %v", err)
	}
	fs.mu.RLock()
	e := fs.index["a/b.bin"]
	container, victimName := e.dirSeg, e.meta.Chunks[1].FileName
	fs.mu.RUnlock()
	victimPath := filepath.Join(root, filepath.FromSlash(container), victimName)
	if err := os.Remove(victimPath); err != nil {
		t.Fatalf("删除分块: %v", err)
	}
	backupRoot := t.TempDir()
	rep, err := fs.RepairChunksFromLocalSource(context.Background(), "a/b.bin", srcPath, backupRoot, true)
	if err != nil {
		t.Fatalf("dry-run 不应报错：%v", err)
	}
	if len(rep.Missing) != 1 || len(rep.Repaired) != 0 {
		t.Fatalf("dry-run 应只报计划：%+v", rep)
	}
	if _, serr := os.Stat(victimPath); !os.IsNotExist(serr) {
		t.Fatal("dry-run 不得写入")
	}
	if ents, _ := os.ReadDir(backupRoot); len(ents) != 0 {
		t.Fatal("dry-run 不得备份（不写）")
	}
}
