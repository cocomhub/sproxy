// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeexport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestService_NilSafe 锁定 nil Service 的直调入口不 panic。
//
// 判据 16：装配层以 `h.volumeExport.X(...)` 直调，部分测试/降级路径未装配。
func TestService_NilSafe(t *testing.T) {
	t.Parallel()
	var nils *Service
	nils.SetDeps(nil, nil, nil, nil, nil, nil, nil, nil, nil)

	if nils.set() != nil || nils.tenant("v", "o") != nil || nils.ownerTenant("o") != nil {
		t.Fatal("nil Service 的能力访问器应返回 nil")
	}
	if nils.files() != nil || nils.checksums("o") != nil {
		t.Fatal("nil Service 的文件/台账访问器应返回 nil")
	}
	nils.audit(context.Background(), Record{})
	if _, err := nils.ListSources("o", ""); err == nil {
		t.Fatal("nil Service 的 ListSources 必须报错")
	}

	// handler 面：nil ⇒ 503（不是 panic）。
	for _, fn := range []http.HandlerFunc{nils.HandleExport, nils.HandleImport} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/api/volumes/export", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil Service handler = %d, want 503", rec.Code)
		}
	}
}

// TestSafeManifestName_SanitizesSegments 锁定 manifest 名字**净化**语义（不是拒绝）：
// 路径分隔符/引号/控制字符替换为 `_`，空名回落 "default"。净化后不可能穿越。
func TestSafeManifestName_SanitizesSegments(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"user/a.txt": "user_a.txt",
		"../escape":  ".._escape",
		"/abs/path":  "_abs_path",
		"a\"b":       "a_b",
		"":           "default",
	}
	for in, want := range cases {
		if got := SafeManifestName(in); got != want {
			t.Fatalf("SafeManifestName(%q) = %q, want %q", in, got, want)
		}
		if strings.ContainsAny(SafeManifestName(in), "/\\") {
			t.Fatalf("净化结果不得含路径分隔符: %q", SafeManifestName(in))
		}
	}
}
