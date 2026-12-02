// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context"
	"errors"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// 2026-11-17 实测缺口（数据一致性）：卷索引/meta 显示写入成功，但远端 blob **实际不存在**
// （百度 31066）⇒ 读取时才 500 ✗。`ReverifyEntry` 是该场景的**自动重试**动作：
// 仍不可见/不一致 ⇒ 返回错误 ⇒ 事项退避重试、达上限**转人工**（绝不静默）✗。

// TestReverifyEntry_InvisibleReturnsError 锁定：块不可见 ⇒ 必须报错（交给 issues 重试/转人工）。
//
// 变异：把它改成「不可见也返回 nil」⇒ 本用例红（真丢块将一直被当成成功 ✗）。
func TestReverifyEntry_InvisibleReturnsError(t *testing.T) {
	t.Parallel()
	rec := newHintVerifyRecorder(syncpkg.NewLocalFS(t.TempDir(), nil))
	rec.hideAll = true // 所有块/ meta 都不可见（模拟远端 blob 缺失）
	if err := writeOneFile(t, rec, "reverify-invisible.bin", 128<<10); err != nil {
		t.Fatalf("写入期不可见属待复核（应成功）：%v", err)
	}
	fs := rec.fs(t)
	if err := fs.ReverifyEntry(context.Background(), "reverify-invisible.bin"); err == nil {
		t.Fatal("块仍不可见 ⇒ ReverifyEntry 必须报错（否则真丢块会被静默当成成功 ✗）")
	}
}

// TestReverifyEntry_VisibleSucceeds 锁定：全部可见 ⇒ 返回 nil（事项 resolve）。
func TestReverifyEntry_VisibleSucceeds(t *testing.T) {
	t.Parallel()
	rec := newHintVerifyRecorder(syncpkg.NewLocalFS(t.TempDir(), nil))
	if err := writeOneFile(t, rec, "reverify-ok.bin", 64<<10); err != nil {
		t.Fatalf("写入：%v", err)
	}
	fs := rec.fs(t)
	if err := fs.ReverifyEntry(context.Background(), "reverify-ok.bin"); err != nil {
		t.Fatalf("全部可见应成功，got %v", err)
	}
}

// TestReverifyEntry_UnknownRelResolves 锁定**行为变更**（用户裁定 2026-12-01）：
// rel 不在卷索引（对象已删除/探针遗留）⇒ **无需复核** ⇒ resolve（返回 nil）。
//
// 旧行为（已废弃）：报错 ⇒ 已删对象的遗留事项一路重试到 needs_human
// （实测 15 条 `jav/_probe/p4096.bin`、`xbtest/xb.bin` 等，永远无解）。
func TestReverifyEntry_UnknownRelResolves(t *testing.T) {
	t.Parallel()
	rec := newHintVerifyRecorder(syncpkg.NewLocalFS(t.TempDir(), nil))
	fs, ferr := NewFS(rec, Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if ferr != nil {
		t.Fatalf("NewFS: %v", ferr)
	}
	if err := fs.ReverifyEntry(context.Background(), "no-such.bin"); err != nil {
		t.Fatalf("对象已不存在 ⇒ 应 resolve（无需复核），got %v", err)
	}
}

// TestReverifyEntry_ManyChunksUsesBatchWindow 锁定（2026-12-01 实测缺口）：
// 重校验多块对象（19–22 块）时，写入路径的 `verifyBatchTimeout = 2s` 会让**几乎每一项**
// 拿到 ctx 取消（实测 last_error：`仍有 19/19 项未通过（…(ctx 取消:etag=,size=0)…）`）
// ⇒ 事项涨到 attempts 上限转 needs_human，而**内容其实完好**。
//
// 变异：把重校验窗口改回 `verifyBatchTimeout`（2s）⇒ 20 项 × 300ms = 6s 超时 ⇒ 本用例红。
func TestReverifyEntry_ManyChunksUsesBatchWindow(t *testing.T) {
	t.Parallel()
	rec := newHintVerifyRecorder(syncpkg.NewLocalFS(t.TempDir(), nil))
	if err := writeOneFileWithChunks(t, rec, "reverify-many.bin", 20); err != nil {
		t.Fatalf("写入：%v", err)
	}
	// 写入后再打开 delay（写入路径用 2s 即时判定窗口，不参与本用例）
	rec.mu.Lock()
	rec.verifyDelay = 300 * time.Millisecond
	rec.mu.Unlock()
	fs := rec.fs(t)
	if err := fs.ReverifyEntry(context.Background(), "reverify-many.bin"); err != nil {
		t.Fatalf("多块对象重校验必须在长窗口内完成（2s 窗口会把每项判成 ctx 取消）: %v", err)
	}
}

// TestReverifyEntry_AllInvisibleReturnsSentinel 锁定（用户裁定 2026-12-01）：
// **全部**失败项都是「不可见」⇒ 返回 `syncpkg.ErrStillInvisible` 哨兵
// （调用方据此只退避重排、不计失败次数）。
//
// 依据：百度对已写入对象的可见性可能长期滞后（实测 `ls -l` 报 31066 但文件完整可读）。
func TestReverifyEntry_AllInvisibleReturnsSentinel(t *testing.T) {
	t.Parallel()
	rec := newHintVerifyRecorder(syncpkg.NewLocalFS(t.TempDir(), nil))
	rec.hideAll = true
	if err := writeOneFile(t, rec, "reverify-sentinel.bin", 128<<10); err != nil {
		t.Fatalf("写入期不可见属待复核（应成功）：%v", err)
	}
	fs := rec.fs(t)
	err := fs.ReverifyEntry(context.Background(), "reverify-sentinel.bin")
	if err == nil {
		t.Fatal("全部不可见必须报错（不得静默成功）")
	}
	if !errors.Is(err, syncpkg.ErrStillInvisible) {
		t.Fatalf("全部不可见应包装 syncpkg.ErrStillInvisible（供上层不计失败），got %v", err)
	}
}
