// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package issues

// issues_paging_test.go 锁定 `GET /api/issues` 的**服务端**文本搜索与分页。
//
// 背景（2026-12-05）：`limit` 是必需能力而非可选装饰 —— 事项可能上千条，一次性返回全部会让
// 响应与本端渲染都失去上界。此前的 UI 里写着 `?limit=100` 但服务端**忽略**该参数
// （读代码的人以为被截断，实际全量返回），属于「看起来有、实际没有」的能力。
//
// 正确契约（与 `/api/cloud/tasks?q=` 同构）：
//   - `q=` 在**全量**上过滤（id/卷/路径/kind/status/detail/last_error，大小写不敏感）；
//   - 过滤**之后**再按 `offset`/`limit` 分页；
//   - `total` = 匹配总数（不受分页影响），`has_more` 供分页 UI 判断；
//   - `limit<=0` ⇒ 全部（向后兼容）。

import (
	"encoding/json"
	"testing"
)

// newIssuesAPIWithMany 造 n 条事项（volume=demo，路径 p/<i>）。
func newIssuesAPIWithMany(t *testing.T, n int) *API {
	t.Helper()
	c := NewIssueCenter(t.TempDir() + "/issues.json")
	for i := 0; i < n; i++ {
		c.ReportStorageIssue("demo", string(KindBlobChunkMissing),
			"p/"+itoa3(i)+".bin", "缺失分块样例", false)
	}
	return NewIssuesAPI(c)
}

func itoa3(n int) string {
	s := ""
	for _, d := range []int{100, 10, 1} {
		s += string(rune('0' + (n/d)%10))
	}
	return s
}

func TestIssuesAPI_PaginationAndQuery(t *testing.T) {
	t.Parallel()
	const n = 240
	a := newIssuesAPIWithMany(t, n)
	h := handlerFor(t, a, "GET", "/issues")

	decode := func(target string) issuesListView {
		t.Helper()
		rec := doReq(h, "GET", target)
		if rec.Code != 200 {
			t.Fatalf("%s 状态码 = %d", target, rec.Code)
		}
		var v issuesListView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatalf("%s 解析: %v", target, err)
		}
		return v
	}

	// 1) 不带分页参数 ⇒ 全量（向后兼容），total 与条数一致。
	all := decode("/api/issues")
	if all.Total != n || len(all.Items) != n || all.HasMore {
		t.Fatalf("全量：total=%d items=%d has_more=%v，期望 %d/%d/false",
			all.Total, len(all.Items), all.HasMore, n, n)
	}

	// 2) limit 生效：total 仍是匹配总数，items 只有一页，has_more=true。
	p1 := decode("/api/issues?limit=100")
	if p1.Total != n || len(p1.Items) != 100 || !p1.HasMore {
		t.Fatalf("首页：total=%d items=%d has_more=%v，期望 %d/100/true",
			p1.Total, len(p1.Items), p1.HasMore, n)
	}
	if p1.Offset != 0 || p1.Limit != 100 {
		t.Fatalf("回显分页参数不符：offset=%d limit=%d", p1.Offset, p1.Limit)
	}

	// 3) 第二页接上第一页（无重叠、无遗漏）。
	p2 := decode("/api/issues?offset=100&limit=100")
	if p2.Total != n || len(p2.Items) != 100 {
		t.Fatalf("第二页：total=%d items=%d", p2.Total, len(p2.Items))
	}
	if p2.Items[0].ID == p1.Items[0].ID {
		t.Fatalf("第二页首条与第一页首条相同（offset 未生效）：%s", p2.Items[0].ID)
	}

	// 4) 末页：不足一页且 has_more=false。
	p3 := decode("/api/issues?offset=200&limit=100")
	if len(p3.Items) != n-200 || p3.HasMore {
		t.Fatalf("末页：items=%d has_more=%v，期望 %d/false", len(p3.Items), p3.HasMore, n-200)
	}

	// 5) offset 越界 ⇒ 空数组（不是 null、不是报错）。
	over := decode("/api/issues?offset=10000&limit=10")
	if over.Total != n || len(over.Items) != 0 || over.HasMore {
		t.Fatalf("越界：total=%d items=%d has_more=%v", over.Total, len(over.Items), over.HasMore)
	}

	// 6) q 在**全量**上过滤（不是只在当前页内），且与分页组合。
	hit := decode("/api/issues?q=p/123")
	if hit.Total != 1 || len(hit.Items) != 1 {
		t.Fatalf("q=p/123 应命中 1 条，实际 total=%d items=%d", hit.Total, len(hit.Items))
	}
	// 关键词命中**最后一页**的条目也必须能搜到（分页不参与过滤）。
	last := decode("/api/issues?q=p/239")
	if last.Total != 1 || len(last.Items) != 1 || last.Items[0].Path != "p/239.bin" {
		t.Fatalf("q=p/239 应命中末条，实际 %+v", last.Items)
	}
	// 大小写不敏感 + 命中错误/说明文本。
	up := decode("/api/issues?q=缺失分块")
	if up.Total != n {
		t.Fatalf("q=缺失分块 应命中 %d 条（命中 detail），实际 %d", n, up.Total)
	}
	miss := decode("/api/issues?q=no-such-thing")
	if miss.Total != 0 || len(miss.Items) != 0 {
		t.Fatalf("无命中：total=%d items=%d", miss.Total, len(miss.Items))
	}

	// 7) limit 上界（防单次响应无界增长）。
	huge := decode("/api/issues?limit=100000")
	if huge.Limit != 1000 {
		t.Fatalf("limit 上界应为 1000，实际 %d", huge.Limit)
	}
}

// TestIssuesAPI_QueryWithStatusFilter 搜索与状态过滤**同时**生效（过滤是合取，不是覆盖）。
func TestIssuesAPI_QueryWithStatusFilter(t *testing.T) {
	t.Parallel()
	a, _ := newIssuesAPIForTest(t)
	h := handlerFor(t, a, "GET", "/issues")

	rec := doReq(h, "GET", "/api/issues?q=OypE&status=needs_human")
	var v issuesListView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("解析: %v", err)
	}
	// 夹具里两条都在 OypE/ 下，但只有一条是 needs_human。
	if v.Total != 1 || len(v.Items) != 1 || v.Items[0].Status != StatusNeedsHuman {
		t.Fatalf("q+status 组合不符：total=%d items=%+v", v.Total, v.Items)
	}
}
