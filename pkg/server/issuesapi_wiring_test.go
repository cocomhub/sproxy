// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// issuesapi_wiring_test.go 锁**装配根接线**：`Handlers.SetIssueCenter` 必须把
// 事项中枢 / 扫描器 / **业务审计回调**三件都发布到 `issuesapi.API` 上。
//
// 为什么要这一条（2026-12-05，P1 下放实测教训）：
// `TestIssuesAPI_AuditOnMutations` 随 `IssuesAPI` 搬到了 `pkg/server/issuesapi`，它测的是
// `API.SetAuditor` **自身**；把 `handlers.go` 里的 `SetAuditor(...)` 接线整段删掉，
// 该用例**依然全绿**（变异未命中）——「单测注册函数 ≠ 接线生效」。
//
// 本用例用**源码扫描**锁这条接线（行为式需要完整 Handlers + 真实审计器，成本远高于收益）。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// findRepoRootForIssuesWiring 从测试工作目录向上找到含 go.mod 的仓库根。
func findRepoRootForIssuesWiring(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, serr := os.Stat(filepath.Join(dir, "go.mod")); serr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("未找到仓库根（go.mod）")
		}
		dir = parent
	}
}

// TestSetIssueCenter_PublishesAuditor 装配根必须把审计回调接进 issuesapi。
func TestSetIssueCenter_PublishesAuditor(t *testing.T) {
	t.Parallel()
	root := findRepoRootForIssuesWiring(t)
	src, err := os.ReadFile(filepath.Join(root, "pkg", "server", "handlers.go"))
	if err != nil {
		t.Fatalf("读取 handlers.go: %v", err)
	}
	body := string(src)
	start := strings.Index(body, "func (h *Handlers) SetIssueCenter(")
	if start < 0 {
		t.Fatal("handlers.go 中找不到 SetIssueCenter")
	}
	// 取函数体：从函数头到此后的第一个行首 "}"（该函数体不含嵌套顶格大括号）。
	rest := body[start:]
	before, _, ok := strings.Cut(rest, "\n}\n")
	if !ok {
		t.Fatal("SetIssueCenter 函数体解析失败")
	}
	fn := before

	// 三件必须发布：中心、扫描器、审计回调。
	for _, want := range []string{
		"SetCenter(",
		"SetScanner(",
		"SetAuditor(",
	} {
		if !strings.Contains(fn, want) {
			t.Errorf("SetIssueCenter 未发布 %s —— issuesapi 的该能力在真实请求路径上不生效（本用例锁接线，而非单测注册函数本身）", want)
		}
	}
}
