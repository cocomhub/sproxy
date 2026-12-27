// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"context"
	"strings"
	"testing"
)

// TestListObjectsV2_ScanCapCursorProgress 锁定扫描上限（s3ListMaxScan）下的分页正确性：
// 旧实现 gather 从全量开头截断且 write 忽略 ScanCapped ⇒ 超过扫描上限的对象被静默漏掉
// （最后一页 IsTruncated=false）。修复后扫描按游标（Token）从后续键继续，逐页推进直到真正结束。
func TestListObjectsV2_ScanCapCursorProgress(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	for _, k := range []string{"k0.txt", "k1.txt", "k2.txt", "k3.txt", "k4.txt"} {
		f.writeUserFile(k, []byte("payload-"+k))
	}
	q := listObjectsQuery{MaxKeys: 2, MaxScan: 2}
	var got []string
	var tokens []string
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatalf("分页未收敛（可能游标未推进）tokens=%v", tokens)
		}
		page, err := f.svc.listObjectsPage(context.Background(), f.tenant, q)
		if err != nil {
			t.Fatalf("listObjectsPage: %v", err)
		}
		for _, e := range page.Contents {
			got = append(got, e.Key)
		}
		if !page.Truncated {
			break
		}
		if page.NextToken == "" {
			t.Fatalf("截断页缺少 NextToken: page=%+v", page)
		}
		tokens = append(tokens, page.NextToken)
		q.Token = page.NextToken
	}
	if strings.Join(got, ",") != "k0.txt,k1.txt,k2.txt,k3.txt,k4.txt" {
		t.Fatalf("跨扫描上限分页应完整覆盖全部键, got=%v tokens=%v", got, tokens)
	}
}
