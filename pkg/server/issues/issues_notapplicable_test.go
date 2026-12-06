// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package issues

// issues_notapplicable_test.go 钉住「不适用自动处理 ⇒ 立即转人工，不消耗重试额度」（2026-12-06）：
// 例：卷未启用 erasure 时 `blob_chunk_missing` 的 parity 自愈不可用，继续重试只会重复同一结论。

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestRunDue_NotApplicableMarksNeedsHumanWithoutAttempts(t *testing.T) {
	t.Parallel()
	m := New(Options{})
	it := m.Report(Item{Kind: KindBlobChunkMissing, Volume: "v1", Path: "a/x.bin", Detail: "缺 1 块", Retryable: true})
	if it.Status != StatusOpen {
		t.Fatalf("前置：retryable 事项应为 open，实际 %s", it.Status)
	}
	exec := map[Kind]RetryFunc{
		KindBlobChunkMissing: func(context.Context, Item) error {
			return fmt.Errorf("%w: 卷未启用 erasure", ErrNotApplicable)
		},
	}
	res := m.RunDue(context.Background(), time.Now().Add(time.Hour), exec)
	if res.Ran != 1 {
		t.Fatalf("应执行 1 次，实际 %+v", res)
	}
	if res.Failed != 0 {
		t.Fatalf("不适用**不算失败**（否则 attempts 虚高/日志噪声）：%+v", res)
	}
	got, ok := m.Get(it.ID)
	if !ok {
		t.Fatal("事项应仍存在")
	}
	if got.Status != StatusNeedsHuman {
		t.Fatalf("应转 needs_human，实际 %s", got.Status)
	}
	if got.Attempts != 0 {
		t.Fatalf("不得消耗重试额度，attempts=%d", got.Attempts)
	}
	if got.LastError == "" || !contains(got.LastError, "erasure") {
		t.Fatalf("转人工原因应写进 last_error（供运维看），实际 %q", got.LastError)
	}
	// 再跑一次：needs_human 事项不再被调度（不重复执行）。
	res2 := m.RunDue(context.Background(), time.Now().Add(2*time.Hour), exec)
	if res2.Ran != 0 {
		t.Fatalf("needs_human 事项不应再自动执行，实际 %+v", res2)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
