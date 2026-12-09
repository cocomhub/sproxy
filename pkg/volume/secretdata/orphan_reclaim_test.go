// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// newOrphanReclaimFS 建本地卷并写一个文件 + 一个孤儿块（无任何 meta 引用）。
func newOrphanReclaimFS(t *testing.T) (*SecretdataFS, string) {
	t.Helper()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	ctx := context.Background()
	body := bytes.Repeat([]byte("orphan-reclaim-"), 400)
	if werr := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, "d/f.bin", bytes.NewReader(body),
		int64(len(body)), time.Now().Unix()); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	sfs.mu.RLock()
	container := sfs.dirSegs["d"]
	sfs.mu.RUnlock()
	if container == "" {
		t.Fatal("夹具异常：无容器")
	}
	orphan := "AAAorphanReclaimName000000000000000000"
	if werr := sfs.inner.WriteFile(ctx, syncpkg.LogicalKey{}, filepath.Join(container, orphan),
		bytes.NewReader([]byte("deadbeef")), 8, time.Now().Unix()); werr != nil {
		t.Fatalf("写孤儿块: %v", werr)
	}
	return sfs, orphan
}

// TestReclaimOrphanChunks_DryRunThenReclaim 锁定核心：dry-run 只出清单（不删），
// 写模式先落盘清单再删，且孤儿块真的消失。
func TestReclaimOrphanChunks_DryRunThenReclaim(t *testing.T) {
	t.Parallel()
	sfs, orphan := newOrphanReclaimFS(t)
	ctx := context.Background()

	dry, err := sfs.ReclaimOrphanChunks(ctx, "", true)
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if dry.Candidates != 1 || dry.Reclaimed != 0 {
		t.Fatalf("dry-run 应报 1 个候选且不删（candidates=%d reclaimed=%d）", dry.Candidates, dry.Reclaimed)
	}
	if rep, oerr := sfs.OrphanChunks(ctx); oerr != nil || len(rep.Chunks) != 1 {
		t.Fatalf("dry-run 不得删除孤儿块（remaining=%d err=%v）", len(rep.Chunks), oerr)
	}

	backup := t.TempDir()
	rep, rerr := sfs.ReclaimOrphanChunks(ctx, backup, false)
	if rerr != nil {
		t.Fatalf("reclaim: %v", rerr)
	}
	if rep.Reclaimed != 1 {
		t.Fatalf("应删除 1 个孤儿块，实得 %d（skipped=%v）", rep.Reclaimed, rep.Skipped)
	}
	if rep.Manifest == "" {
		t.Fatal("写模式必须落盘清单（删除前唯一可追溯物）")
	}
	// 清单内容必须包含被删的块（可追溯）。
	blob, merr := os.ReadFile(rep.Manifest)
	if merr != nil {
		t.Fatalf("读清单: %v", merr)
	}
	var mf orphanManifest
	if jerr := json.Unmarshal(blob, &mf); jerr != nil {
		t.Fatalf("解析清单: %v", jerr)
	}
	if mf.Count != 1 || len(mf.Chunks) != 1 || mf.Chunks[0].Name != orphan {
		t.Fatalf("清单必须记录被删的块（count=%d chunks=%+v）", mf.Count, mf.Chunks)
	}
	// 复核：孤儿清单应为空。
	left, oerr := sfs.OrphanChunks(ctx)
	if oerr != nil {
		t.Fatalf("OrphanChunks(after): %v", oerr)
	}
	if len(left.Chunks) != 0 {
		t.Fatalf("回收后不应再有孤儿块，实得 %d", len(left.Chunks))
	}
}

// TestReclaimOrphanChunks_WriteRequiresBackupDir 写模式无目录 ⇒ 报错且**不删**。
func TestReclaimOrphanChunks_WriteRequiresBackupDir(t *testing.T) {
	t.Parallel()
	sfs, _ := newOrphanReclaimFS(t)
	if _, err := sfs.ReclaimOrphanChunks(context.Background(), "", false); err == nil {
		t.Fatal("无清单目录时写模式必须报错")
	} else if err != ErrNoOrphanManifestDir && !bytes.Contains([]byte(err.Error()), []byte("备份目录为空")) {
		t.Fatalf("错误应为 ErrNoOrphanManifestDir，实得: %v", err)
	}
	if rep, oerr := sfs.OrphanChunks(context.Background()); oerr != nil || len(rep.Chunks) != 1 {
		t.Fatalf("拒绝删除时必须原样保留孤儿块（remaining=%d err=%v）", len(rep.Chunks), oerr)
	}
}

// TestReclaimOrphanChunks_KeepsReferencedChunks 必须只删孤儿：活文件引用的块**绝不删**
// （若误删，活文件立刻不可读）。
func TestReclaimOrphanChunks_KeepsReferencedChunks(t *testing.T) {
	t.Parallel()
	sfs, _ := newOrphanReclaimFS(t)
	ctx := context.Background()
	rep, err := sfs.ReclaimOrphanChunks(ctx, t.TempDir(), false)
	if err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	if rep.Reclaimed != 1 {
		t.Fatalf("只应删 1 个孤儿块，实得 %d", rep.Reclaimed)
	}
	rc, oerr := sfs.OpenRead(ctx, "d/f.bin")
	if oerr != nil {
		t.Fatalf("活文件必须仍可读: %v", oerr)
	}
	back, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil || len(back) == 0 {
		t.Fatalf("活文件内容必须完好（err=%v len=%d）", rerr, len(back))
	}
}
