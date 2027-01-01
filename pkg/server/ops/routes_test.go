// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

// routes_test.go 锁定用量/配额域的**路由表**（Phase 6 判据 52：域自带 Routes() 是单一声明点）。
//
// 四个载体各一条 GET；分类必须与迁移前逐字一致（`/quota` 与 `/du` 是 ClassReader 只读用户面，
// `/stats` 与 `/usage/report` 是 ClassAuth）—— 改分类 ⇒ 放宽/收紧鉴权，diff 必须可见。
//
// 同时覆盖「nil 接收者 / 零值 Deps」的 nil 安全访问器（各 accessor 的 nil 分支决定了
// 未装配时是「降级空结果」还是「panic」）。

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/router"
)

// TestRoutes_TableShape 锁定四个载体的路由表：路径/方法/两端分类逐字。
func TestRoutes_TableShape(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		routes   []router.Route[http.HandlerFunc]
		wantPath string
		wantSrv  router.Class
	}{
		{"QuotaView", (&QuotaView{}).Routes(), "/quota", router.ClassReader},
		{"Du", (&Du{}).Routes(), "/du", router.ClassReader},
		{"StatsView", (&StatsView{}).Routes(), "/stats", router.ClassAuth},
		{"UsageReport", (&UsageReport{}).Routes(), "/usage/report", router.ClassAuth},
	}
	for _, tc := range cases {
		if len(tc.routes) != 1 {
			t.Errorf("%s：路由数 = %d，want 1", tc.name, len(tc.routes))
			continue
		}
		rt := tc.routes[0]
		if rt.Method != "GET" || rt.Path != tc.wantPath {
			t.Errorf("%s：路由 = %s %s，want GET %s", tc.name, rt.Method, rt.Path, tc.wantPath)
		}
		if rt.Server != tc.wantSrv {
			t.Errorf("%s：Server 分类 = %q，want %q（迁移不得改分类）", tc.name, rt.Server, tc.wantSrv)
		}
		if rt.Local != router.ClassTunnel {
			t.Errorf("%s：Local 分类 = %q，want tunnel", tc.name, rt.Local)
		}
		if rt.H == nil {
			t.Errorf("%s：handler 为 nil", tc.name)
		}
	}
}

// TestServices_NilReceiverSafe 锁定 nil 接收者：零值/未装配载体调用端点**不得 panic**
// （降级为空结果或 4xx/5xx 响应）。
func TestServices_NilReceiverSafe(t *testing.T) {
	t.Parallel()
	get := func(h http.HandlerFunc, path string) int {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code
	}

	var qv *QuotaView
	if code := get(qv.HandleQuota, "/api/quota"); code != http.StatusOK {
		t.Errorf("nil QuotaView 应降级为空配额视图 200，got %d", code)
	}

	var d *Du
	// nil Du：tenantFor 返回 nil ⇒ 400「无效的文件路径」（不 panic）。
	if code := get(d.HandleDu, "/api/du"); code != http.StatusBadRequest {
		t.Errorf("nil Du 应 400（租户不可用），got %d", code)
	}

	var sv *StatsView
	// nil StatsView：config 为 nil ⇒ 走默认分支（不 panic，200 + 空统计）。
	if code := get(sv.HandleStats, "/api/stats"); code != http.StatusOK {
		t.Errorf("nil StatsView 应 200（无配置快照时仍可返回空统计），got %d", code)
	}

	var u *UsageReport
	// nil UsageReport：store() == nil ⇒ 400「usage 未启用」（与未启用语义一致）。
	if code := get(u.HandleReport, "/api/usage/report"); code != http.StatusBadRequest {
		t.Errorf("nil UsageReport 应 400（usage 未启用），got %d", code)
	}
}

// TestAccessors_NilSafe 直接锁各 accessor 的 nil 分支（零值 Deps 与 nil 接收者）：
// 未注入回调时必须返回零值（降级）而不是 panic。
func TestAccessors_NilSafe(t *testing.T) {
	t.Parallel()
	var d *Du
	if d.log() == nil {
		t.Error("Du.log() 不得返回 nil（应回落 slog.Default）")
	}
	if d.tenantFor("a") != nil || d.defaultVolumeAllows("a") || d.hasLocalRoot("a", "v") {
		t.Error("nil Du 的回调访问器应返回零值")
	}
	if _, ok := d.locateForRead("a", "r", ""); ok {
		t.Error("nil Du.locateForRead 应 false")
	}
	if _, ok := d.externalVolumeByName("a", "v"); ok {
		t.Error("nil Du.externalVolumeByName 应 false")
	}
	if _, ok := d.externalFS("v"); ok {
		t.Error("nil Du.externalFS 应 false")
	}

	var qv *QuotaView
	if qv.FederatedUserQuota("alice").Owner != "alice" {
		t.Error("nil QuotaView 应返回带 owner 的空视图")
	}
	if qv.quotaLayer("alice", "v") != nil {
		t.Error("nil QuotaView.quotaLayer 应 nil")
	}

	var sv *StatsView
	if sv.log() == nil || sv.logger() == nil {
		t.Error("StatsView.log()/logger() 都应非 nil（nil → slog.Default 归一化）")
	}
	if sv.config() != nil || sv.metrics() != nil || sv.tenantFor("a") != nil {
		t.Error("nil StatsView 的访问器应返回零值")
	}
	if sv.globalRoot() != nil || sv.globalPool() != nil || sv.storageMgr() != nil || sv.quotaFor("a") != nil {
		t.Error("nil StatsView 的池/管理器访问器应返回零值")
	}
	if sv.defaultVolumeRoot(nil) != "" {
		t.Error("nil 配置应返回空默认卷根")
	}

	var u *UsageReport
	if u.store() != nil || u.isAdmin("a") || u.now().IsZero() || u.listTenantIDs() != nil {
		t.Error("nil UsageReport 的访问器应返回零值/当前时间")
	}
	if got := u.Reports("a", false, "2026-01-01", "2026-01-02"); len(got) != 0 {
		t.Errorf("nil UsageReport.Reports 应空切片，got %v", got)
	}
}
