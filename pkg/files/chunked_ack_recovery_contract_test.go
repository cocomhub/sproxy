// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// chunked_ack_recovery_contract_test.go 补 #1377 的**崩溃恢复契约**验证。
//
// #1377 让「按块 ack 不再整份重写 session.json」（消除平方级写放大），其安全前提是：
// **每块的持久事实 = 独立 sidecar**，恢复时 `loadChunkChecksumSidecars` 优先采信 sidecar。
//
// 该 PR 的用例钉住了"不重写"（性能侧），但**没有**在"session.json 落后"的真实形态下验证
// 恢复仍然正确 —— 而这正是该优化的**充分性**条件。本用例补：
//
//	MarkChunkReceived N 块（session.json 保持初始状态）→ 模拟重启（重新 Load）→
//	断言这 N 块仍被判为已接收（否则客户端要白传一遍）。

import (
	"strings"
	"testing"
	"time"
)

// TestUploadStore_AckSurvivesRestartWithStaleSessionJSON 锁「ack 后重启仍记得已收的块」。
func TestUploadStore_AckSurvivesRestartWithStaleSessionJSON(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const uploadID, chunks = "ack-restart", 8
	sum := strings.Repeat("c", 64)

	us := MustNewUploadStore(dir, time.Hour, nil)
	if _, err := us.CreateSession(uploadID, "restart.bin", int64(chunks)*1024, 1024, chunks, strings.Repeat("a", 64), 0); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// ack 全部块：session.json **不会**被更新（#1377），持久事实只在 sidecar。
	for i := 0; i < chunks; i++ {
		if err := us.MarkChunkReceived(uploadID, i, sum); err != nil {
			t.Fatalf("MarkChunkReceived(%d): %v", i, err)
		}
	}
	us.Stop() // 模拟进程退出（不 flush session.json）

	// 重新加载（模拟重启后的恢复路径）。
	us2 := MustNewUploadStore(dir, time.Hour, nil)
	defer us2.Stop()
	s := us2.GetSession(uploadID)
	if s == nil {
		t.Fatalf("重启后会话丢失: %s", uploadID)
	}
	if missing := MissingChunks(s); len(missing) != 0 {
		t.Fatalf("重启后仍有 %d 块被判缺失（%v）⇒ sidecar 未被采信，客户端要白传", len(missing), missing)
	}
	for i := 0; i < chunks; i++ {
		if s.ChunkChecksums[i] != sum {
			t.Fatalf("重启后第 %d 块校验值丢失（%q）⇒ 恢复契约被打破", i, s.ChunkChecksums[i])
		}
	}
}

// TestUploadStore_ClearThenRestartDoesNotResurrectBlocks 锁「清位后重启不会复活坏块」。
//
// 这是 #1377 的另一半：只清 session.json 的位而不删 sidecar，恢复时 sidecar 会把块重新标为
// 已接收 ⇒ 客户端不再重传坏块（静默损坏）。本用例从**重启视角**验证 sidecar 确实被删。
func TestUploadStore_ClearThenRestartDoesNotResurrectBlocks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const uploadID, chunks = "ack-clear-restart", 4
	sum := strings.Repeat("d", 64)

	us := MustNewUploadStore(dir, time.Hour, nil)
	if _, err := us.CreateSession(uploadID, "clear.bin", int64(chunks)*1024, 1024, chunks, strings.Repeat("a", 64), 0); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	for i := 0; i < chunks; i++ {
		if err := us.MarkChunkReceived(uploadID, i, sum); err != nil {
			t.Fatalf("MarkChunkReceived(%d): %v", i, err)
		}
	}
	// 清掉第 1、2 块（模拟全文件校验失败后要求重传）。
	if err := us.ClearChunksReceived(uploadID, []int{1, 2}); err != nil {
		t.Fatalf("ClearChunksReceived: %v", err)
	}
	// sidecar 是否真被删由下面的**重启断言**验证（行为即契约，不重复实现路径构建）。
	us.Stop()

	us2 := MustNewUploadStore(dir, time.Hour, nil)
	defer us2.Stop()
	s := us2.GetSession(uploadID)
	if s == nil {
		t.Fatalf("重启后会话丢失: %s", uploadID)
	}
	missing := MissingChunks(s)
	if len(missing) != 2 || missing[0] != 1 || missing[1] != 2 {
		t.Fatalf("重启后应恰有 1、2 块待重传，got %v ⇒ 清位未真正生效（sidecar 复活坏块）", missing)
	}
	if s.ChunkChecksums[0] != sum || s.ChunkChecksums[3] != sum {
		t.Fatalf("未清的块不应受影响：%v", s.ChunkChecksums)
	}
}
