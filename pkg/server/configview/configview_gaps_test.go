// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package configview

// configview_gaps_test.go 补齐运行时配置面的剩余分支（此前 `cfg`/`defaultVolumeRoot`/
// `accessKeysSet`/`commit`/`audit` 的 nil 回落 66.7%，`applyLoggingUpdates`/`applyRateLimitUpdates`/
// `applyByteLimitUpdates` 的**合法更新**分支与 `ValidateLogging` 拒绝分支未覆盖）：
//   - nil 服务 / 未注入回调的访问器零值语义；
//   - Commit 回调失败（日志管线拒绝）⇒ 400 `log apply failed: ...` + denied 审计（fail-closed）；
//   - 合法更新全字段：web_tunnel / rate_limit_requests / rate_limit_window / 三个字节上限 /
//     log_format / log_file，断言提交副本逐字段生效且 `loggingChanged=true`；
//   - `config.ValidateLogging` 拒绝（既有非法轮转组合）⇒ 400 且不提交；
//   - Audit 未注入时拒绝响应仍 400（审计无操作）。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestAccessors_NilAndUnwired：nil 服务与未注入回调的访问器返回零值（不 panic）。
func TestAccessors_NilAndUnwired(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	if nilSvc.cfg() != nil {
		t.Fatal("nil 服务 cfg 应为 nil")
	}
	if nilSvc.defaultVolumeRoot(config.Default()) != "" {
		t.Fatal("nil 服务 defaultVolumeRoot 应为空串")
	}
	if nilSvc.accessKeysSet() {
		t.Fatal("nil 服务 accessKeysSet 应为 false")
	}
	if err := nilSvc.commit(config.Default(), true); err == nil || !strings.Contains(err.Error(), "未注入提交回调") {
		t.Fatalf("nil 服务 commit 应报未注入，got %v", err)
	}
	nilSvc.audit(context.Background(), auditResultDenied, "x")

	// 零值 Service（所有回调为 nil）。
	zero := &Service{}
	if zero.cfg() != nil {
		t.Fatal("未注入 Config 时 cfg 应为 nil")
	}
	if zero.defaultVolumeRoot(config.Default()) != "" {
		t.Fatal("未注入 DefaultVolumeRoot 应为空串")
	}
	if zero.defaultVolumeRoot(nil) != "" {
		t.Fatal("cfg 为 nil 时应返回空串")
	}
	if zero.accessKeysSet() {
		t.Fatal("未注入 AccessKeysSet 应为 false")
	}
	if err := zero.commit(config.Default(), false); err == nil {
		t.Fatal("未注入 Commit 应报错")
	}
	zero.audit(context.Background(), auditResultSuccess, "")
}

