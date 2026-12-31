// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
)

type createErrAtEOFReader struct {
	data   string
	served bool
}

func (r *createErrAtEOFReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}
func (r *createErrAtEOFReader) Close() error { return nil }

// TestHandleCreate_StrictBody 创建用户卷入口必须严格解析并读至 EOF：
// 未知字段/尾随内容/bodyValidator EOF 失败 ⇒ 400，且不落盘/不登记卷。
func TestHandleCreate_StrictBody(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body func(typ string) string
	}{
		{"unknown_field", func(typ string) string {
			return `{"name":"bad","type":"` + typ + `","typo":1}`
		}},
		{"trailing_json", func(typ string) string {
			return `{"name":"bad","type":"` + typ + `"}{"name":"other"}`
		}},
		{"trailing_garbage", func(typ string) string {
			return `{"name":"bad","type":"` + typ + `"}garbage`
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newCreateFixture(t)
			code, out := f.post(t, "alice", c.body(f.typ))
			if code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400（%v）", c.name, code, out)
			}
			if got, _ := f.svc.userVolumes.Get("alice", "bad"); got != nil {
				t.Fatalf("%s：非法请求体不得落盘", c.name)
			}
			if _, ok := f.set.ByName("bad"); ok {
				t.Fatalf("%s：非法请求体不得登记卷", c.name)
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		f := newCreateFixture(t)
		body := `{"name":"bad","type":"` + f.typ + `"}`
		r := httptest.NewRequest(http.MethodPost, "/api/volumes/user", nil)
		r = r.WithContext(authn.WithActor(r.Context(), "alice"))
		r.Body = &createErrAtEOFReader{data: body}
		rec := httptest.NewRecorder()
		f.svc.HandleCreate(rec, r)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bodyValidator EOF 失败必须 400，got %d body=%s", rec.Code, rec.Body.String())
		}
		if got, _ := f.svc.userVolumes.Get("alice", "bad"); got != nil {
			t.Fatal("bodyValidator 失败不得落盘")
		}
	})
}
