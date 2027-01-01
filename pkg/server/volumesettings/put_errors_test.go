// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumesettings

// put_errors_test.go 补 `HandlePut` 51% → 全分支（此前 `settingsErrorStatus` /
// `safeSettingsError` 0%，`HandlePut` 49.1%）：
//
//   - nil 服务 503；无外部后端（本地卷）⇒ 405 + denied 审计；缓存分区且缓存未装配 ⇒ 405（不 panic）；
//   - 请求体超限 ⇒ 400 + error 审计；
//   - 后端错误的四类映射：payload invalid 400（回原文，便于定位）/ version conflict 409 /
//     section unsupported 405 / 内部错误 500 **只回通用文案且审计只写「内部错误」**（不泄内部细节）；
//   - 成功：回显从后端重读的版本号（缺失 ⇒ 0）。

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/volumecache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

func putReq(f *fixture, section, body string) *httptest.ResponseRecorder {
	r := f.req("PUT", "/api/volumes/ext/settings/"+section, "boss", "admin", strings.NewReader(body))
	r.SetPathValue("name", "ext")
	r.SetPathValue("section", section)
	rec := httptest.NewRecorder()
	f.svc.HandlePut(rec, r)
	return rec
}

// TestHandlePut_UnsupportedAndOversized：nil 服务 / 无 SettingsWriter 后端 / 缓存分区未装配 /
// 请求体超限。
func TestHandlePut_UnsupportedAndOversized(t *testing.T) {
	t.Parallel()

	// nil 服务 ⇒ 503（不得 panic）。
	var nilSvc *Service
	rec := httptest.NewRecorder()
	nilSvc.HandlePut(rec, httptest.NewRequest(http.MethodPut, "/api/volumes/ext/settings/x", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil 服务应 503，got %d", rec.Code)
	}

	// 本地卷没有外部后端 ⇒ 不是 SettingsWriter ⇒ 405 + denied 审计。
	f := newFixture(t, &fakeBackend{})
	r := f.req("PUT", "/api/volumes/local/settings/block_policy", "boss", "admin", strings.NewReader(`{}`))
	r.SetPathValue("name", "local")
	r.SetPathValue("section", "block_policy")
	rec = httptest.NewRecorder()
	f.svc.HandlePut(rec, r)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("无写能力后端应 405，got %d（%s）", rec.Code, rec.Body.String())
	}
	if len(f.audits) != 1 || f.audits[0].Result != auditResultDenied {
		t.Fatalf("不支持写入应留 denied 审计，got %+v", f.audits)
	}

	// 缓存分区且缓存未装配（cacheWiring == nil）⇒ 405（不得 nil 接口调用 panic）。
	f2 := newFixture(t, &fakeBackend{})
	rec = putReq(f2, volumecache.CacheSettingsSection, `{}`)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("缓存未装配应 405，got %d（%s）", rec.Code, rec.Body.String())
	}

	// 请求体超限 ⇒ 400 + error 审计（且不落内部细节）。
	f3 := newFixture(t, &fakeBackend{})
	big := `"` + strings.Repeat("a", volumeSettingsMaxBody+16) + `"`
	rec = putReq(f3, "block_policy", big)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("超限请求体应 400，got %d", rec.Code)
	}
	if len(f3.audits) != 1 || f3.audits[0].Result != auditResultError {
		t.Fatalf("超限应留 error 审计，got %+v", f3.audits)
	}
	if f3.be.setCalls != 0 {
		t.Fatalf("请求体读取失败时不得调用后端：calls=%d", f3.be.setCalls)
	}
}

