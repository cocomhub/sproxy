// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// vector_topk_test.go 锁定 `notify.ai_search.topk` 的接线（2026-12，设计 §3）。
//
// 缺陷：该配置项**全仓无读取**（`grep AISearch.TopK` = 0）⇒ 运算符改了配置恒走硬编码 10。

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestVectorTopK_ConfigDefault 锁定「配置默认值生效」。
func TestVectorTopK_ConfigDefault(t *testing.T) {
	t.Parallel()
	s := &Service{}
	s.SetVectorTopKDefault(25)
	req := httptest.NewRequest(http.MethodGet, "/api/search/semantic?q=x", nil)
	if got := s.vectorTopK(req); got != 25 {
		t.Fatalf("未带 topk 参数时应取配置默认 25，实际 %d", got)
	}
}

// TestVectorTopK_QueryOverridesConfig 锁定「请求参数优先于配置默认」。
func TestVectorTopK_QueryOverridesConfig(t *testing.T) {
	t.Parallel()
	s := &Service{}
	s.SetVectorTopKDefault(25)
	req := httptest.NewRequest(http.MethodGet, "/api/search/semantic?q=x&topk=7", nil)
	if got := s.vectorTopK(req); got != 7 {
		t.Fatalf("显式 topk=7 应覆盖配置默认 25，实际 %d", got)
	}
}

// TestVectorTopK_Clamped 锁定上限与新默认值组合：配置 50 + 请求 999 ⇒ 50。
func TestVectorTopK_Clamped(t *testing.T) {
	t.Parallel()
	s := &Service{}
	s.SetVectorTopKDefault(vectorTopKMax)
	req := httptest.NewRequest(http.MethodGet, "/api/search/semantic?q=x&topk=999", nil)
	if got := s.vectorTopK(req); got != vectorTopKMax {
		t.Fatalf("超上限应夹到 %d，实际 %d", vectorTopKMax, got)
	}
}

// TestVectorTopK_FallbackWhenUnset 锁定「未注入（零值 Service）⇒ 内置默认 10」。
func TestVectorTopK_FallbackWhenUnset(t *testing.T) {
	t.Parallel()
	s := &Service{}
	req := httptest.NewRequest(http.MethodGet, "/api/search/semantic?q=x", nil)
	if got := s.vectorTopK(req); got != vectorTopKDefault {
		t.Fatalf("未注入时应回落内置默认 %d，实际 %d", vectorTopKDefault, got)
	}
	// <=0 的注入被忽略（不把默认打成 0）。
	s.SetVectorTopKDefault(0)
	if got := s.vectorTopK(req); got != vectorTopKDefault {
		t.Fatalf("SetVectorTopKDefault(0) 应被忽略，实际 %d", got)
	}
}
