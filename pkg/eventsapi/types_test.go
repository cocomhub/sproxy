// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package eventsapi_test

import (
	"encoding/json"
	"testing"

	"github.com/cocomhub/sproxy/pkg/eventsapi"
)

// TestWireShape 钉住事件条目形状：`cursor` 必须**总是**出现（增量消费的锚点），
// `size` 为 omitempty。
func TestWireShape(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(eventsapi.FileEvent{Cursor: 7, Action: "write", Owner: "o", Rel: "a.txt"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"cursor":7,"action":"write","owner":"o","rel":"a.txt"}`
	if string(b) != want {
		t.Fatalf("FileEvent 线上形状漂移：\n got=%s\nwant=%s", b, want)
	}
	// 零值 cursor 也必须出现（= 从头消费），不得 omitempty。
	b2, _ := json.Marshal(eventsapi.FileEvent{})
	if string(b2) != `{"cursor":0,"action":"","owner":"","rel":""}` {
		t.Fatalf("游标零值形状 = %s（cursor 不得 omitempty）", b2)
	}
}
