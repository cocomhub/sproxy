// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestAssemblyInitializesDomainServices 锁定「装配根构造 Handlers 时必须初始化全部
// 域服务指针字段」。
//
// 为什么必须有这条门禁（2026-12-07 实测事故）：`chunkRepair` 字段声明后忘记在
// `Handlers{...}` 字面量里初始化 ⇒ 路由适配器把 nil 传给 `(*Service).Handler` ⇒
// `s.volSet` 解引用 panic ⇒ 被 recoverMiddleware 变成 500。
// **包内单测抓不到**（测试直接 `&Service{}`），只有 E2E 真实装配（TestRouteSmoke）能抓，
// 但那时已经是 CI 红。这条门禁在单测阶段就拦下同类问题。
func TestAssemblyInitializesDomainServices(t *testing.T) {
	t.Parallel()
	// 字段声明来自 deps.go（Handlers 的依赖分组），字面量来自 routes.go。
	// 分开读是必要的：routes.go 里同时有 RegisterRoutesOpts，其字段也会匹配同一规则
	// （WriteGuard/HubPersist 等是调用方可选项，不是域服务）。
	rawRoutes, err := os.ReadFile("routes.go")
	if err != nil {
		t.Fatalf("读 routes.go: %v", err)
	}
	// 需要构造期初始化的字段 = 路由适配器体内直接取用的域服务（`fn(h.<field>, ...)`）。
	//
	// 为什么不用「deps.go 里类型名以 Service 结尾」当判据：那会把后置 Set* 注入的域服务
	// （filesSvc / backendsSvc / trashSvc …）也算成必须构造期初始化 ⇒ 大面积误报。
	// 真正的判据是「路由适配器把它当接收者」——只有这些字段 nil 会立刻 panic 成 500。
	declared := map[string]bool{}
	fnRE := regexp.MustCompile(`fn\(h\.(\w+),`)
	for _, f := range mustGlob(t, "*.go") {
		raw, rerr := os.ReadFile(f)
		if rerr != nil {
			t.Fatalf("读 %s: %v", f, rerr)
		}
		for _, m := range fnRE.FindAllStringSubmatch(string(raw), -1) {
			declared[m[1]] = true
		}
	}
	if len(declared) == 0 {
		t.Fatal("未解析到任何域服务字段 —— 解析器失效（门禁假绿）")
	}
	routes := string(rawRoutes)
	start := strings.Index(routes, "h := &Handlers{")
	if start < 0 {
		t.Fatal("未找到 h := &Handlers{ 构造点")
	}
	// 字面量以「换行 + 一个 tab + }」结束（字段都是两个 tab 缩进）。
	end := strings.Index(routes[start:], "\n\t}")
	if end < 0 {
		t.Fatal("未找到 Handlers 字面量结束位置")
	}
	lit := routes[start : start+end]
	for name := range declared {
		if !strings.Contains(lit, "\t\t"+name+":") {
			t.Errorf("Handlers 字面量缺少域服务字段 %q 的初始化 ⇒ 该域路由会拿到 nil 并 panic（转 500）", name)
		}
	}
}

// mustGlob 返回当前目录下匹配的文件名（失败即致命）。
func mustGlob(t *testing.T, pattern string) []string {
	t.Helper()
	files, err := filepath.Glob(pattern)
	if err != nil || len(files) == 0 {
		t.Fatalf("glob %s: %v (files=%d)", pattern, err, len(files))
	}
	return files
}
