// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
)

// TestConfig_UpdateLogFailureDoesNotApplyStorageLimit 配置更新必须全有或全无：
// 日志管线拒绝导致整次 PUT 返回 400 时，max_storage_bytes 副作用不得已经生效。
func TestConfig_UpdateLogFailureDoesNotApplyStorageLimit(t *testing.T) {
	t.Parallel()
	url, cfgPtr, h := newTestServerWithAllRoutesAndHandlers(t, nil)
	h.logManager = logManagerHolder{outer: rejectAllLogManager{}}
	sm := capacity.NewStorageManager(t.TempDir(), 1024, nil, testLogger())
	t.Cleanup(sm.Stop)
	h.storageMgr = sm
	gp := quota.NewPool(1024)
	h.globalPool = gp

	req, err := http.NewRequest(http.MethodPut, url+"/api/config",
		strings.NewReader(`{"log_file":"/nonexistent/dir/x.log","max_storage_bytes":2048}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(headerContentType, contentTypeJSON)
	resp, err := testHTTPClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("日志管线拒绝应 400，got %d", resp.StatusCode)
	}
	if got := sm.MaxBytes(); got != 1024 {
		t.Fatalf("失败配置更新不得应用 storageMgr 上限：got %d want 1024", got)
	}
	if got := gp.MaxBytes(); got != 1024 {
		t.Fatalf("失败配置更新不得应用 globalPool 上限：got %d want 1024", got)
	}
	if got := cfgPtr.Load().MaxStorageBytes; got != 0 {
		t.Fatalf("失败配置更新不得提交 cfg.MaxStorageBytes：got %d want 0", got)
	}
}
