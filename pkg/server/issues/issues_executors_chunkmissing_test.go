// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package issues

// issues_executors_chunkmissing_test.go 钉住 `blob_chunk_missing` 执行器契约（2026-12-06）：
// 缺卷/缺路径/未注入能力 ⇒ 返回错误（转人工，不静默成功）；注入能力 ⇒ 委派并透传参数。

import (
	"context"
	"errors"
	"testing"
)

func TestRunBlobChunkMissingRepair_Contract(t *testing.T) {
	t.Parallel()
	ex := NewIssuesExecutors(ExecutorDeps{})[KindBlobChunkMissing]
	if ex == nil {
		t.Fatal("KindBlobChunkMissing 必须注册执行器（否则永远 needs_human）")
	}
	cases := []Item{
		{Kind: KindBlobChunkMissing, Path: "a/b.bin"},          // 缺卷
		{Kind: KindBlobChunkMissing, Volume: "v"},              // 缺路径
		{Kind: KindBlobChunkMissing, Volume: "v", Path: "a/b"}, // 未注入能力
	}
	for i, it := range cases {
		if err := ex(context.Background(), it); err == nil {
			t.Fatalf("case %d 应返回错误（转人工）", i)
		}
	}
}

func TestRunBlobChunkMissingRepair_Delegates(t *testing.T) {
	t.Parallel()
	var gotVol, gotRel string
	ex := NewIssuesExecutors(ExecutorDeps{
		RepairChunkMissing: func(_ context.Context, volume, rel string) error {
			gotVol, gotRel = volume, rel
			return nil
		},
	})[KindBlobChunkMissing]
	if err := ex(context.Background(), Item{Kind: KindBlobChunkMissing, Volume: "v1", Path: "ak/user/jav/x.mp4"}); err != nil {
		t.Fatalf("应成功：%v", err)
	}
	if gotVol != "v1" || gotRel != "ak/user/jav/x.mp4" {
		t.Fatalf("参数透传错误：vol=%q rel=%q", gotVol, gotRel)
	}
	// 执行器错误必须原样上抛（由引擎退避重试/转人工）。
	boom := errors.New("boom")
	ex2 := NewIssuesExecutors(ExecutorDeps{RepairChunkMissing: func(context.Context, string, string) error { return boom }})[KindBlobChunkMissing]
	if err := ex2(context.Background(), Item{Kind: KindBlobChunkMissing, Volume: "v", Path: "p"}); !errors.Is(err, boom) {
		t.Fatalf("应透传错误，实际 %v", err)
	}
}
