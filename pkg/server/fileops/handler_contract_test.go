// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package fileops

// handler_contract_test.go 覆盖**未装配兜底**与 **checksum 重建的跨租户授权**
// （`fileops` 是 Phase 6 新归域的包，此前 19.6%）。
//
// 两条都是「错了不报错」类契约：
//   - 未装配时必须 **503**（不 panic、不 200）——否则运维看到 200 会以为操作成功；
//   - 跨租户重建**只有 admin 可以**，否则任何已认证主体都能触发他租户的台账重建
//     （= 跨租户写）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/files"
)

// newUnwired 构造「文件服务未装配」的域服务。
func newUnwired() *Service { return New(Deps{Files: func() *files.Service { return nil }}) }

// TestDispatch_AllEndpoints503WhenUnwired 12 个委托端点未装配时统一 503（不 panic）。
func TestDispatch_AllEndpoints503WhenUnwired(t *testing.T) {
	t.Parallel()
	s := newUnwired()
	cases := []struct {
		name string
		fn   func(http.ResponseWriter, *http.Request)
	}{
		{"upload", s.Upload},
		{"delete", s.Delete},
		{"rename", s.Rename},
		{"list", s.ListFiles},
		{"mkdir", s.Mkdir},
		{"rmdir", s.Rmdir},
		{"search", s.SearchFiles},
		{"semantic", s.SemanticSearch},
		{"tags", s.Tags},
		{"tagsRead", s.TagsRead},
		{"batchDelete", s.BatchDelete},
		{"batchRename", s.BatchRename},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			c.fn(rec, httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("{}")))
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("未装配应 503（不 panic/不 200），got %d（%s）", rec.Code, rec.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("503 回包必须是 JSON: %v（%s）", err, rec.Body.String())
			}
			if body["success"] != false {
				t.Fatalf("503 回包 success 必须为 false，got %v", body["success"])
			}
		})
	}
}

// rebuildReq 构造一次重建请求（actor + 可选 principal + query）。
func rebuildReq(actor, query string, p *authn.Principal) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/checksums/rebuild"+query, nil)
	ctx := authn.WithActor(context.Background(), actor)
	if p != nil {
		ctx = authn.WithPrincipal(ctx, p)
	}
	return r.WithContext(ctx)
}

// TestChecksumRebuild_CrossTenantRequiresAdmin 跨租户重建：非 admin ⇒ 403；admin ⇒ 放行。
//
// 403 必须在**访问文件服务之前**返回（否则非 admin 已经触发了跨租户遍历）。
func TestChecksumRebuild_CrossTenantRequiresAdmin(t *testing.T) {
	t.Parallel()
	admin := &authn.Principal{Role: string(accesskey.RoleAdmin)}
	user := &authn.Principal{Role: string(accesskey.RoleUser)}

	t.Run("非 admin 跨租户 ⇒ 403", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		newUnwired().HandleChecksumRebuild(rec, rebuildReq("alice", "?owner=bob", user))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("非 admin 指定他 owner 必须 403，got %d（%s）", rec.Code, rec.Body.String())
		}
		// 空角色按 user 口径 ⇒ 同样 403（否则「未设置角色」= 提权）。
		rec = httptest.NewRecorder()
		newUnwired().HandleChecksumRebuild(rec, rebuildReq("alice", "?owner=bob", &authn.Principal{}))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("空角色必须按 user 处理（403），got %d", rec.Code)
		}
	})

	t.Run("admin 跨租户 ⇒ 放行（未装配则 503）", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		newUnwired().HandleChecksumRebuild(rec, rebuildReq("alice", "?owner=bob", admin))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("admin 放行后因未装配应 503，got %d（%s）", rec.Code, rec.Body.String())
		}
	})

	t.Run("自身 owner 无需 admin", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		newUnwired().HandleChecksumRebuild(rec, rebuildReq("alice", "?owner=alice", user))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("同 owner 不需要 admin（应走到未装配 503），got %d", rec.Code)
		}
	})
}

// TestChecksumRebuild_SuccessAndAudit 零值 Service（未启用 meta）⇒ 200 + entries=0 + 审计留痕。
func TestChecksumRebuild_SuccessAndAudit(t *testing.T) {
	t.Parallel()
	var audits []string
	s := New(Deps{
		Files: func() *files.Service { return &files.Service{} },
		Audit: func(_ context.Context, action, objectType, object, result, detail string) {
			audits = append(audits, action+"|"+objectType+"|"+object+"|"+result+"|"+detail)
		},
	})
	rec := httptest.NewRecorder()
	s.HandleChecksumRebuild(rec, rebuildReq("alice", "", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("未启用 meta 能力时重建应成功（0 条），got %d（%s）", rec.Code, rec.Body.String())
	}
	var body checksumRebuildResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("回包不是 JSON: %v", err)
	}
	if !body.Success || body.Owner != "alice" || body.Entries != 0 {
		t.Fatalf("回包字段错：%+v", body)
	}
	if len(audits) != 1 {
		t.Fatalf("成功必须留审计（1 条），got %v", audits)
	}
	if !strings.HasPrefix(audits[0], AuditActionChecksumRebuild+"|checksum|alice|success|entries=0") {
		t.Fatalf("审计字段不符，got %q", audits[0])
	}
}

// TestIsAdmin_NilAndRoleNormalization nil 主体 / 空角色 / admin 三态。
func TestIsAdmin_NilAndRoleNormalization(t *testing.T) {
	t.Parallel()
	if isAdmin(nil) {
		t.Fatal("nil 主体不得视为 admin")
	}
	if isAdmin(&authn.Principal{}) {
		t.Fatal("空角色按 user 口径（不得视为 admin）")
	}
	if isAdmin(&authn.Principal{Role: string(accesskey.RoleUser)}) {
		t.Fatal("user 不得视为 admin")
	}
	if !isAdmin(&authn.Principal{Role: string(accesskey.RoleAdmin)}) {
		t.Fatal("admin 必须视为 admin")
	}
}
