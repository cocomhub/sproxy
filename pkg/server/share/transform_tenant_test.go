// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/sourceview"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// TestDownloadPath_NilTenantFailsClosed 锁定分享派生路径的租户解析 nil 安全：
// tenantFor 未注入或返回 nil 时 downloadPath 必须返回 ok=false（handler 在消费访问额度前
// 回 501），旧实现直接调用 nil func / 返回 Tenant=nil 的 DownloadPath ⇒
// 后续 files.Service.OpenPath 解引用 dp.Tenant.Root() panic（且已消费额度）。
func TestDownloadPath_NilTenantFailsClosed(t *testing.T) {
	t.Parallel()
	src := &sourceview.Source{Volume: "v", Rel: "user/f.txt", Local: &storage.Root{}}
	link := &Link{TenantID: "alice", Rel: "user/f.txt", Volume: "v"}
	req := httptest.NewRequest(http.MethodGet, "/s/t?transform=thumb", nil)

	cases := []struct {
		name      string
		tenantFor func(string) *storage.Tenant
	}{
		{"tenantFor_nil", nil},
		{"tenant_returns_nil", func(string) *storage.Tenant { return nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &Service{tenantFor: tc.tenantFor}
			var (
				ok       bool
				panicked any
			)
			func() {
				defer func() { panicked = recover() }()
				_, ok = svc.downloadPath(src, link, req)
			}()
			if panicked != nil {
				t.Fatalf("downloadPath 不得 panic: %v", panicked)
			}
			if ok {
				t.Fatal("租户不可得时必须 fail-closed（ok=false），不得把 nil Tenant 交给 OpenPath")
			}
		})
	}
}
