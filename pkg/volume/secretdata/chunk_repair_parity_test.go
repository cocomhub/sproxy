// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair_parity_test.go 钉住「从 parity 自愈缺失分块」（2026-12-05）：
// 这是唯一**不需要外部源**的修复路径，也是 erasure 评估 §3.7.1 缺口①的实现。
//
// 关键判据：修复后**内容必须与原始完全一致**；parity 缺失/多块丢失必须失败（fail-closed）。

import (
	"bytes"
	"context"
	"io"
	"path"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// innerExistsParity 判定底层对象是否存在。
//
// 注意：`LocalFS.Stat` 对不存在路径可能返回 `(nil, nil)`（本仓实测）⇒ 必须判 entry 非 nil。
func innerExistsParity(ctx context.Context, fs syncpkg.FS, p string) bool {
	ent, err := fs.Stat(ctx, p)
	return err == nil && ent != nil
}

// newErasureTestFS 构造启用 erasure 的小块卷（3+ 块才会生成 parity）。
func newErasureTestFS(t *testing.T) *SecretdataFS {
	t.Helper()
	fs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil), Options{
		Secret:    convTestSecret,
		Algorithm: shardseal.AlgorithmNameConvergent,
		Erasure:   true,
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 16 << 10, Max: 24 << 10},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return fs
}

func readAllParity(t *testing.T, fs *SecretdataFS, rel string) []byte {
	t.Helper()
	rc, err := fs.OpenRead(context.Background(), rel)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer func() { _ = rc.Close() }()
	b, rerr := io.ReadAll(rc)
	if rerr != nil {
		t.Fatalf("ReadAll: %v", rerr)
	}
	return b
}

// TestRepairChunksFromParity_HealsDeletedChunk 删掉一个数据分块 ⇒ parity 复原并写回，内容一致。
func TestRepairChunksFromParity_HealsDeletedChunk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newErasureTestFS(t)
	want := bytes.Repeat([]byte("0123456789abcdef"), 6000) // ~96 KiB ⇒ 多块
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a/big.bin", bytes.NewReader(want), int64(len(want)), time.Now().UnixNano()); err != nil {
		t.Fatalf("写入: %v", err)
	}
	fs.mu.RLock()
	e := fs.index["a/big.bin"]
	fs.mu.RUnlock()
	if e == nil || e.meta == nil || len(e.meta.Chunks) < 2 {
		t.Fatalf("夹具应有 ≥2 分块：%+v", e)
	}
	if e.meta.Parity == nil {
		t.Fatal("erasure 卷应生成 parity")
	}

	// 模拟远端丢失一个数据分块：直接删底层 blob。
	victim := e.meta.Chunks[1]
	if err := fs.inner.Delete(ctx, path.Join(fs.dataSeg(e), victim.FileName)); err != nil {
		t.Fatalf("删除分块: %v", err)
	}

	// dry-run 先报计划（不写）。
	rep, err := fs.RepairChunksFromParity(ctx, "a/big.bin", "", true)
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if len(rep.Missing) != 1 || rep.Missing[0] != victim.Index {
		t.Fatalf("dry-run 应报缺失块 %d，实际 %v", victim.Index, rep.Missing)
	}
	if innerExistsParity(ctx, fs.inner, path.Join(fs.dataSeg(e), victim.FileName)) {
		t.Fatal("dry-run 不得写回")
	}

	// 写模式（带备份）。
	rep2, err := fs.RepairChunksFromParity(ctx, "a/big.bin", t.TempDir(), false)
	if err != nil {
		t.Fatalf("修复: %v", err)
	}
	if len(rep2.Repaired) != 1 || len(rep2.StillMissing) != 0 {
		t.Fatalf("应修复 1 块且无残留：%+v", rep2)
	}
	if !innerExistsParity(ctx, fs.inner, path.Join(fs.dataSeg(e), victim.FileName)) {
		t.Fatal("修复后分块应存在")
	}
	if got := readAllParity(t, fs, "a/big.bin"); !bytes.Equal(got, want) {
		t.Fatalf("修复后内容不一致（got %d bytes, want %d）", len(got), len(want))
	}
}

// TestRepairChunksFromParity_RequiresErasure 非 erasure 卷 ⇒ 明确不可用（不猜）。
func TestRepairChunksFromParity_RequiresErasure(t *testing.T) {
	t.Parallel()
	fs := newFSSharedInner(t, syncpkg.NewLocalFS(t.TempDir(), nil))
	if _, err := fs.RepairChunksFromParity(context.Background(), "a/x.bin", "", true); err == nil {
		t.Fatal("非 erasure 卷应返回不可用")
	}
}

// TestRepairChunksFromParity_ParityMissingFailsFailClosed parity 自身缺失 ⇒ 修复失败（不静默成功）。
func TestRepairChunksFromParity_ParityMissingFailsFailClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newErasureTestFS(t)
	want := bytes.Repeat([]byte("abcdefgh"), 8000)
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a/x.bin", bytes.NewReader(want), int64(len(want)), 0); err != nil {
		t.Fatalf("写入: %v", err)
	}
	fs.mu.RLock()
	e := fs.index["a/x.bin"]
	fs.mu.RUnlock()
	if e == nil || e.meta == nil || e.meta.Parity == nil {
		t.Fatal("夹具缺 parity")
	}
	// 同时删「一个数据块」与 parity ⇒ 无法复原。
	if err := fs.inner.Delete(ctx, path.Join(fs.dataSeg(e), e.meta.Chunks[0].FileName)); err != nil {
		t.Fatalf("删数据块: %v", err)
	}
	if err := fs.inner.Delete(ctx, path.Join(fs.dataSeg(e), e.meta.Parity.FileName)); err != nil {
		t.Fatalf("删 parity: %v", err)
	}
	if _, err := fs.RepairChunksFromParity(ctx, "a/x.bin", t.TempDir(), false); err == nil {
		t.Fatal("parity 缺失时必须报错（fail-closed）")
	}
}