// TestHandlePut_ErrorMapping：后端错误的状态码映射与「服务端细节不入响应/审计」。
func TestHandlePut_ErrorMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		err        error
		wantCode   int
		wantInBody string // 响应 message 应包含
		notInBody  string // 响应必须不含
		wantAudit  string // 审计 Detail
	}{
		{
			name:       "payload 校验失败回原文（客户端错误）",
			err:        fmt.Errorf("%w: 规则 3 正则非法", registry.ErrSettingsPayloadInvalid),
			wantCode:   http.StatusBadRequest,
			wantInBody: "规则 3 正则非法",
			wantAudit:  "规则 3 正则非法",
		},
		{
			name:       "版本冲突 409",
			err:        fmt.Errorf("%w: 期望版本 2", registry.ErrSettingsVersionConflict),
			wantCode:   http.StatusConflict,
			wantInBody: "期望版本 2",
			wantAudit:  "期望版本 2",
		},
		{
			name:       "分区不支持 405",
			err:        fmt.Errorf("%w: cache", registry.ErrSettingsSectionUnsupported),
			wantCode:   http.StatusMethodNotAllowed,
			wantInBody: "cache",
			wantAudit:  "cache",
		},
		{
			name:       "内部错误只回通用文案且审计脱敏",
			err:        errors.New("写 /var/lib/sproxy/secret/state.json 失败: disk full"),
			wantCode:   http.StatusInternalServerError,
			wantInBody: "保存失败（服务端内部错误",
			notInBody:  "/var/lib/sproxy",
			wantAudit:  "内部错误",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, &fakeBackend{writeErr: c.err})
			rec := putReq(f, "block_policy", `{"rules":[]}`)
			if rec.Code != c.wantCode {
				t.Fatalf("状态码 = %d, want %d（%s）", rec.Code, c.wantCode, rec.Body.String())
			}
			body := rec.Body.String()
			if c.wantInBody != "" && !strings.Contains(body, c.wantInBody) {
				t.Fatalf("响应应含 %q，got %s", c.wantInBody, body)
			}
			if c.notInBody != "" && strings.Contains(body, c.notInBody) {
				t.Fatalf("响应不得泄漏内部细节 %q: %s", c.notInBody, body)
			}
			if len(f.audits) != 1 {
				t.Fatalf("应恰好一条审计，got %+v", f.audits)
			}
			evt := f.audits[0]
			if evt.Result != auditResultError {
				t.Fatalf("后端失败应记 error 审计，got %q", evt.Result)
			}
			if !strings.Contains(evt.Detail, c.wantAudit) {
				t.Fatalf("审计 Detail 应含 %q，got %q", c.wantAudit, evt.Detail)
			}
			if c.notInBody != "" && strings.Contains(evt.Detail, c.notInBody) {
				t.Fatalf("审计 Detail 不得泄漏内部细节: %q", evt.Detail)
			}
		})
	}
}

// TestHandlePut_ReturnsReadBackVersion：成功回显从后端重读的版本号；后端未返回该分区时回 0。
func TestHandlePut_ReturnsReadBackVersion(t *testing.T) {
	t.Parallel()
	f := newFixture(t, &fakeBackend{
		sections: []registry.VolumeSettings{{Key: "block_policy", Value: []byte(`{"version":7,"rules":[]}`)}},
	})
	rec := putReq(f, "block_policy", `{"rules":[]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("成功写入应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"version":7`) {
		t.Fatalf("应回显从后端重读的版本号 7: %s", rec.Body.String())
	}
	if f.be.setCalls != 1 || f.be.section != "block_policy" {
		t.Fatalf("应把请求体交给后端一次: calls=%d section=%q", f.be.setCalls, f.be.section)
	}
	if len(f.audits) != 1 || f.audits[0].Result != auditResultSuccess {
		t.Fatalf("写入成功应留 success 审计，got %+v", f.audits)
	}

	// 后端未回该分区（或版本字段缺失）⇒ version 0，但仍 200。
	f2 := newFixture(t, &fakeBackend{})
	rec = putReq(f2, "block_policy", `{"rules":[]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"version":0`) {
		t.Fatalf("无分区时应 200 且 version=0，got %d %s", rec.Code, rec.Body.String())
	}
}
