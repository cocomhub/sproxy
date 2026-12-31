// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/sourceview"
)

// TestAccess_OpenFailureDoesNotConsumeQuota 锁定源文件打开失败（500）不得消耗
// max_downloads/one_time 额度：旧实现先 consumeAccess 再 OpenRead/OpenRangeRead ⇒
// 一次瞬时打开失败就烧掉一次性链接/额度，后续重试直接 409「已被消费」。
func TestAccess_OpenFailureDoesNotConsumeQuota(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rangeH string
	}{
		{"full", ""},
		{"single-range", "bytes=0-2"},
		{"multi-range", "bytes=0-1,3-4"},
	} {
		st := NewStore(slog.New(slog.DiscardHandler))
		link, err := st.Create(Spec{
			Filename: "f.txt", TenantID: "alice", Rel: "user/f.txt", Volume: "v", Owner: "alice",
			TTL: time.Hour, MaxDownloads: 1,
		})
		if err != nil {
			t.Fatalf("%s: Create: %v", tc.name, err)
		}
		svc := &Service{
			store: st,
			resolveOwnerSource: func(context.Context, string, string, string) (*sourceview.Source, bool) {
				// 源可解析（Size 已知），但 OpenRead 必失败（FS/Local 均空）。
				return &sourceview.Source{Volume: "v", Rel: "user/f.txt", Size: 5}, true
			},
		}
		access := func() int {
			req := httptest.NewRequest(http.MethodGet, "/s/"+link.Token, nil)
			if tc.rangeH != "" {
				req.Header.Set("Range", tc.rangeH)
			}
			req.SetPathValue("token", link.Token)
			rec := httptest.NewRecorder()
			svc.HandleAccess(rec, req)
			return rec.Code
		}
		if code := access(); code != http.StatusInternalServerError {
			t.Fatalf("%s: 第一次打开失败应 500, got %d", tc.name, code)
		}
		if code := access(); code != http.StatusInternalServerError {
			t.Fatalf("%s: 500 不得消费额度（重试仍应 500）; got %d（旧实现已烧额度 → 409）", tc.name, code)
		}
	}
}
