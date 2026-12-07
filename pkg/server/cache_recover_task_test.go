// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// cache_recover_task_test.go 钉住「awaiting_upload 周期补传已注册」（2026-12-04 用户裁定）。
//
// 背景：补传此前**只在进程启动时跑一轮** ⇒ 远端瞬时写失败后若长期不重启，条目会一直
// 滞留（本地占空间、远端缺数据）。现在注册为周期任务。

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/volumecache"

	"github.com/cocomhub/sproxy/pkg/server/scheduler"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestCacheRecoverTask_RegisteredWithInterval 周期任务必须注册成功且间隔符合裁定值。
func TestCacheRecoverTask_RegisteredWithInterval(t *testing.T) {
	t.Parallel()
	sch := scheduler.NewScheduler(testutil.DiscardLogger())
	h := &Handlers{scheduler: sch}
	// 无池（volumecache.Service 为零值）⇒ 注册仍应成功，Run 空转不 panic。
	registerCacheRecoverTask(h, &volumecache.Service{}, testutil.DiscardLogger())

	// 二次注册同名任务会报错 ⇒ 证明第一次确实注册进去了（scheduler 无导出查询 API）。
	err := sch.Register(scheduler.Task{
		Name:     "cache-recover",
		Interval: time.Minute,
		Run:      func(c context.Context) {},
	})
	if err == nil {
		t.Fatal("同名任务二次注册应报错（说明首次已注册）")
	}
}

// TestCacheRecoverInterval_Reasonable 间隔必须是正数且不过短（避免对远端持续施压）。
func TestCacheRecoverInterval_Reasonable(t *testing.T) {
	t.Parallel()
	if volumecache.CacheRecoverInterval <= 0 {
		t.Fatalf("周期必须为正, got %v", volumecache.CacheRecoverInterval)
	}
	if volumecache.CacheRecoverInterval < time.Minute {
		t.Fatalf("周期过短（会持续压远端）, got %v", volumecache.CacheRecoverInterval)
	}
}

// TestCacheRecoverTask_NilArgsNoPanic 装配缺项时必须安全返回（不得 panic）。
func TestCacheRecoverTask_NilArgsNoPanic(t *testing.T) {
	t.Parallel()
	registerCacheRecoverTask(nil, nil, nil)
	registerCacheRecoverTask(nil, nil, testutil.DiscardLogger())
	registerCacheRecoverTask(nil, &volumecache.Service{}, nil)
}

// TestCacheRecoverTask_WiredInRoutes **接线完整性**（防「定义了但没注册」）：
// `registerCacheRecoverTask` 必须在 `routes.go` 的装配路径里被真实调用。
//
// 为什么需要：单纯测注册函数本身，删掉调用点后测试**依然全绿**（变异实测确认）——
// 这正是本仓反复出现的「定义了没接线」缺陷形态（如 `PutHints.DeferVerify`）。
func TestCacheRecoverTask_WiredInRoutes(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("routes.go")
	if err != nil {
		t.Fatalf("读 routes.go: %v", err)
	}
	if !strings.Contains(string(src), "registerCacheRecoverTask(h, cachePools, log)") {
		t.Fatal("routes.go 装配路径必须调用 registerCacheRecoverTask（否则周期补传永不生效）")
	}
}
