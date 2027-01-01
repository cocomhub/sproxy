// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package issues

import (
	"net/http"
	"testing"
)

// TestIssuesAPI_PaginationRejectsInvalidExplicitParams 锁定分页查询显式非法值 400：
// 旧实现把非整数/负数静默按 0（limit 0 = 全部）⇒ `?limit=abc`/`?limit=-1` 返回全量且无提示。
func TestIssuesAPI_PaginationRejectsInvalidExplicitParams(t *testing.T) {
	t.Parallel()
	a, _ := newIssuesAPIForTest(t)
	h := handlerFor(t, a, "GET", "/issues")
	for _, target := range []string{
		"/api/issues?limit=abc",
		"/api/issues?limit=-1",
		"/api/issues?limit=10&offset=abc",
		"/api/issues?offset=-2",
	} {
		rec := doReq(h, "GET", target)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d want 400 body=%s", target, rec.Code, rec.Body.String())
		}
	}
}
