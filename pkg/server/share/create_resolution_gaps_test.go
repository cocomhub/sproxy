// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

// create_resolution_gaps_test.go 补齐创建面的源定位/校验分支（此前 `resolveSource` 57.9%、
// `validateSourceFile` 68.0%、`HandleCreate` 83.3%）：
//
//   - 租户缺失 / 路径非法 ⇒ 400（不生成 token）；
//   - `?volume=` 查询参数回退为源定位提示，body 内 volume 优先；
//   - 源定位失败 ⇒ 404；
//   - `validateSourceFile`：nil 源 404、目录 400、缺失文件 404、打开失败 500、符号链接 400；
//   - nil 服务各入口 fail-closed（503 / false）。

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/sourceview"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestHandleCreate_SourceResolutionBranches：租户缺失 400 / 路径非法 400 / 源未命中 404 /
// `?volume=` 提示回退与 body 优先。
func TestHandleCreate_SourceResolutionBranches(t *testing.T) {
	t.Parallel()
	fx := newShareAccessFixture(t)

	post := func(svc *Service, actor, url, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, url, strings.NewReader(body))
		if actor != "" {
			req = req.WithContext(authn.WithActor(req.Context(), actor))
		}
		rec := httptest.NewRecorder()
		svc.HandleCreate(rec, req)
		return rec
	}

	// 未认证 actor（anonymous）无租户 ⇒ 400（不生成 token）。
	if rec := post(fx.svc, "", "/api/share", `{"filename":"data.txt"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("租户缺失应 400，got %d（%s）", rec.Code, rec.Body.String())
	}

	// 记录 hint 的解析器：验证 `?volume=` 回退与 body volume 优先。
	var gotHint string
	svc := &Service{}
	svc.SetDeps(fx.store,
		func(owner string) *storage.Tenant {
			if owner == "alice" {
				return fx.tnt
			}
			return nil
		},
		func(_ context.Context, owner, rel, hint string) (*sourceview.Source, bool) {
			gotHint = hint
			if owner != "alice" {
				return nil, false
			}
			return &sourceview.Source{
				TenantID: owner, Rel: rel, Local: fx.tnt.Root(), Volume: hint, Size: 10,
			}, true
		},
		func() *registry.Set { return nil },
		nil, slog.New(slog.DiscardHandler), nil, nil)

	if rec := post(svc, "alice", "/api/share?volume=volq", `{"filename":"data.txt"}`); rec.Code != http.StatusOK {
		t.Fatalf("query volume 提示应成功，got %d（%s）", rec.Code, rec.Body.String())
	}
	if gotHint != "volq" {
		t.Fatalf("query volume 应作为 hint 传入，got %q", gotHint)
	}
	if rec := post(svc, "alice", "/api/share?volume=volq", `{"filename":"data.txt","volume":"volb"}`); rec.Code != http.StatusOK {
		t.Fatalf("body volume 应成功，got %d（%s）", rec.Code, rec.Body.String())
	}
	if gotHint != "volb" {
		t.Fatalf("body volume 应优先于 query，got %q", gotHint)
	}

	// 源定位未命中 ⇒ 404。
	missSvc := &Service{}
	missSvc.SetDeps(fx.store,
		func(string) *storage.Tenant { return fx.tnt },
		func(context.Context, string, string, string) (*sourceview.Source, bool) { return nil, false },
		func() *registry.Set { return nil },
		nil, slog.New(slog.DiscardHandler), nil, nil)
	if rec := post(missSvc, "alice", "/api/share", `{"filename":"data.txt"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("源未命中应 404，got %d（%s）", rec.Code, rec.Body.String())
	}

	// 路径非法（UserRel 拒绝空路径）⇒ 400「路径不合法」。
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/share", nil)
	req = req.WithContext(authn.WithActor(req.Context(), "alice"))
	if _, _, ok := fx.svc.resolveSource(rec, req, "", ""); ok {
		t.Fatal("空 remotePath 的 UserRel 应失败")
	}
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errMsgInvalidPath) {
		t.Fatalf("路径非法应 400，got %d（%s）", rec.Code, rec.Body.String())
	}
}