// TestHandleUpdate_CommitFailureDenies：日志管线拒绝（Commit 返回错误）⇒ fail-closed 400 + denied 审计。
func TestHandleUpdate_CommitFailureDenies(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	var audits []string
	var gotLoggingChanged bool
	// Commit 返回错误（模拟日志管线拒绝新参数）。
	svc := New(Deps{
		Config: func() *config.Config { return cfg },
		Commit: func(_ *config.Config, loggingChanged bool) error {
			gotLoggingChanged = loggingChanged
			return errors.New("open log file failed")
		},
		Audit: func(_ context.Context, result, detail string) { audits = append(audits, result+"|"+detail) },
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"log_level":"debug"}`))
	svc.HandleUpdate(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Commit 失败应 400，got %d（%s）", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "log apply failed: open log file failed") {
		t.Fatalf("400 文案应含 log apply failed + 原因: %s", rec.Body.String())
	}
	if !gotLoggingChanged {
		t.Fatal("改日志字段应传 loggingChanged=true")
	}
	if len(audits) != 1 || !strings.HasPrefix(audits[0], auditResultDenied+"|log apply failed:") {
		t.Fatalf("应记 denied 审计（含原因），got %v", audits)
	}
}

// TestHandleUpdate_AllValidFields：合法更新遍历 WebTunnel / 限流 / 三字节上限 / log_format / log_file，
// 提交副本逐字段生效且 loggingChanged=true。
func TestHandleUpdate_AllValidFields(t *testing.T) {
	t.Parallel()
	cur := config.Default()
	var committed *config.Config
	var loggingChanged bool
	var successAudits int
	svc := New(Deps{
		Config: func() *config.Config { return cur },
		Commit: func(c *config.Config, lc bool) error {
			committed = c
			loggingChanged = lc
			cur = c
			return nil
		},
		Audit: func(_ context.Context, result, detail string) {
			if result == auditResultSuccess && detail == "" {
				successAudits++
			}
		},
	})
	body := `{"log_level":"debug","log_format":"json","log_file":"","rate_limit_requests":10,` +
		`"rate_limit_window":"2s","max_storage_bytes":1024,"max_upload_bytes":2048,` +
		`"max_file_meta_bytes":4096,"web_tunnel":false}`
	rec := httptest.NewRecorder()
	svc.HandleUpdate(rec, httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("合法更新应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"changed":true`) {
		t.Fatalf("应回报 changed=true: %s", rec.Body.String())
	}
	if committed == nil {
		t.Fatal("应调用 Commit")
	}
	if !loggingChanged {
		t.Fatal("含日志字段应传 loggingChanged=true")
	}
	if committed.Logging.Level != "debug" || committed.Logging.Format != "json" || committed.Logging.File != "" {
		t.Fatalf("logging 更新未生效: %+v", committed.Logging)
	}
	if committed.RateLimit.Requests != 10 || committed.RateLimit.Window.String() != "2s" {
		t.Fatalf("rate limit 更新未生效: %+v", committed.RateLimit)
	}
	if committed.MaxStorageBytes != 1024 || int64(committed.MaxUploadBytes) != 2048 || int64(committed.MaxFileMetaBytes) != 4096 {
		t.Fatalf("字节上限更新未生效: storage=%d upload=%d meta=%d",
			committed.MaxStorageBytes, int64(committed.MaxUploadBytes), int64(committed.MaxFileMetaBytes))
	}
	// 默认 Web.Tunnel=true；请求显式置 false 必须生效（否则断言无区分度）。
	if committed.Web.Tunnel {
		t.Fatal("web_tunnel 更新未生效（应置 false）")
	}
	if successAudits != 1 {
		t.Fatalf("成功应记 1 次 success 审计，got %d", successAudits)
	}
}

// TestHandleUpdate_ValidateLoggingRejects：既有非法轮转组合（max_size>0 && max_archives==0）
// 经配置校验拒绝 ⇒ 400 且**不提交**（fail-closed）。
func TestHandleUpdate_ValidateLoggingRejects(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Logging.MaxSize = 10 // 合法枚举之外的跨字段关系：max_size>0 需 max_archives>=1
	cfg.Logging.MaxArchives = 0
	commits := 0
	var audits []string
	svc := New(Deps{
		Config: func() *config.Config { return cfg },
		Commit: func(*config.Config, bool) error { commits++; return nil },
		Audit:  func(_ context.Context, result, detail string) { audits = append(audits, result+"|"+detail) },
	})
	rec := httptest.NewRecorder()
	svc.HandleUpdate(rec, httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"log_level":"debug"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("ValidateLogging 失败应 400，got %d（%s）", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "max_archives") {
		t.Fatalf("应返回校验失败原因（max_archives）: %s", rec.Body.String())
	}
	if commits != 0 {
		t.Fatalf("校验失败不得提交新配置，commits=%d", commits)
	}
	if len(audits) != 1 || !strings.HasPrefix(audits[0], auditResultDenied+"|") {
		t.Fatalf("应记 denied 审计，got %v", audits)
	}
}

// TestHandleUpdate_NilAuditStillResponses：未注入 Audit 时拒绝路径仍正确回 400（审计 no-op）。
func TestHandleUpdate_NilAuditStillResponses(t *testing.T) {
	t.Parallel()
	svc := New(Deps{Config: config.Default})
	rec := httptest.NewRecorder()
	svc.HandleUpdate(rec, httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("空请求体应 400（Audit nil 不 panic），got %d", rec.Code)
	}
}
