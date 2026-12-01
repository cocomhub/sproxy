// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cloud"
)

// TestCloudDeleteAuditDetail 锁定删除审计的**取证摘要**（2026-12-01 用户实测提问：
// 「任务删了，文件最后在哪、保存了吗」——审计必须能回答，而不是只记成功/失败）。
func TestCloudDeleteAuditDetail(t *testing.T) {
	t.Parallel()
	withTransfer := &cloud.CloudTask{
		Filename: "a.bin", TotalSize: 12345, Status: "completed",
		Transfer: &cloud.TransferSpec{Volume: "baidu", Path: "jav/x/a.bin"},
	}
	d := cloudDeleteAuditDetail(withTransfer)
	var got map[string]any
	if err := json.Unmarshal([]byte(d), &got); err != nil {
		t.Fatalf("审计 detail 必须是 JSON: %v (%q)", err, d)
	}
	if got["transfer"] != "baidu:jav/x/a.bin" || got["saved_in_volume"] != true {
		t.Fatalf("必须记录转存目标并标明卷内仍有副本: %v", got)
	}
	if got["file"] != "a.bin" || got["status"] != "completed" {
		t.Fatalf("缺少取证字段: %v", got)
	}

	// 无转存（只落 cloud 桶）⇒ 明确 saved_in_volume=false：删除后文件不存在于任何卷。
	noTransfer := &cloud.CloudTask{Filename: "b.bin", Status: "completed"}
	d2 := cloudDeleteAuditDetail(noTransfer)
	if !strings.Contains(d2, `"saved_in_volume":false`) {
		t.Fatalf("无转存必须明确未保存到卷，got %s", d2)
	}
	if cloudDeleteAuditDetail(nil) != "" {
		t.Fatal("nil 任务应返回空 detail")
	}
}

// TestDeleteTask_AuditCarriesEvidence 锁定**接线**：删除 handler 必须把取证摘要写进审计
// （只测纯函数抓不到"没接线"）。
func TestDeleteTask_AuditCarriesEvidence(t *testing.T) {
	t.Parallel()
	audit := &stubAudit{}
	tasks := &stubTasks{tasks: map[string]*cloud.CloudTask{
		"t1": {ID: "t1", Filename: "keep.bin", Status: "completed", TotalSize: 7,
			Transfer: &cloud.TransferSpec{Volume: "baidu", Path: "jav/keep.bin"}},
	}}
	svc := New(Deps{Tasks: tasks, Audit: audit})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/cloud/tasks/t1", nil)
	req.SetPathValue("id", "t1")
	svc.DeleteTask(rec, req, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("删除应成功，got %d %s", rec.Code, rec.Body.String())
	}
	var found *auditCall
	for i := range audit.calls {
		if audit.calls[i].action == "cloud_delete" && audit.calls[i].result == auditResultSuccess {
			found = &audit.calls[i]
		}
	}
	if found == nil {
		t.Fatalf("必须记录 cloud_delete 审计，calls=%+v", audit.calls)
	}
	if !strings.Contains(found.detail, "baidu:jav/keep.bin") || !strings.Contains(found.detail, `"saved_in_volume":true`) {
		t.Fatalf("删除审计必须带转存目标与保存状态，got %q", found.detail)
	}
}
