// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package verify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestHandleVerify_PrincipalUserCannotScanOtherTenants 锁定未认证回环兜底（合成
// Principal{Role:user} 且 AK 留空）不得被当成「空 owner=admin 全租户」扫描/隔离他人
// 文件；仅显式 admin 角色或无 Principal 的遗留直调保留全租户语义。
func TestHandleVerify_PrincipalUserCannotScanOtherTenants(t *testing.T) {
	t.Parallel()
	f := newTenantFixture(t, "alice", map[string]string{"a.txt": "hello"})
	// 篡改 alice 文件：若被错误跨租户扫描会命中 mismatch 并被隔离。
	f.write(t, "a.txt", "tampered")
	d := f.deps()
	// 只让 alice 租户可解析；anonymous 租户不存在（模拟真实多租户）。若 owner 未按身份
	// 归一（旧实现空 actor→全租户），就会扫到 alice 并隔离其文件。
	d.TenantFor = func(owner string) *storage.Tenant {
		if owner == "alice" {
			return f.tnt
		}
		return nil
	}
	d.ListTenantIDs = func() []string { return []string{"alice"} }
	d.Locate = func(owner, _ string) (volume.Resolution, bool) {
		if owner != "alice" {
			return volume.Resolution{}, false
		}
		return volume.Resolution{VolumeName: "vol-a", Tenant: f.tnt}, true
	}
	recs := &verifyRecorders{}
	recs.attach(&d)
	s := New(d)

	req := httptest.NewRequest(http.MethodPost, "/api/verify", strings.NewReader(`{"volume":"vol-a"}`))
	req = req.WithContext(authn.WithPrincipal(req.Context(), &authn.Principal{Role: "user"}))
	rec := httptest.NewRecorder()
	s.HandleVerify(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var rep Report
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("解析 Report: %v", err)
	}
	if rep.Total != 0 || len(rep.Mismatched) != 0 {
		t.Fatalf("普通用户无 actor 只能核 anonymous 租户，不得扫到 alice: %+v", rep)
	}
	// 原文件不得被误隔离。
	abs := f.abs("a.txt")
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("alice 文件应保持原位（未被误隔离）: %v", err)
	}
}

// TestVerifyOwnerFor_AdminRolePrecedesActor 锁定管理员角色判定优先于 actor：SproxySig
// admin（Role=admin 且 actor=AK 名非空）仍须按全租户巡检（owner=""），不能因 actor 非空被
// 当成普通租户。
func TestVerifyOwnerFor_AdminRolePrecedesActor(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest(http.MethodPost, "/api/verify", strings.NewReader("{}"))
	ctx := authn.WithActor(r.Context(), "admin-ak")
	ctx = authn.WithPrincipal(ctx, &authn.Principal{Role: "admin"})
	r = r.WithContext(ctx)
	if got := verifyOwnerFor(r); got != "" {
		t.Fatalf("admin+actor owner = %q，want 空（全租户）", got)
	}
}
