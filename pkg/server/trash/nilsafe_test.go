// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trash

import (
	"net/http/httptest"
	"testing"
)

// TestDeps_NilSafe 全部 Deps 为 nil 时访问器与 handler 不得 panic。
//
// 为什么必须有（2026-12-05 补覆盖时发现）：本包搬迁时写了访问器但**调用点未用**。
func TestDeps_NilSafe(t *testing.T) {
	t.Parallel()
	s := New(Deps{})
	if s.files() != nil {
		t.Fatal("nil Files 应返回 nil")
	}
	if got := s.owner(httptest.NewRequest("GET", "/api/trash", nil)); got != "" {
		t.Fatalf("nil Owner 应返回空串，got %q", got)
	}
	for _, h := range []func(){
		func() { s.ListHandler(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/trash", nil)) },
		func() {
			s.RestoreHandler(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/trash/restore?file=x", nil))
		},
		func() {
			s.PurgeHandler(httptest.NewRecorder(), httptest.NewRequest("DELETE", "/api/trash?file=x", nil))
		},
		func() { s.EmptyHandler(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/trash/empty", nil)) },
	} {
		h()
	}
}
