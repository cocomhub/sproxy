// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestService_NilSafe 锁定 nil Service 的直调入口不 panic（判据 16）。
func TestService_NilSafe(t *testing.T) {
	t.Parallel()
	var nils *Service
	nils.SetDeps(nil, nil, nil, nil, nil, nil, nil, nil, nil)

	if nils.set() != nil || nils.cachesOrNil() != nil {
		t.Fatal("nil Service 的能力访问器应返回 nil")
	}
	if _, ok := nils.usageOf(volume.Volume{}, "o"); ok {
		t.Fatal("nil Service 的 usageOf 应 ok=false")
	}
	nils.audit(context.Background(), Record{})
	if got := nils.EnclosureRefsOf("o", "x"); got != nil {
		t.Fatalf("nil Service 的 EnclosureRefsOf 应为 nil，得到 %v", got)
	}

	// handler 面：nil ⇒ 不 panic（List 回空列表，其余依实现给出明确状态）。
	if rec := httptest.NewRecorder(); true {
		nils.HandleList(rec, httptest.NewRequest(http.MethodGet, "/api/volumes/user", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("nil Service HandleList = %d, want 200（空列表）", rec.Code)
		}
	}
}

// TestService_FunctionFieldNilVsReturnValue 锁定判据 36：
// 函数字段非 nil 但返回 nil 是合法装配（旧装配路径），不得 panic。
func TestService_FunctionFieldNilVsReturnValue(t *testing.T) {
	t.Parallel()
	s := &Service{}
	s.SetDeps(nil, nil, func() *registry.Set { return nil }, nil, nil, nil, nil, nil, nil)
	if got := s.EnclosureRefsOf("o", "x"); got != nil {
		t.Fatalf("volSet 返回 nil 时应安全返回 nil，得到 %v", got)
	}
}
