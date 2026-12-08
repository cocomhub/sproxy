// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair_dedup_test.go 钉住「去重引用文件的分块在**池容器**（Extra["dedup"]），
// 修复必须按 dataDir 列举/写入」——真机 2026-12-08：审计按 `chunkDirOf` 报缺块，
// 而修复按 `dirSeg` 列举 ⇒ 判「无缺失」并把事项**错误闭环**（数据实际仍缺）。

import (
	"bytes"
	"context"
	"io"
	"path"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestRepairChunks_DedupFileUsesDataDir 去重文件删池内分块 ⇒ 修复必须能找到并补齐。
func TestRepairChunks_DedupFileUsesDataDir(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := syncpkg.NewLocalFS(t.TempDir(), nil)
	fs, ferr := NewFS(inner, Options{
		Secret:    []byte("dedup-repair-secret-0001"),
		Algorithm: testAlgo,
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 16 << 10, Max: 24 << 10},
		TempDir:   t.TempDir(),
		Dedup:     true,
	})
	if ferr != nil {
		t.Fatalf("NewFS: %v", ferr)
	}
	payload := bytes.Repeat([]byte("dedup-repair-"), 6000)
	writeDedupFile(t, fs, payload)

	fs.mu.RLock()
	e := fs.index["d/f.bin"]
	fs.mu.RUnlock()
	if e == nil || e.meta == nil || len(e.meta.Chunks) == 0 {
		t.Fatalf("夹具应有分块（去重池可能单块）")
	}
	// 去重引用文件：分块在池容器（dataDir），不是 meta 所在容器。
	if e.dataDir == "" {
		t.Skip("该文件不是去重引用（dataDir 为空），用例前提不成立")
	}
	if e.dataDir == e.dirSeg {
		t.Fatalf("前提：去重池容器应与 meta 容器不同")
	}
	victim := e.meta.Chunks[0]
	if derr := fs.inner.Delete(ctx, path.Join(e.dataDir, victim.FileName)); derr != nil {
		t.Fatalf("删池内分块: %v", derr)
	}

	// dry-run 必须**报告缺失**（此前会误报「无缺失」）。
	src := writeTempFile(t, payload)
	rep, err := fs.RepairChunksFromLocalSource(ctx, "d/f.bin", src, t.TempDir(), true)
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if len(rep.Missing) != 1 {
		t.Fatalf("dry-run 必须发现池内缺失 1 块，实际 %+v", rep.Missing)
	}
	// 真修
	rep, err = fs.RepairChunksFromLocalSource(ctx, "d/f.bin", src, t.TempDir(), false)
	if err != nil {
		t.Fatalf("修复: %v", err)
	}
	if len(rep.Repaired) != 1 || len(rep.StillMissing) != 0 {
		t.Fatalf("应修 1 块且无残留：%+v", rep)
	}
	rc, rerr := fs.OpenRead(ctx, "d/f.bin")
	if rerr != nil {
		t.Fatalf("OpenRead: %v", rerr)
	}
	defer func() { _ = rc.Close() }()
	got, rerr := io.ReadAll(rc)
	if rerr != nil {
		t.Fatalf("ReadAll: %v", rerr)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("修复后内容不一致（got %d want %d）", len(got), len(payload))
	}
}
