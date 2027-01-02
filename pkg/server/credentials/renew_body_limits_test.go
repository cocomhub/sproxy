// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package credentials

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHandleRenewCredential_BodyLimitsAndTrailing renew 请求体仍兼容历史字段（忽略）与空体，
// 但必须有大小上限（防超大 body）、畸形 JSON/尾部多余内容必须 400 且不执行续租。
func TestHandleRenewCredential_BodyLimitsAndTrailing(t *testing.T) {
	t.Parallel()
	const aliceAK = "AK-ALICE-ADMIN"
	big := `{"pad":"` + strings.Repeat("x", MaxCredentialsBodyBytes+16) + `"}`
	cases := []struct {
		name string
		body string
		code int
	}{
		{name: "empty body allowed", body: "", code: http.StatusOK},
		{name: "legacy fields still ignored", body: `{"ttl":3600,"mesh":"m1"}`, code: http.StatusOK},
		{name: "malformed json", body: `{"ttl":`, code: http.StatusBadRequest},
		{name: "trailing json", body: `{} {"x":1}`, code: http.StatusBadRequest},
		{name: "oversized body", body: big, code: http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			svc := NewForTest(renewRing(t))
			rec := httptest.NewRecorder()
			svc.HandleRenewCredential(rec, renewReq(aliceAK, aliceAK, c.body))
			if rec.Code != c.code {
				t.Fatalf("status = %d, want %d: %s", rec.Code, c.code, rec.Body.String())
			}
		})
	}
}
