// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uiprefs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
)

// TestHTTP_StrictBody 页面配置写入请求体必须严格解析：尾随 JSON/垃圾 ⇒ 400 且不落盘。
func TestHTTP_StrictBody(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, body string }{
		{"trailing_json", `{"delete":{"default_mode":"hard"}}{"delete":{"default_mode":"soft"}}`},
		{"trailing_garbage", `{"delete":{"default_mode":"hard"}}garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			svc, _ := newServiceFixture(t)
			rr := doReq(t, svc.HandleUpdateUIPrefs, http.MethodPut, c.body)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400 body=%s", c.name, rr.Code, rr.Body.String())
			}
			got := svc.storeFor().Load("alice")
			if got.Delete.DefaultMode == UIDeleteModeHard {
				t.Fatalf("%s：非法请求体不得落盘", c.name)
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		svc, _ := newServiceFixture(t)
		req := httptest.NewRequestWithContext(
			authn.WithActor(context.Background(), "alice"),
			http.MethodPut, "/api/ui/prefs", nil)
		req.Body = &errAtEOFReader{data: `{"delete":{"default_mode":"hard"}}`}
		rr := httptest.NewRecorder()
		svc.HandleUpdateUIPrefs(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("bodyValidator EOF 失败必须 400，got %d body=%s", rr.Code, rr.Body.String())
		}
		if got := svc.storeFor().Load("alice"); got.Delete.DefaultMode == UIDeleteModeHard {
			t.Fatal("bodyValidator 失败不得落盘")
		}
	})
}

type errAtEOFReader struct {
	data   string
	served bool
}

func (r *errAtEOFReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}

func (r *errAtEOFReader) Close() error { return nil }
