// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// assembly_ratchet_test.go（R78）是**装配根瘦身棘轮**：`pkg/server`（装配层）
// 的文件数 / 行数 / `func (h *Handlers)` 方法数**只减不增**。
//
// 为什么需要它：拆包（docs/designs/2026-12-05-server-assembly-slimming.md）是
// 长期工程，分段实施。若没有棘轮，任何新功能都会「顺手」塞进装配根——拆出去的
// 收益被悄悄吃回去，而 CI 不会有任何反馈。棘轮把「不许回退」变成红灯。
//
// 纪律：**每拆完一个域就下调 assembly_budget.tsv 的对应数值**（并在该期 PR
// 说明里写清前后值）；确需上调必须在该文件追加理由行。

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// assemblyBudgetRow 是 assembly_budget.tsv 的一行。
type assemblyBudgetRow struct {
	metric string
	limit  int
	reason string
}

// TestAssemblyRootBudget 校验装配根规模不超过棘轮上限。
func TestAssemblyRootBudget(t *testing.T) {
	t.Parallel()
	root := repoRootFor(t)
	budgetPath := filepath.Join(root, "internal", "archcheck", "assembly_budget.tsv")
	rows, err := readAssemblyBudget(budgetPath)
	if err != nil {
		t.Fatalf("读取棘轮表失败: %v", err)
	}
	if len(rows) < 3 {
		t.Fatalf("棘轮表行数异常：%d（应含 files / lines / handler_methods 三行）", len(rows))
	}
	actual, err := measureAssemblyRoot(filepath.Join(root, "pkg", "server"))
	if err != nil {
		t.Fatalf("测量装配根失败: %v", err)
	}
	for _, r := range rows {
		got, ok := actual[r.metric]
		if !ok {
			t.Errorf("棘轮表出现未知指标 %q（可选：files / lines / handler_methods）", r.metric)
			continue
		}
		if got > r.limit {
			t.Errorf("装配根 %s = %d 超过棘轮上限 %d —— 装配层只做装配，新增域请放 pkg/server/<domain>（见 docs/designs/2026-12-05-server-assembly-slimming.md）；拆完某个域时须下调本上限", r.metric, got, r.limit)
		}
	}
	// 覆盖探针：装配根文件数不可能低于 5（否则测量逻辑坏了）。
	if actual["files"] < 5 {
		t.Fatalf("测量面异常：装配根只测到 %d 个文件", actual["files"])
	}
}

// readAssemblyBudget 解析棘轮表（跳过 # 注释与空行）。
func readAssemblyBudget(path string) ([]assemblyBudgetRow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var rows []assemblyBudgetRow
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		n, cerr := strconv.Atoi(strings.TrimSpace(parts[1]))
		if cerr != nil {
			return nil, cerr
		}
		reason := ""
		if len(parts) > 2 {
			reason = strings.TrimSpace(parts[2])
		}
		rows = append(rows, assemblyBudgetRow{metric: strings.TrimSpace(parts[0]), limit: n, reason: reason})
	}
	return rows, sc.Err()
}

// measureAssemblyRoot 统计 `pkg/server` 顶层（不含子目录）的非测试源码规模。
func measureAssemblyRoot(dir string) (map[string]int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files, lines, methods := 0, 0, 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		files++
		src, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
		if rerr != nil {
			return nil, rerr
		}
		text := string(src)
		lines += strings.Count(text, "\n")
		methods += strings.Count(text, "func (h *Handlers) ")
	}
	return map[string]int{"files": files, "lines": lines, "handler_methods": methods}, nil
}
