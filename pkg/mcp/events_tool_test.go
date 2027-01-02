// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/client"
)

func newEventsTools(t *testing.T, stream func(w http.ResponseWriter, r *http.Request)) *fileTools {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/events", stream)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	fc := client.NewFileClient(ts.URL, client.WithAccessKey("ak-test", "sk-test"), client.WithAccessKeyID("sk-1"))
	return &fileTools{fc: fc}
}

func TestFileTools_EventsWatchCollectsUntilMax(t *testing.T) {
	t.Parallel()
	var gotOwner, gotLast string
	tools := newEventsTools(t, func(w http.ResponseWriter, r *http.Request) {
		gotOwner = r.URL.Query().Get("owner")
		gotLast = r.Header.Get("Last-Event-ID")
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		for i := 1; i <= 2; i++ {
			fmt.Fprintf(w, "id: %d\ndata: {\"cursor\":%d,\"action\":\"upload\",\"owner\":\"alice\",\"rel\":\"user/a%d.txt\"}\n\n", i, i, i)
			fl.Flush()
		}
		<-r.Context().Done()
	})
	out, err := tools.eventsWatch(t.Context(), json.RawMessage(`{"owner":"alice","last_event_id":5,"timeout_ms":500,"max_events":2}`))
	if err != nil {
		t.Fatalf("eventsWatch: %v", err)
	}
	var events []client.FileEvent
	if err := json.Unmarshal([]byte(out), &events); err != nil {
		t.Fatalf("输出 JSON 错误: %v\n%s", err, out)
	}
	if len(events) != 2 || events[0].Rel != "user/a1.txt" || events[1].Cursor != 2 {
		t.Fatalf("事件解析错误: %+v", events)
	}
	if gotOwner != "alice" || gotLast != "5" {
		t.Fatalf("owner=%q last=%q", gotOwner, gotLast)
	}
}

func TestFileTools_EventsWatchTimeoutReturnsCollected(t *testing.T) {
	t.Parallel()
	tools := newEventsTools(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		fmt.Fprintf(w, "id: 1\ndata: {\"cursor\":1,\"action\":\"upload\",\"owner\":\"alice\",\"rel\":\"user/a.txt\"}\n\n")
		fl.Flush()
		<-r.Context().Done()
	})
	out, err := tools.eventsWatch(t.Context(), json.RawMessage(`{"timeout_ms":50}`))
	if err != nil {
		t.Fatalf("eventsWatch timeout: %v", err)
	}
	if !strings.Contains(out, "user/a.txt") {
		t.Fatalf("超时应返回已收集事件: %s", out)
	}
}

func TestFileTools_EventsWatchValidation(t *testing.T) {
	t.Parallel()
	tools := newEventsTools(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusInternalServerError) })
	if _, err := tools.eventsWatch(t.Context(), json.RawMessage(`{"timeout_ms":-1}`)); err == nil {
		t.Fatal("负 timeout_ms 必须拒绝")
	}
	if _, err := tools.eventsWatch(t.Context(), json.RawMessage(`{"timeout_ms":30001}`)); err == nil {
		t.Fatal("超上限 timeout_ms 必须拒绝")
	}
	if _, err := tools.eventsWatch(t.Context(), json.RawMessage(`{"max_events":-1}`)); err == nil {
		t.Fatal("负 max_events 必须拒绝")
	}
	if _, err := (&fileTools{}).eventsWatch(t.Context(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("未装配 FileClient 必须报错")
	}
}
