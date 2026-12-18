// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// issues_kind_label_gate_test.go 是**事项枚举展示**的漂移门禁（**R83**，2026-12-04）：
//
// 后端 `pkg/server/issues` 的 Kind 常量是 `/api/issues` 的 `kind` 取值；前端必须把它们
// 翻成中文（`web/static/v2/issue-labels.js` 的映射）。两处不同步的后果分两种：
//   - 新增 Kind 未登记 ⇒ 界面直接显示 `blob_xxx_missing` 这类内部词汇（用户看不懂）；
//   - 映射里有后端已删的 Kind ⇒ 死词条（无害但说明表在漂移）。
//
// 判据（双向）：
//   - 每个后端 Kind 取值都必须出现在前端映射的键里；
//   - 前端映射的每个键都必须仍是后端 Kind（防陈旧登记）。
//
// 扫描面下限：必须解析出 ≥ 8 个 Kind（防止正则失效后「零命中即通过」）。

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// issuesKindDeclRe 匹配 `KindXxx Kind = "value"` 形式的常量声明。
var issuesKindDeclRe = regexp.MustCompile(`Kind\w+\s+Kind\s*=\s*"([a-z0-9_]+)"`)

// issueLabelKeyRe 匹配 issue-labels.js 的 KIND_LABELS 映射键（缩进 + `key: '中文'`）。
var issueLabelKeyRe = regexp.MustCompile(`(?m)^\s{4}([a-z][a-z0-9_]*):\s*'`)

// TestIssuesKindLabelsCoverBackendKinds 双向校验事项 Kind ↔ 前端中文映射。
func TestIssuesKindLabelsCoverBackendKinds(t *testing.T) {
	t.Parallel()
	repo := moduleRoot(t)

	backend := readFileOrFail(t, filepath.Join(repo, "pkg", "server", "issues", "issues.go"))
	kinds := map[string]bool{}
	for _, m := range issuesKindDeclRe.FindAllStringSubmatch(backend, -1) {
		kinds[m[1]] = true
	}
	if len(kinds) < 8 {
		t.Fatalf("扫描面异常：只解析到 %d 个 Kind（正则失效？）", len(kinds))
	}

	jsPath := filepath.Join(repo, "web", "static", "v2", "issue-labels.js")
	js := readFileOrFail(t, jsPath)
	section := kindLabelsSection(t, js)
	labels := map[string]bool{}
	for _, m := range issueLabelKeyRe.FindAllStringSubmatch(section, -1) {
		labels[m[1]] = true
	}
	if len(labels) < 8 {
		t.Fatalf("扫描面异常：issue-labels.js 只解析到 %d 个映射键", len(labels))
	}

	var missing, stale []string
	for k := range kinds {
		if !labels[k] {
			missing = append(missing, k)
		}
	}
	for k := range labels {
		if !kinds[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	if len(missing) > 0 {
		t.Fatalf("新增事项 Kind 未登记中文展示（界面会显示机器值）: %v\n"+
			"处置：在 %s 的 KIND_LABELS 补中文，并在 web/static/v2/i18n.js 词典补英文", missing, jsPath)
	}
	if len(stale) > 0 {
		t.Fatalf("issue-labels.js 登记了后端已不存在的 Kind（陈旧登记）: %v", stale)
	}
}

// kindLabelsSection 截取 `var KIND_LABELS = { … };` 段（避免把 STATUS_LABELS 的键算进来）。
func kindLabelsSection(t *testing.T, js string) string {
	t.Helper()
	start := strings.Index(js, "var KIND_LABELS = {")
	if start < 0 {
		t.Fatal("issue-labels.js 缺 KIND_LABELS 映射")
	}
	end := strings.Index(js[start:], "};")
	if end < 0 {
		t.Fatal("issue-labels.js 的 KIND_LABELS 未闭合")
	}
	return js[start : start+end]
}

// readFileOrFail 读文件（失败即 Fatal）。
func readFileOrFail(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s: %v", path, err)
	}
	return string(b)
}
