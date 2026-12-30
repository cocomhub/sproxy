// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backupview

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestParseBackupRequest_RejectsMalformedPayloads 备份请求体必须是严格单一对象且
// exclude glob 必须合法：旧实现忽略未知字段/尾随 JSON，且非法 glob 在引擎侧被静默
// 当作不匹配（用户以为排除了却备份了全部文件）。
func TestParseBackupRequest_RejectsMalformedPayloads(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
	}{
		{"尾随 JSON", `{"target":"backup-vol"} {"target":"other"}`},
		{"未知字段", `{"target":"backup-vol","unknown":true}`},
		{"非法 exclude glob", `{"target":"backup-vol","exclude":["["]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/backup", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			if got, ok := ParseBackupRequest(rec, req); ok {
				t.Fatalf("非法请求体应拒绝，实际通过: %+v", got)
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("状态 = %d, want 400（body=%s）", rec.Code, rec.Body.String())
			}
			if rec.Body.Len() == 0 {
				t.Fatal("拒绝时应返回错误消息")
			}
		})
	}
	req := httptest.NewRequest(http.MethodPost, "/api/backup", strings.NewReader(`{"target":"backup-vol","exclude":["*.tmp"]}`))
	rec := httptest.NewRecorder()
	if got, ok := ParseBackupRequest(rec, req); !ok || got.Target != "backup-vol" || len(got.Exclude) != 1 {
		t.Fatalf("合法请求应通过: got=%+v ok=%v code=%d body=%s", got, ok, rec.Code, rec.Body.String())
	}
}
