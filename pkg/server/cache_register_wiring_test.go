// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"os"
	"strings"
	"testing"
)

// TestRegisterRoutes_InstallsReachabilityJudge 是**接线守卫**（函数级测试测不出「没被调用」）。
//
// 判据：`routes.go` 里必须有一行**非注释**的 `h.InstallCacheReachability()`，且位置在
// `h.handler = h.recoverMiddleware(` 之后（此时路由/解析器装配完成）。
func TestRegisterRoutes_InstallsReachabilityJudge(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("routes.go")
	if err != nil {
		t.Fatalf("读 routes.go: %v", err)
	}
	lines := strings.Split(string(src), "\n")
	handlerLine, callLine := -1, -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			continue // 注释里的同名 token 不算接线
		}
		if strings.HasPrefix(trimmed, "h.handler = h.recoverMiddleware(") {
			handlerLine = i
		}
		if trimmed == "h.cacheWiring.InstallCacheReachability()" {
			callLine = i
		}
	}
	if callLine < 0 {
		t.Fatal("routes.go 中缺少非注释的 h.InstallCacheReachability()（判定不会被注入 ⇒ 淘汰永远按 LRU）")
	}
	if handlerLine >= 0 && callLine < handlerLine {
		t.Fatal("installCacheReachability 必须在 h.handler 装配之后调用（否则解析器可能还没就绪）")
	}
}
