// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// superseded_meta_test.go 钉住「同 rel 多 meta 的可审计收敛」（2026-12-05）。
//
// 背景：覆盖写的旧 meta 若物理删除失败，重启后会与存活 meta 同 rel 碰撞（加载期按 BaseVersion
// 保留新者），旧 blob 仍占空间并每次重启告警。收敛要求：
//   - **先复核再删**（保留者必须在盘；同版本必须内容相同）；
//   - 单条失败不中止（可重跑续跑，幂等：已删视为完成）；
//   - 同版本但**内容不同** ⇒ 真冲突，绝不删，登记事项交人工。

import (
	"context"
	"testing"
)

// TestCleanupSupersededMetas_RemovesLowerVersionLoser 低版本落选 ⇒ 删除（保留者不动）。
func TestCleanupSupersededMetas_RemovesLowerVersionLoser(t *testing.T) {
	t.Parallel()
	inner := newSupersededTestInner(t)
	fs := inner.fs
	fs.opts.VolumeName = "v1"
	keep := inner.putMeta(t, "keep.blob", 5, "keep")
	loser := inner.putMeta(t, "loser.blob", 3, "loser")
	fs.supersededMetaGroups = []supersededMetaGroup{{
		Rel: "a/b.bin", Container: "ctr", KeepName: keep, LoserName: loser, KeepVer: 5, LoserVer: 3,
	}}

	rep, err := fs.CleanupSupersededMetas(context.Background(), false)
	if err != nil {
		t.Fatalf("CleanupSupersededMetas: %v", err)
	}
	if rep.Removed != 1 || rep.Failed != 0 || rep.Skipped != 0 {
		t.Fatalf("应删除 1 条：%+v", rep)
	}
	if inner.exists(loser) {
		t.Fatal("落选 meta 应已删除")
	}
	if !inner.exists(keep) {
		t.Fatal("保留 meta 绝不能被删")
	}
}

// TestCleanupSupersededMetas_SameVersionDifferentContentSkips 同版本不同内容 ⇒ 跳过 + 事项。
func TestCleanupSupersededMetas_SameVersionDifferentContentSkips(t *testing.T) {
	t.Parallel()
	rep := &recordingReporter{}
	inner := newSupersededTestInner(t)
	fs := inner.fs
	fs.opts.VolumeName = "v1"
	fs.opts.IssueReporter = rep
	keep := inner.putMeta(t, "keep.blob", 7, "A")
	loser := inner.putMeta(t, "loser.blob", 7, "B")
	fs.supersededMetaGroups = []supersededMetaGroup{{
		Rel: "a/b.bin", Container: "ctr", KeepName: keep, LoserName: loser, KeepVer: 7, LoserVer: 7,
	}}

	res, err := fs.CleanupSupersededMetas(context.Background(), false)
	if err != nil {
		t.Fatalf("CleanupSupersededMetas: %v", err)
	}
	if res.Skipped != 1 || res.Removed != 0 {
		t.Fatalf("同版本不同内容必须跳过（真冲突）：%+v", res)
	}
	if !inner.exists(loser) {
		t.Fatal("真冲突不得删除落选 meta")
	}
	got := rep.snapshot()
	if len(got) != 1 || got[0].kind != "meta_superseded_conflict" {
		t.Fatalf("必须登记冲突事项交人工：%+v", got)
	}
}

// TestCleanupSupersededMetas_KeepMissingFailsClosed 保留者不可见 ⇒ 不删（fail-closed）。
func TestCleanupSupersededMetas_KeepMissingFailsClosed(t *testing.T) {
	t.Parallel()
	inner := newSupersededTestInner(t)
	fs := inner.fs
	fs.opts.VolumeName = "v1"
	loser := inner.putMeta(t, "loser.blob", 3, "loser")
	fs.supersededMetaGroups = []supersededMetaGroup{{
		Rel: "a/b.bin", Container: "ctr", KeepName: "missing.blob", LoserName: loser, KeepVer: 5, LoserVer: 3,
	}}

	res, err := fs.CleanupSupersededMetas(context.Background(), false)
	if err != nil {
		t.Fatalf("CleanupSupersededMetas: %v", err)
	}
	if res.Failed != 1 || res.Removed != 0 {
		t.Fatalf("保留者不在盘 ⇒ 必须失败而非删除：%+v", res)
	}
	if !inner.exists(loser) {
		t.Fatal("保留者不可见时绝不能再删落选者（可能删掉唯一副本）")
	}
}

// TestCleanupSupersededMetas_DryRunNoDelete dry-run 只报告。
func TestCleanupSupersededMetas_DryRunNoDelete(t *testing.T) {
	t.Parallel()
	inner := newSupersededTestInner(t)
	fs := inner.fs
	fs.opts.VolumeName = "v1"
	keep := inner.putMeta(t, "keep.blob", 5, "keep")
	loser := inner.putMeta(t, "loser.blob", 3, "loser")
	fs.supersededMetaGroups = []supersededMetaGroup{{
		Rel: "a/b.bin", Container: "ctr", KeepName: keep, LoserName: loser, KeepVer: 5, LoserVer: 3,
	}}
	res, err := fs.CleanupSupersededMetas(context.Background(), true)
	if err != nil || res.Removed != 1 || !res.DryRun {
		t.Fatalf("dry-run 应报告 1 条且不删：%+v err=%v", res, err)
	}
	if !inner.exists(loser) {
		t.Fatal("dry-run 不得删除")
	}
}

// TestCleanupSupersededMetas_Idempotent 重复执行安全（已删的视为完成）。
func TestCleanupSupersededMetas_Idempotent(t *testing.T) {
	t.Parallel()
	inner := newSupersededTestInner(t)
	fs := inner.fs
	fs.opts.VolumeName = "v1"
	keep := inner.putMeta(t, "keep.blob", 5, "keep")
	loser := inner.putMeta(t, "loser.blob", 3, "loser")
	fs.supersededMetaGroups = []supersededMetaGroup{{
		Rel: "a/b.bin", Container: "ctr", KeepName: keep, LoserName: loser, KeepVer: 5, LoserVer: 3,
	}}
	if _, err := fs.CleanupSupersededMetas(context.Background(), false); err != nil {
		t.Fatalf("首次：%v", err)
	}
	res, err := fs.CleanupSupersededMetas(context.Background(), false)
	if err != nil {
		t.Fatalf("重跑：%v", err)
	}
	if res.Removed != 0 || res.Failed != 0 {
		t.Fatalf("重跑应为幂等（已删视为完成）：%+v", res)
	}
}
