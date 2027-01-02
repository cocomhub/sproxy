// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncview

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/sync"
)

// TestConflictHandlers_ScopedByOwner 锁定同步冲突索引的租户隔离：
// List 只返回请求者 owner 的冲突；Get/Resolve 跨 owner 的 id 必须 404（不得泄露内容，
// 也不得替他人把冲突标 resolved）。
func TestConflictHandlers_ScopedByOwner(t *testing.T) {
	t.Parallel()
	idx := newConflictIndex(t)
	aliceID := idx.Record(sync.ConflictRecord{
		Owner: "alice", Path: "a.txt", Ours: []string{"alice-ours"}, Theirs: []string{"alice-theirs"},
		Timestamp: 100,
	})
	bobID := idx.Record(sync.ConflictRecord{
		Owner: "bob", Path: "b.txt", Ours: []string{"bob-ours"}, Theirs: []string{"bob-theirs"},
		Timestamp: 200,
	})
	s := &Service{}
	s.SetDeps(nil, idx, nil, nil, nil, nil, nil, nil)

	// 列表：alice 只看到自己的 1 条（旧实现 List 忽略 owner 返回 2 条）。
	r := req(http.MethodGet, "/api/sync/conflicts", "alice")
	rec := httptest.NewRecorder()
	s.HandleListConflicts(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"path":"a.txt"`) || strings.Contains(body, `"path":"b.txt"`) {
		t.Fatalf("alice 冲突列表应按 owner 隔离，得到 %s", body)
	}

	// 详情：alice 读 bob 的冲突必须 404（旧实现 200 泄露）。
	r = req(http.MethodGet, "/api/sync/conflicts/"+bobID, "alice")
	r.SetPathValue("id", bobID)
	rec = httptest.NewRecorder()
	s.HandleGetConflict(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("跨 owner Get 应 404，得到 %d body=%s", rec.Code, rec.Body.String())
	}

	// 解决：alice 解决 bob 的冲突必须 404，且 bob 的冲突仍保持未解决（列表仍有 1 条）。
	r = httptest.NewRequest(http.MethodPost, "/api/sync/conflicts/"+bobID+"/resolve",
		strings.NewReader(`{"choice":"ours"}`))
	r = r.WithContext(req(http.MethodPost, "/", "alice").Context())
	r.SetPathValue("id", bobID)
	rec = httptest.NewRecorder()
	s.HandleResolveConflict(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("跨 owner Resolve 应 404，得到 %d body=%s", rec.Code, rec.Body.String())
	}
	if got := len(idx.List("bob")); got != 1 {
		t.Fatalf("bob 的冲突不得被他人解决，剩余 %d 条", got)
	}
	if _, ok := idx.Get(aliceID); !ok {
		t.Fatal("alice 的冲突不应消失")
	}
}