// TestValidateSourceFile_Branches：nil 源 404 / 目录 400 / 缺失文件 404 / 打开失败 500 / 符号链接 400。
func TestValidateSourceFile_Branches(t *testing.T) {
	t.Parallel()
	fx := newShareAccessFixture(t)
	ctx := t.Context()

	if mkErr := fx.tnt.Root().MkdirAll("user/dir", 0o755); mkErr != nil {
		t.Fatalf("mkdir user/dir: %v", mkErr)
	}

	cases := []struct {
		name        string
		src         *sourceview.Source
		want        int
		wantContain string
	}{
		{"nil_source", nil, http.StatusNotFound, errMsgFileNotFound},
		{"directory", &sourceview.Source{TenantID: "alice", Rel: "user/dir", Local: fx.tnt.Root()}, http.StatusBadRequest, "不支持分享目录"},
		{"missing_file", &sourceview.Source{TenantID: "alice", Rel: "user/nope.txt", Local: fx.tnt.Root()}, http.StatusNotFound, errMsgFileNotFound},
		{"open_failure", &sourceview.Source{TenantID: "alice", Rel: "user/data.txt"}, http.StatusInternalServerError, "无法访问文件"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		if fx.svc.validateSourceFile(ctx, rec, c.src) {
			t.Fatalf("%s: 应校验失败", c.name)
		}
		if rec.Code != c.want {
			t.Fatalf("%s: code=%d want %d（%s）", c.name, rec.Code, c.want, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), c.wantContain) {
			t.Fatalf("%s: body 应含 %q，got %s", c.name, c.wantContain, rec.Body.String())
		}
	}

	// 正常文件可通过校验。
	rec := httptest.NewRecorder()
	if !fx.svc.validateSourceFile(ctx, rec, &sourceview.Source{TenantID: "alice", Rel: "user/data.txt", Local: fx.tnt.Root()}) {
		t.Fatalf("正常文件应校验通过，got %d（%s）", rec.Code, rec.Body.String())
	}

	// 符号链接 ⇒ 400（拒绝分享链接文件）；本机无创建链接权限则跳过该子断言。
	targetAbs, ok := fx.tnt.Root().Abs("user/data.txt")
	if !ok {
		t.Fatal("Abs user/data.txt 失败")
	}
	linkRel := "user/link.txt"
	linkAbs, ok := fx.tnt.Root().Abs(linkRel)
	if !ok {
		t.Fatal("Abs user/link.txt 失败")
	}
	if lerr := os.Symlink(targetAbs, linkAbs); lerr != nil {
		t.Logf("本机不能创建符号链接（环境限制），跳过 symlink 断言: %v", lerr)
	} else if rec := httptest.NewRecorder(); fx.svc.validateSourceFile(ctx, rec, &sourceview.Source{
		TenantID: "alice", Rel: linkRel, Local: fx.tnt.Root(),
	}) || rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "不支持分享符号链接") {
		t.Fatalf("符号链接应 400，got %d（%s）", rec.Code, rec.Body.String())
	}
}

// TestShareService_NilReceiverFailClosed：nil 服务各入口 fail-closed（不 panic）。
func TestShareService_NilReceiverFailClosed(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/share", strings.NewReader(`{"filename":"a"}`))
	if _, ok := nilSvc.parseCreateRequest(rec, req); ok {
		t.Fatal("nil 服务 parseCreateRequest 应失败")
	}
	if _, _, ok := nilSvc.resolveSource(rec, req, "a", ""); ok {
		t.Fatal("nil 服务 resolveSource 应失败")
	}
	if nilSvc.validateSourceFile(context.Background(), rec, nil) {
		t.Fatal("nil 服务 validateSourceFile 应失败")
	}
	// nil 服务不得写任何响应（早返回 false）。
	rec2 := httptest.NewRecorder()
	if nilSvc.validateSourceFile(context.Background(), rec2, &sourceview.Source{}) {
		t.Fatal("nil 服务 validateSourceFile 应返回 false")
	}
	if rec2.Body.Len() != 0 {
		t.Fatalf("nil 服务不得写响应，got %q", rec2.Body.String())
	}
}
