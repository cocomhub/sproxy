// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// meta_audit_recheck_test.go 钉住「审计对疑似缺失必须现场复核」——真机 2026-12-08：
// 审计用扫描开始时的**快照列举**，而百度列举可见性有 5–10 分钟滞后 ⇒ 刚写的块被判缺失，
// 但 `repair-chunks --dry-run`（现场列举）报无缺失 ⇒ 两个指标互相矛盾。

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

// TestRecheckMissing_StaleListingResolved 快照漏报的块经**现场复核**后不再算缺失。
func TestRecheckMissing_StaleListingResolved(t *testing.T) {
	t.Parallel()
	calls := 0
	list := func(context.Context) ([]syncpkg.Entry, error) {
		calls++
		ents := []syncpkg.Entry{{Name: "AAAok1"}, {Name: "AAAok2"}}
		if calls == 1 { // 第一次（快照）少一个
			return ents[:1], nil
		}
		return ents, nil
	}
	still, decided := recheckMissing(context.Background(), list, []string{"AAAok2"}, []time.Duration{time.Millisecond})
	if !decided || len(still) != 0 {
		t.Fatalf("复核后应判定「不缺」：still=%v decided=%v", still, decided)
	}
}

// TestRecheckMissing_StillMissing 复核仍缺 ⇒ 保留（不得把真问题洗掉）。
func TestRecheckMissing_StillMissing(t *testing.T) {
	t.Parallel()
	list := func(context.Context) ([]syncpkg.Entry, error) {
		return []syncpkg.Entry{{Name: "AAAok1"}}, nil
	}
	still, decided := recheckMissing(context.Background(), list, []string{"AAAgone"}, []time.Duration{time.Millisecond})
	if !decided || len(still) != 1 || still[0] != "AAAgone" {
		t.Fatalf("仍缺必须保留：still=%v decided=%v", still, decided)
	}
}

// TestRecheckMissing_ListErrorIsUndecided 列举失败 ⇒ **无法判定**（不报缺失，避免假阳性）。
func TestRecheckMissing_ListErrorIsUndecided(t *testing.T) {
	t.Parallel()
	list := func(context.Context) ([]syncpkg.Entry, error) { return nil, io.ErrUnexpectedEOF }
	still, decided := recheckMissing(context.Background(), list, []string{"AAAx"}, []time.Duration{time.Millisecond})
	if decided || len(still) != 0 {
		t.Fatalf("列举失败应判不可判定：still=%v decided=%v", still, decided)
	}
}

// TestAudit_TrueMissingStillReported 真删块 ⇒ 复核仍确认缺失（不得把真问题洗掉）。
func TestAudit_TrueMissingStillReported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil), Options{
		Secret:    convTestSecret,
		Algorithm: testAlgo,
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 16 << 10, Max: 24 << 10},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	payload := bytes.Repeat([]byte("audit-true-miss-"), 4000)
	if werr := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "m/x.bin", bytes.NewReader(payload), int64(len(payload)), 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	fs.mu.RLock()
	e := fs.index["m/x.bin"]
	fs.mu.RUnlock()
	if derr := fs.inner.Delete(ctx, path.Join(e.dirSeg, e.meta.Chunks[0].FileName)); derr != nil {
		t.Fatalf("删块: %v", derr)
	}
	// 夹具刚写过 ⇒ 容器在可见性宽限期内（审计会跳过）；模拟「非新容器」后再审计。
	fs.mu.Lock()
	fs.recentContainers = nil
	fs.mu.Unlock()
	rep, aerr := fs.AuditMeta(ctx)
	if aerr != nil {
		t.Fatalf("AuditMeta: %v", aerr)
	}
	if rep.MissingChunks < 1 {
		t.Fatalf("真缺失必须报出（got %d）", rep.MissingChunks)
	}
	// 读路径必须失败（缺块不可读）；OpenRead 可能延迟到 Read 才报错，故按 ReadAll 判定。
	if rc, rerr := fs.OpenRead(ctx, "m/x.bin"); rerr == nil {
		_, werr := io.ReadAll(rc)
		_ = rc.Close()
		if werr == nil {
			t.Fatal("缺块文件不应可完整读取")
		}
	}
}

// TestAudit_SkipsContainerInVisibilityWindow 新容器（宽限期内）不判缺失（与写后断言同口径）。
func TestAudit_SkipsContainerInVisibilityWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs, err := NewFS(syncpkg.NewLocalFS(t.TempDir(), nil), Options{
		Secret:    convTestSecret,
		Algorithm: testAlgo,
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 16 << 10, Max: 24 << 10},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	payload := bytes.Repeat([]byte("audit-grace-"), 4000)
	if werr := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "g/x.bin", bytes.NewReader(payload), int64(len(payload)), 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	fs.mu.RLock()
	e := fs.index["g/x.bin"]
	fs.mu.RUnlock()
	if derr := fs.inner.Delete(ctx, path.Join(e.dirSeg, e.meta.Chunks[0].FileName)); derr != nil {
		t.Fatalf("删块: %v", derr)
	}
	fs.mu.Lock()
	fs.noteRecentContainerLocked(e.dirSeg) // 标记为「本进程刚创建」
	fs.mu.Unlock()
	rep, aerr := fs.AuditMeta(ctx)
	if aerr != nil {
		t.Fatalf("AuditMeta: %v", aerr)
	}
	if rep.MissingChunks != 0 {
		t.Fatalf("宽限期内的新容器不应判缺失（got %d）", rep.MissingChunks)
	}
}
