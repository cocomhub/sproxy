// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chunkrepair

// chunk_repair_resolve_test.go 钉住「修复成功后自动闭环事项」（2026-12-06）：
// 修复与事项长期脱节 ⇒ 清单永不收敛，运维还得逐条 issues-resolve。

import (
	"context"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// newIssueCenterForTest 构造仅含 Manager 的事项中枢（无持久化）。
func newIssueCenterForTest(t *testing.T) *issues.Center {
	t.Helper()
	return issues.NewIssueCenter("") // 空路径 = 纯内存（仅测试）
}

func TestResolveChunkMissingIssue_Success(t *testing.T) {
	t.Parallel()
	c := newIssueCenterForTest(t)
	// 先登记一条缺块事项（与 domain 上报路径同形态）。
	c.ReportStorageIssue("v1", string(issues.KindBlobChunkMissing), "a/x.bin", "缺 1 块", false)
	h := &Service{issueCenter: c}

	h.ResolveChunkMissingIssue(context.Background(), "v1", "a/x.bin",
		registry.ChunkRepairReport{Repaired: []int{3}})

	got, ok := c.Manager().Get(issues.ItemID(issues.KindBlobChunkMissing, "v1", "a/x.bin"))
	if !ok {
		t.Fatal("事项应仍存在（resolved 不是删除）")
	}
	if got.Status != issues.StatusResolved {
		t.Fatalf("修复成功后应 resolved，实际 %s", got.Status)
	}
}

func TestResolveChunkMissingIssue_NotResolvedCases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rep  registry.ChunkRepairReport
	}{
		{"dry-run 不闭环", registry.ChunkRepairReport{Repaired: []int{1}, DryRun: true}},
		{"未修任何块不闭环", registry.ChunkRepairReport{}},
		{"仍有残留不闭环", registry.ChunkRepairReport{Repaired: []int{1}, StillMissing: []int{2}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newIssueCenterForTest(t)
			c.ReportStorageIssue("v1", string(issues.KindBlobChunkMissing), "a/x.bin", "缺 1 块", false)
			h := &Service{issueCenter: c}
			h.ResolveChunkMissingIssue(context.Background(), "v1", "a/x.bin", tc.rep)
			got, _ := c.Manager().Get(issues.ItemID(issues.KindBlobChunkMissing, "v1", "a/x.bin"))
			if got.Status == issues.StatusResolved {
				t.Fatalf("%s 时不得闭环（清单必须反映真实状态）", tc.name)
			}
		})
	}
}
