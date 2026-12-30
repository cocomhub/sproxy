// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretsview

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/storage"
)

type secretErrAtEOFReader struct {
	data   string
	served bool
}

func (r *secretErrAtEOFReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}
func (r *secretErrAtEOFReader) Close() error { return nil }

func newSecretTestService(t *testing.T) *Service {
	t.Helper()
	root, _ := newRoot(t)
	tnt, terr := storage.NewTenant("alice", root)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}
	s := &Service{}
	s.SetTenantResolver(func(string) *storage.Tenant { return tnt })
	return s
}

// TestHandleCreateSecret_StrictBody 创建 secret 必须严格解析请求体并读至 EOF：
// 未知字段 / 尾随内容 / bodyValidator EOF 失败 ⇒ 400 且不落盘 secret。
func TestHandleCreateSecret_StrictBody(t *testing.T) {
	t.Parallel()
	const name = "EXAMPLE-secret-strict"
	valid := `{"name":"` + name + `","mode":"random"}`
	cases := []struct{ name, body string }{
		{"unknown_field", `{"name":"` + name + `","mode":"random","typo":1}`},
		{"trailing_json", valid + `{"name":"other"}`},
		{"trailing_garbage", valid + `garbage`},
	}
	post := func(t *testing.T, s *Service, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/secrets", strings.NewReader(body))
		r = r.WithContext(authn.WithActor(r.Context(), "alice"))
		s.HandleCreateSecret(rec, r)
		return rec
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newSecretTestService(t)
			rec := post(t, s, c.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400 body=%s", c.name, rec.Code, rec.Body.String())
			}
			mgr, err := s.SecretsManagerFor("alice")
			if err != nil {
				t.Fatalf("SecretsManagerFor: %v", err)
			}
			if exists, _ := mgr.Exists(context.Background(), name); exists {
				t.Fatalf("%s：非法请求体不得创建 secret", c.name)
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		s := newSecretTestService(t)
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/secrets", nil)
		r = r.WithContext(authn.WithActor(r.Context(), "alice"))
		r.Body = &secretErrAtEOFReader{data: valid}
		s.HandleCreateSecret(rec, r)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bodyValidator EOF 失败必须 400，got %d body=%s", rec.Code, rec.Body.String())
		}
		mgr, err := s.SecretsManagerFor("alice")
		if err != nil {
			t.Fatalf("SecretsManagerFor: %v", err)
		}
		if exists, _ := mgr.Exists(context.Background(), name); exists {
			t.Fatal("bodyValidator 失败不得创建 secret")
		}
	})
}
