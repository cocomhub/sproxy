// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// ai_topk_wiring_test.go 锁定 `notify.ai_search.topk` 在**装配层**的接线（2026-12，设计 §3）。
//
// 缺陷：配置项全仓无读取（`grep AISearch.TopK` = 0）⇒ 改了配置恒走硬编码 10。
// `pkg/files` 的单测只覆盖 `SetVectorTopKDefault` 本身，**发现不了**「装配层根本没调用」
// —— 这正是本用例存在的理由（接线类缺陷必须在装配边界上也钉一条）。

import (
	"testing"
)

// TestAISearchTopK_HandlerSetterReachesService 锁定 Handlers 的注入真的落到 files.Service。
func TestAISearchTopK_HandlerSetterReachesService(t *testing.T) {
	t.Parallel()
	_, _, h := newTestServerWithAllRoutesAndHandlers(t, nil)
	svc := h.fileService()
	if svc == nil {
		t.Fatal("fileService 未装配")
	}
	h.SetVectorTopKDefault(33)
	if got := svc.VectorTopKDefault(); got != 33 {
		t.Fatalf("SetVectorTopKDefault(33) 未落到 Service（实际 %d）", got)
	}
	// <=0 必须被忽略（不把默认打成 0）。
	h.SetVectorTopKDefault(0)
	if got := svc.VectorTopKDefault(); got != 33 {
		t.Fatalf("SetVectorTopKDefault(0) 应被忽略（实际 %d）", got)
	}
}
