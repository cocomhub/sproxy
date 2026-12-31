// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestArchiveEndpoints_StrictRequestBodies 锁定云归档三入口（单任务 / 批量 / 组）请求体严格解析：
// 未知字段/尾部多余 JSON 不得静默忽略（归档参数/输出名/转存选项会静默丢失或改变）。
func TestArchiveEndpoints_StrictRequestBodies(t *testing.T) {
	t.Parallel()
	for _, variant := range []struct {
		name string
		body string
	}{
		{"unknown_field", `{"archive_name":"strict.tar.gz","bogus":1}`},
		{"trailing_json", `{"archive_name":"strict.tar.gz"}{"x":1}`},
	} {
		t.Run("ArchiveTask_"+variant.name, func(t *testing.T) {
			env := newArchiveEnv(t)
			rec := httptest.NewRecorder()
			env.svc.ArchiveTask(rec, archivePost(t, "/", "t1", variant.body), "alice")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("ArchiveTask %s: status=%d want 400 body=%s", variant.name, rec.Code, rec.Body.String())
			}
			if env.root != nil {
				if _, err := env.root.Stat("archive/strict.tar.gz"); err == nil {
					t.Fatalf("ArchiveTask %s: 非法请求不得产出归档", variant.name)
				}
			}
		})
		t.Run("ArchiveBatch_"+variant.name, func(t *testing.T) {
			svc := New(Deps{})
			rec := httptest.NewRecorder()
			body := `{"task_ids":["t1"],"archive_name":"strict.tar.gz"}`
			if variant.name == "unknown_field" {
				body = `{"task_ids":["t1"],"archive_name":"strict.tar.gz","bogus":1}`
			} else {
				body += `{"x":1}`
			}
			req := httptest.NewRequest(http.MethodPost, "/api/cloud/archive", strings.NewReader(body))
			if _, ok := svc.archiveBatchParse(rec, req); ok {
				t.Fatalf("ArchiveBatch %s: 必须拒绝非法请求体", variant.name)
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("ArchiveBatch %s: status=%d want 400", variant.name, rec.Code)
			}
		})
		t.Run("ArchiveGroup_"+variant.name, func(t *testing.T) {
			svc := New(Deps{})
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/cloud/groups/g1/archive", strings.NewReader(variant.body))
			if _, ok := svc.archiveGroupParseRequest(rec, req); ok {
				t.Fatalf("ArchiveGroup %s: 必须拒绝非法请求体", variant.name)
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("ArchiveGroup %s: status=%d want 400", variant.name, rec.Code)
			}
		})
	}
}
