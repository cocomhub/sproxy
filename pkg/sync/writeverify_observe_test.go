// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// writeverify_observe_test.go 锁定「写后校验必须报告**实际使用的判据**」（2026-12-03）。
//
// 为什么需要：判据有三档（BatchVerifier md5/block_list、Provider 分块摘要、整文件读回），
// 成功时旧实现**完全静默** ⇒ 线上无法回答「这次上传到底比了 md5 还是只比了大小」
// （历史上正是「日志说校验了、实际只比大小」的盲区）。`OnJudge` 把判据带出来供日志/断言。

import (
	"context"
	"strings"
	"testing"
)

// TestVerifyAfterWrite_ReportsJudge_BatchVerifier BatchVerifier 路径必须报告其后端理由。
func TestVerifyAfterWrite_ReportsJudge_BatchVerifier(t *testing.T) {
	t.Parallel()
	fs := &judgeBatchFS{state: VerifyOK, reason: "远端 ETag 与期望 md5 一致"}
	var judge string
	err := VerifyAfterWrite(context.Background(), fs, "a.bin", VerifyWant{
		MD5: "d41d8cd98f00b204e9800998ecf8427e", Size: 16, Mode: VerifyIfCheap,
		OnJudge: func(s string) { judge = s },
	})
	if err != nil {
		t.Fatalf("应通过：%v", err)
	}
	if !strings.Contains(judge, "md5") {
		t.Fatalf("必须报告实际判据（含后端理由，便于确认是 md5 而非 size）：got %q", judge)
	}
}

// TestVerifyAfterWrite_ReportsJudge_NotVerified 未校验也要报告（避免「静默成功」）。
func TestVerifyAfterWrite_ReportsJudge_NotVerified(t *testing.T) {
	t.Parallel()
	fs := &fakePlainFS{}
	var judge string
	err := VerifyAfterWrite(context.Background(), fs, "a.bin", VerifyWant{
		SHA256: "x", Size: 8, Mode: VerifyIfCheap,
		OnJudge: func(s string) { judge = s },
	})
	if err == nil {
		t.Fatal("无能力应返回 ErrNotVerified")
	}
	if judge == "" {
		t.Fatal("未校验也必须报告判据（否则线上无法区分「校验通过」与「没校验」）")
	}
}

// judgeBatchFS 是可指定 reason 的批量校验替身。
type judgeBatchFS struct {
	FS
	state  VerifyState
	reason string
}

func (f *judgeBatchFS) VerifyMany(_ context.Context, items []VerifyItem) []VerifyResult {
	out := make([]VerifyResult, len(items))
	for i, it := range items {
		out[i] = VerifyResult{Item: it, State: f.state, Reason: f.reason}
	}
	return out
}
