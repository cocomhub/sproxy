// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// audit_partial_test.go 钉住读面契约：**审计历史读取失败必须标 partial**（2026-12-04）。
//
// 背景：`readAuditHot` / `readAuditCold` 失败时只 `auditWarn` 后返回 nil ⇒ `/api/audit`
// 回 200 + 更短的 events，与「当时真的没发生这些事件」无法区分。审计场景尤其危险
// —— 少一段历史会被当成「没做过」。

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"

	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/server/auditview"
)

// failingListFS 让列举恒失败（模拟归档卷不可达 / 权限拒绝）。
//
// 内嵌一个**真实的空 LocalFS**：只覆盖 ListDir（失败），其余方法仍可用 —— 否则内嵌 nil
// 接口会让被测函数在「列举之外的第一次调用」上 panic，掩盖真正的失败路径。
type failingListFS struct {
	syncpkg.FS
}

func (f failingListFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) {
	return nil, errors.New("archive unreachable")
}

func newFailingListFS(t *testing.T) failingListFS {
	t.Helper()
	return failingListFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
}

// TestReadAuditColdFrom_ReportsDegradedWhenFSFails 冷段读取失败 ⇒ 返回 degraded 原因
// （调用方据此置 partial；不得静默返回空历史）。
func TestReadAuditColdFrom_ReportsDegradedWhenFSFails(t *testing.T) {
	t.Parallel()
	warn := func(string, error) {}
	for _, newestFirst := range []bool{true, false} {
		entries, degraded := auditview.ReadColdFrom(context.Background(), newFailingListFS(t),
			audit.EntryFilter{}, auditview.ColdRead{Limit: 10, NewestFirst: newestFirst}, warn)
		if len(entries) != 0 {
			t.Fatalf("读取失败不应返回条目（newestFirst=%v）: %+v", newestFirst, entries)
		}
		if len(degraded) == 0 {
			t.Fatalf("冷段读取失败必须给出 degraded 原因（newestFirst=%v），否则「读不到」= 「没有」", newestFirst)
		}
		if !strings.Contains(degraded[0], "冷段") {
			t.Fatalf("原因应点名冷段: %q", degraded[0])
		}
	}
}

// TestAuditHandler_CallSiteExposesPartial 调用点断言：列表响应必须把 degraded 变成响应字段。
func TestAuditHandler_CallSiteExposesPartial(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("auditview/handlers.go")
	if err != nil {
		t.Fatalf("读 auditview/handlers.go: %v", err)
	}
	src := string(raw)
	for _, needle := range []string{
		"events, degraded := s.ReadEvents(",
		"Partial: len(degraded) > 0, PartialReasons: degraded,",
		`w.Header().Set("X-Audit-Partial", "1")`, // 导出是流式数组 ⇒ 用响应头标注
	} {
		if !strings.Contains(src, needle) {
			t.Fatalf("auditview/handlers.go 缺少：%s（读面契约要求显式标注不完整）", needle)
		}
	}
}
