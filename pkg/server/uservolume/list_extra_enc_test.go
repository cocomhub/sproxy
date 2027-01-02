// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
)

// TestHandleList_DoesNotExposeEncryptedExtraEnvelope 列表响应不得回显内部
// extra_enc 密文信封（客户端无法解密且属内部持久化字段，凭据密文不应外泄）。
func TestHandleList_DoesNotExposeEncryptedExtraEnvelope(t *testing.T) {
	t.Parallel()
	store := New(t.TempDir(), bytes.Repeat([]byte{0x33}, 32))
	if err := store.Create("alice", Volume{
		Name: "vault", Type: "webdav",
		Extra: map[string]any{"root": "/vault", "password": "SECRET-PASSWORD-001"},
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	svc := &Service{userVolumes: store}
	req := httptest.NewRequest(http.MethodGet, "/api/volumes/user", nil)
	req = req.WithContext(authn.WithActor(req.Context(), "alice"))
	rec := httptest.NewRecorder()
	svc.HandleList(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HandleList = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "extra_enc") {
		t.Fatalf("列表响应不得包含内部 extra_enc 密文信封: %s", body)
	}
	if strings.Contains(body, "SECRET-PASSWORD-001") {
		t.Fatalf("列表响应不得包含凭据明文: %s", body)
	}
	var resp ListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析列表: %v", err)
	}
	if len(resp.Volumes) != 1 || resp.Volumes[0].Name != "vault" {
		t.Fatalf("列表内容异常: %+v", resp.Volumes)
	}
}
