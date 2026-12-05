// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// contract_fields_in_api_gate_test.go：**契约页登记的字段必须也出现在端点文档页**（R82）。
//
// 背景（2026-12-04）：`docs/success-contracts.md`（写面）与 `docs/read-contracts.md`（读面）
// 是「跨端点的契约汇总」，而 `docs/api.md` 是「按端点的参考」。两者会分叉：
//
//	在契约页新增了 `xxx_known` / `truncated` / `partial_reasons`，
//	但**端点章节**里没写 ⇒ 只看 api.md 的人以为该响应只有原字段（= 契约页白写）。
//
// 判据：契约页**表格行**里以反引号登记的字段名，必须同样出现在 `docs/api.md`（反引号或 JSON 键形态）。
// 只取表格行：正文里反引号包的常是内部变量名（如 `overwrote`），不是响应字段。
// 例外登记 `contractFieldsAPIFree`（必须写理由）。

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// contractDocsForAPIGate 是「契约汇总页」；这些页表格上的字段必须出现在端点参考页。
var contractDocsForAPIGate = []string{
	"docs/success-contracts.md",
	"docs/read-contracts.md",
}

// contractFieldRefRe 抽取契约页里以反引号包起来的字段名（小写标识符）。
var contractFieldRefRe = regexp.MustCompile("`([a-z][a-z0-9_]*)`")

// contractFieldsAPIFree 是「允许只在契约页出现」的字段白名单（必须写理由）。
var contractFieldsAPIFree = map[string]string{}

// contractTableText 只保留以 `|` 开头的表格行（契约表的字段列都在这里）。
func contractTableText(doc string) string {
	nl := string(rune(10))
	var b strings.Builder
	for _, ln := range strings.Split(doc, nl) {
		if strings.HasPrefix(strings.TrimSpace(ln), "|") {
			b.WriteString(ln)
			b.WriteString(nl)
		}
	}
	return b.String()
}

// TestContractFields_AlsoInAPIReference 契约页字段必须也出现在 docs/api.md。
func TestContractFields_AlsoInAPIReference(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)

	apiRaw, err := os.ReadFile(filepath.Join(root, "docs", "api.md"))
	if err != nil {
		t.Fatalf("读取 docs/api.md: %v", err)
	}
	apiDoc := string(apiRaw)

	var missing []string
	seen := map[string]bool{}
	checked := 0
	for _, doc := range contractDocsForAPIGate {
		raw, rerr := os.ReadFile(filepath.Join(root, filepath.FromSlash(doc)))
		if rerr != nil {
			t.Fatalf("读取 %s: %v", doc, rerr)
		}
		for _, m := range contractFieldRefRe.FindAllStringSubmatch(contractTableText(string(raw)), -1) {
			f := m[1]
			if seen[f] {
				continue
			}
			seen[f] = true
			if _, free := contractFieldsAPIFree[f]; free {
				continue
			}
			checked++
			if strings.Contains(apiDoc, "`"+f+"`") || strings.Contains(apiDoc, `"`+f+`"`) {
				continue
			}
			missing = append(missing, doc+" → "+f)
		}
	}
	if checked < 8 {
		t.Fatalf("从契约页抽到的字段过少（%d），解析可能失效", checked)
	}
	if len(missing) == 0 {
		return
	}
	sort.Strings(missing)
	t.Fatalf("契约页登记、但 `docs/api.md` 的端点章节没写这些字段（只看端点文档的人会漏掉）：\n  %s\n"+
		"改法：在对应端点小节补该字段的语义；确属「不该在端点页出现」的，写进 contractFieldsAPIFree 并注明理由。",
		strings.Join(missing, "\n  "))
}

// TestContractFieldsAPIGate_SelfTest 门禁自测（合成样本）。
func TestContractFieldsAPIGate_SelfTest(t *testing.T) {
	t.Parallel()
	nl := string(rune(10))
	contract := "正文里的 `overwrote` 不该被当成字段" + nl +
		"| `GET /api/x` | `partial` / `failed_volumes` | 说明 |" + nl
	table := contractTableText(contract)
	if strings.Contains(table, "overwrote") {
		t.Fatal("正文（非表格行）不应进入待检集合")
	}
	fields := []string{}
	for _, m := range contractFieldRefRe.FindAllStringSubmatch(table, -1) {
		fields = append(fields, m[1])
	}
	if len(fields) != 2 || fields[0] != "partial" || fields[1] != "failed_volumes" {
		t.Fatalf("应抽出 partial/failed_volumes，got %v", fields)
	}
	// 被接受的 api.md 形态（反引号 / JSON 键）。
	for _, api := range []string{"`partial`", `"partial": true`} {
		ok := strings.Contains(api, "`partial`") || strings.Contains(api, `"partial"`)
		if !ok {
			t.Fatalf("应接受形态：%s", api)
		}
	}
}
