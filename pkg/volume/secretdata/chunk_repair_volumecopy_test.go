// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// newVolumeCopyFS 建一个本地 secretdata 卷（测试统一入口）。
func newVolumeCopyFS(t *testing.T) *SecretdataFS {
	t.Helper()
	sfs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil),
		Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return sfs
}

// writeTwoCopies 写同一内容的两个不同路径（两份独立上传，各自容器）。
func writeTwoCopies(t *testing.T, sfs *SecretdataFS, payload []byte) (string, string) {
	t.Helper()
	ctx := context.Background()
	const a, b = "dir-a/dup.mp4", "dir-b/dup.mp4"
	for _, rel := range []string{a, b} {
		if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(payload),
			int64(len(payload)), time.Now().Unix()); err != nil {
			t.Fatalf("WriteFile %s: %v", rel, err)
		}
	}
	return a, b
}

// deleteOneChunkOf 物理删除 rel 的第 idx 个分块 blob（模拟"块丢了"）。
func deleteOneChunkOf(t *testing.T, sfs *SecretdataFS, rel string, idx int) {
	t.Helper()
	ctx := context.Background()
	sfs.mu.RLock()
	e, ok := sfs.index[rel]
	var container, name string
	if ok {
		if merr := sfs.ensureEntryMeta(ctx, e); merr != nil {
			sfs.mu.RUnlock()
			t.Fatalf("ensureEntryMeta: %v", merr)
		}
		container, name = e.dirSeg, e.meta.Chunks[idx].FileName
	}
	sfs.mu.RUnlock()
	if !ok || name == "" {
		t.Fatalf("夹具异常：无法定位分块（rel=%s idx=%d）", rel, idx)
	}
	if err := sfs.inner.Delete(ctx, path.Join(container, name)); err != nil {
		t.Fatalf("删除分块: %v", err)
	}
}

// TestRepairChunksFromVolumeCopy_UsesSiblingCopy 锁定核心能力：
// 目标缺块、本地/远端源都不可用，但卷内有同内容完整副本 ⇒ 用它补齐，且**只补缺失块**。
func TestRepairChunksFromVolumeCopy_UsesSiblingCopy(t *testing.T) {
	t.Parallel()
	sfs := newVolumeCopyFS(t)
	payload := bytes.Repeat([]byte("volume-copy-repair-"), 5000)
	victim, copyRel := writeTwoCopies(t, sfs, payload)
	deleteOneChunkOf(t, sfs, victim, 0)

	rep, err := sfs.RepairChunksFromVolumeCopy(context.Background(), victim, t.TempDir(), false)
	if err != nil {
		t.Fatalf("RepairChunksFromVolumeCopy: %v", err)
	}
	if len(rep.Missing) != 1 || len(rep.Repaired) != 1 || len(rep.StillMissing) != 0 {
		t.Fatalf("期望 缺 1 修 1 仍缺 0，实得 missing=%v repaired=%v still=%v",
			rep.Missing, rep.Repaired, rep.StillMissing)
	}
	if rep.SourcePath != "volume:"+copyRel {
		t.Fatalf("源应指向卷内副本 %q，实得 %q", copyRel, rep.SourcePath)
	}
	// 修复后必须能完整读回（内容一致）。
	rc, rerr := sfs.OpenRead(context.Background(), victim)
	if rerr != nil {
		t.Fatalf("修复后读回失败: %v", rerr)
	}
	back, berr := io.ReadAll(rc)
	_ = rc.Close()
	if berr != nil {
		t.Fatalf("修复后读回失败: %v", berr)
	}
	if !bytes.Equal(back, payload) {
		t.Fatal("修复后内容与原始不一致")
	}
}

// TestRepairChunksFromVolumeCopy_NoCopy 卷内无同内容副本 ⇒ 明确 ErrNoVolumeCopy（不适用语义）。
func TestRepairChunksFromVolumeCopy_NoCopy(t *testing.T) {
	t.Parallel()
	sfs := newVolumeCopyFS(t)
	ctx := context.Background()
	payload := bytes.Repeat([]byte("solo-"), 2000)
	const rel = "only/one.mp4"
	if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(payload),
		int64(len(payload)), time.Now().Unix()); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	deleteOneChunkOf(t, sfs, rel, 0)
	if _, err := sfs.RepairChunksFromVolumeCopy(ctx, rel, "", false); err == nil {
		t.Fatal("无副本时必须报错")
	} else if !errors.Is(err, ErrNoVolumeCopy) {
		t.Fatalf("错误应可判 ErrNoVolumeCopy（不适用），实得: %v", err)
	}
}

// TestRepairChunksFromVolumeCopy_SkipsBrokenCopy 副本自身也缺块 ⇒ 不得用它（绝不猜/写错块）。
func TestRepairChunksFromVolumeCopy_SkipsBrokenCopy(t *testing.T) {
	t.Parallel()
	sfs := newVolumeCopyFS(t)
	payload := bytes.Repeat([]byte("both-broken-"), 3000)
	victim, copyRel := writeTwoCopies(t, sfs, payload)
	deleteOneChunkOf(t, sfs, victim, 0)
	deleteOneChunkOf(t, sfs, copyRel, 0)

	if _, err := sfs.RepairChunksFromVolumeCopy(context.Background(), victim, "", false); err == nil {
		t.Fatal("副本也缺块时必须报错（不得用残缺副本当源）")
	} else if !errors.Is(err, ErrNoVolumeCopy) {
		t.Fatalf("应判 ErrNoVolumeCopy，实得: %v", err)
	}
}

// TestRepairChunksFromVolumeCopy_RejectsSameSizeDifferentContent 同大小**不代表同内容**：
// 不得把「另一个 4GB 视频」当成源（否则读回的明文摘要不符会失败，但白读上百 MB）。
func TestRepairChunksFromVolumeCopy_RejectsSameSizeDifferentContent(t *testing.T) {
	t.Parallel()
	sfs := newVolumeCopyFS(t)
	payload := bytes.Repeat([]byte("content-A-"), 3000)
	other := bytes.Repeat([]byte("content-B-"), 3000) // 同长度，不同内容
	if len(payload) != len(other) {
		t.Fatalf("夹具异常：长度不等 %d vs %d", len(payload), len(other))
	}
	ctx := context.Background()
	const a, b = "dir-a/same.mp4", "dir-b/same.mp4"
	for rel, body := range map[string][]byte{a: payload, b: other} {
		if err := sfs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(body),
			int64(len(body)), time.Now().Unix()); err != nil {
			t.Fatalf("WriteFile %s: %v", rel, err)
		}
	}
	deleteOneChunkOf(t, sfs, a, 0)
	if _, err := sfs.RepairChunksFromVolumeCopy(ctx, a, t.TempDir(), false); err == nil {
		t.Fatal("同大小不同内容不得作为副本源")
	} else if !errors.Is(err, ErrNoVolumeCopy) {
		t.Fatalf("应判 ErrNoVolumeCopy，实得: %v", err)
	}
}
