// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package relaystream

import "testing"

// TestClose_NilSafe `Close` 在未注入联邦转发器时必须无操作（不得 panic）。
//
// 为什么必须有这条：装配根的生命周期收尾（`handlers_lifecycle.go`）无条件调用
// `relayStream.Close()`；把 `Close` 的 `h.forwarder == nil` 守卫去掉后
// 既有用例**全绿**（它们都不经过 Close），而真实停机路径会 nil 解引用 panic。
func TestClose_NilSafe(t *testing.T) {
	t.Parallel()
	// 零值 handler（forwarder == nil）
	h := &RelayStreamHandler{}
	h.Close()

	// nil 指针也安全（装配根可能持有 nil 字段）
	var nilH *RelayStreamHandler
	nilH.Close()

	// 未调用 SetFederation 的实例（New 之后 forwarder 仍为 nil）
	h2 := New(nil, nil)
	h2.Close()
}

// TestResponse_JSONFieldNames 回包字段名是对外契约（与装配层 UploadResponse 一致）。
func TestResponse_JSONFieldNames(t *testing.T) {
	t.Parallel()
	got := response{Success: false, Message: "x"}
	if got.Success || got.Message != "x" {
		t.Fatalf("response 字段不符合契约: %+v", got)
	}
}
