// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package notify

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

// failingAuditNotifier 发送必失败（用于审计结果断言）。
type failingAuditNotifier struct{}

func (failingAuditNotifier) Name() string { return "boom" }
func (failingAuditNotifier) Send(context.Context, NotifyMessage) error {
	return errors.New("send failed")
}

// TestNotifyTestHandler_AuditResultErrorOnSendFailure 锁定渠道自检发送失败时审计必须记 error：
// 旧实现无论发送成败恒记 notify_test result=success（审计说谎，无法追溯失败的自检）。
func TestNotifyTestHandler_AuditResultErrorOnSendFailure(t *testing.T) {
	t.Parallel()
	nc := NewNotifyCenter(config.NotifyConfig{}, nil)
	defer nc.Close()
	if !nc.Register(failingAuditNotifier{}) {
		t.Fatal("注册 fake channel 失败")
	}
	var audits []Record
	svc := &Service{center: nc}
	svc.SetLogger(nil)
	svc.SetEventSink(func(_ context.Context, evt Record) { audits = append(audits, evt) })

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/notify/test?channel=boom", nil)
	svc.NotifyTestHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(audits) != 1 {
		t.Fatalf("应记 1 条审计, got %d", len(audits))
	}
	if audits[0].Result != auditResultError {
		t.Fatalf("渠道发送失败时审计 result 必须为 error, got %+v", audits[0])
	}
}
