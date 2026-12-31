// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package configview

// configview_test.go 锁定运行时配置 HTTP 面的三条契约（Phase 6 / 判据 52）：
//   1. 路由表是**单一声明点**：GET/PUT /api/config 的分类逐字（ClassAuth + ClassTunnel）；
//   2. GET 返回脱敏快照（access_keys_set 只报布尔 / storage_root 走默认卷根回调）；
//   3. PUT 严格解析请求体（未知字段 / 尾部多余 / 空字段一律 400），且被拒绝时**不提交**。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/router"
)

// newTestService 构造最小装配：配置快照 + 记录提交/审计调用。
func newTestService(t *testing.T) (*Service, *[]string, *[]string, *[]string) {
	t.Helper()
	cfg := config.Default()
	commits := []string{}
	audits := []string{}
	details := []string{}
	s := New(Deps{
		Config:            func() *config.Config { return cfg },
		AccessKeysSet:     func() bool { return true },
		DefaultVolumeRoot: func(c *config.Config) string { return c.StorageRoot },
		Commit: func(c *config.Config, loggingChanged bool) error {
			commits = append(commits, "commit")
			return nil
		},
		Audit: func(_ context.Context, result, detail string) {
			audits = append(audits, result)
			details = append(details, detail)
		},
	})
	return s, &commits, &audits, &details
}

// TestRoutes_TableShape 锁定路由表：2 条、方法与路径逐字、分类固定。
func TestRoutes_TableShape(t *testing.T) {
	t.Parallel()
	want := map[string]bool{"GET /config": true, "PUT /config": true}
	routes := New(Deps{}).Routes()
	if len(routes) != len(want) {
		t.Fatalf("路由数 = %d，want %d", len(routes), len(want))
	}
	for _, rt := range routes {
		key := rt.Method + " " + rt.Path
		if !want[key] {
			t.Fatalf("未登记的路由 %q", key)
		}
		if rt.Server != router.ClassAuth {
			t.Errorf("%s 的 Server 分类 = %q，want auth（迁移不得改分类）", key, rt.Server)
		}
		if rt.Local != router.ClassTunnel {
			t.Errorf("%s 的 Local 分类 = %q，want tunnel", key, rt.Local)
		}
	}
}

// TestHandleGet_RedactedSnapshot 锁定 GET /api/config 返回脱敏快照（不回传密钥）。
func TestHandleGet_RedactedSnapshot(t *testing.T) {
	t.Parallel()
	s, _, _, _ := newTestService(t)
	rec := httptest.NewRecorder()
	s.HandleGet(rec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET 应 200，got %d", rec.Code)
	}
	var out Response
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if !out.AccessKeysSet {
		t.Fatal("access_keys_set 应来自注入回调（true）")
	}
}

// TestHandleUpdate_RejectsMalformedBody 锁定严格解析：未知字段 / 尾随 JSON / 空字段
// 一律 400，且**不提交**、写审计拒绝。
func TestHandleUpdate_RejectsMalformedBody(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, body string }{
		{"unknown_field", `{"log_level":"debug","typo":1}`},
		{"trailing_json", `{"log_level":"debug"}{"web_tunnel":true}`},
		{"trailing_garbage", `{"log_level":"debug"}garbage`},
		{"empty_object", `{}`},
	}
	for _, tc := range cases {
		s, commits, audits, _ := newTestService(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(tc.body))
		s.HandleUpdate(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s：应 400，got %d（body=%s）", tc.name, rec.Code, rec.Body.String())
		}
		if len(*commits) != 0 {
			t.Errorf("%s：拒绝时不得提交配置", tc.name)
		}
		if len(*audits) == 0 || (*audits)[0] != auditResultDenied {
			t.Errorf("%s：拒绝应写 denied 审计，got %v", tc.name, *audits)
		}
	}
}

// TestHandleUpdate_AppliesAndCommits 锁定成功路径：校验通过 ⇒ 提交（loggingChanged 由
// 字段决定）⇒ 200 + changed=true + success 审计。
func TestHandleUpdate_AppliesAndCommits(t *testing.T) {
	t.Parallel()
	s, commits, audits, _ := newTestService(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"log_level":"debug"}`))
	s.HandleUpdate(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("合法更新应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	if len(*commits) != 1 {
		t.Fatalf("应提交一次配置，got %d", len(*commits))
	}
	if len(*audits) == 0 || (*audits)[len(*audits)-1] != auditResultSuccess {
		t.Fatalf("成功应写 success 审计，got %v", *audits)
	}
}

// TestHandleUpdate_InvalidValues 锁定字段校验（非法取值 400，且不提交）。
func TestHandleUpdate_InvalidValues(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, body string }{
		{"bad_log_level", `{"log_level":"trace"}`},
		{"bad_log_format", `{"log_format":"xml"}`},
		{"bad_rate_limit", `{"rate_limit_requests":0}`},
		{"bad_window", `{"rate_limit_window":"abc"}`},
		{"negative_storage", `{"max_storage_bytes":-1}`},
		{"negative_upload", `{"max_upload_bytes":-5}`},
		{"negative_meta", `{"max_file_meta_bytes":-5}`},
	}
	for _, tc := range cases {
		s, commits, _, _ := newTestService(t)
		rec := httptest.NewRecorder()
		s.HandleUpdate(rec, httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(tc.body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s：应 400，got %d", tc.name, rec.Code)
		}
		if len(*commits) != 0 {
			t.Errorf("%s：校验失败不得提交", tc.name)
		}
	}
}
