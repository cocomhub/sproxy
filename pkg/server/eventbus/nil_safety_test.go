// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package eventbus

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestHandleEvents_NilServiceNoPanic nil Service 的 HTTP 端点不得解引用 panic（明确 503）。
func TestHandleEvents_NilServiceNoPanic(t *testing.T) {
	t.Parallel()
	var svc *Service
	rec := httptest.NewRecorder()
	svc.HandleEvents(rec, httptest.NewRequest(http.MethodGet, "/api/events", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil Service HandleEvents = %d, want 503", rec.Code)
	}
}

// TestEventBus_NilReceiverSafe nil EventBus 的公开方法不得 panic（返回安全零值）。
func TestEventBus_NilReceiverSafe(t *testing.T) {
	t.Parallel()
	var b *EventBus
	b.OnFileEvent("upload", "alice", "a.txt", 1)
	ch, cursor, cancel := b.Subscribe("alice")
	if ch != nil || cursor != 0 || cancel == nil {
		t.Fatalf("nil Subscribe 应安全返回空: ch=%v cursor=%d cancel=%v", ch, cursor, cancel == nil)
	}
	cancel()
	if evs, c, ok := b.Replay("alice", 0); evs != nil || c != 0 || ok {
		t.Fatalf("nil Replay 应安全返回: evs=%v cursor=%d ok=%v", evs, c, ok)
	}
	if got := b.DrainFileEvents(); got != nil {
		t.Fatalf("nil DrainFileEvents = %v, want nil", got)
	}
}
