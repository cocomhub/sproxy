// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/sourceview"
)

func TestShareMediaHeaders_InlineAndMediaType(t *testing.T) {
	t.Parallel()
	st := NewStore(slog.New(slog.DiscardHandler))
	link, err := st.Create(Spec{
		Filename: "VTS_01_1.VOB", TenantID: "alice", Rel: "user/VTS_01_1.VOB", Volume: "baidu", Owner: "alice", TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	svc := &Service{store: st}

	req := httptest.NewRequest(http.MethodGet, "/s/"+link.Token, nil)
	rec := httptest.NewRecorder()
	svc.streamFile(rec, req, link.Token, link, strings.NewReader("ABC"), 3)
	if rec.Code != http.StatusOK {
		t.Fatalf("streamFile 应 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "video/mpeg" {
		t.Fatalf("GET Content-Type=%q want video/mpeg", got)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "inline") {
		t.Fatalf("GET Content-Disposition=%q want inline", got)
	}

	headRec := httptest.NewRecorder()
	svc.serveShareHead(headRec, httptest.NewRequest(http.MethodHead, "/s/"+link.Token, nil),
		&sourceview.Source{Rel: "user/VTS_01_1.VOB", Size: 3}, link, time.Time{})
	if got := headRec.Header().Get("Content-Type"); got != "video/mpeg" {
		t.Fatalf("HEAD Content-Type=%q want video/mpeg", got)
	}
	if got := headRec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "inline") {
		t.Fatalf("HEAD Content-Disposition=%q want inline", got)
	}
}
