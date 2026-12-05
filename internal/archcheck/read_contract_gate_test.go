// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// read_contract_gate_test.go：**读面契约必须两端都在线**（R78）。
//
// 背景（2026-12-04）：`docs/read-contracts.md` 登记了「结果不完整」的机器字段
// （`partial` / `truncated` / `failed_volumes` / `partial_reasons` / `usage_known` …）。
// 这类字段会以两种方式失效，两种都**不会报错**：
//
//	① 后端不再产出（字段被删/改名）⇒ 前端读到 undefined，永远不提示；
//	② 前端不再消费（提示调用被删）⇒ 后端白算，用户照旧看到「就当这么多」。
//
// 手工复查不可靠（本轮已三次出现「只测 helper、调用点被删仍绿」）。判据：
// 文档里登记的每个字段，**必须**在 Go 侧以 `json:"<name>"` 形式存在，且**必须**出现在
// `web/static/v2/*.js` 里（= 前端真的在消费）。例外（响应头 / CLI-only）登记在
// `readContractNonJSON` 并写明理由。

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// readContractDoc 是读面契约的权威文档（登记「结果不完整」字段的表）。
const readContractDoc = "docs/read-contracts.md"

// readContractRowRe 匹配契约表的行：`| \`GET /api/...\` | <字段列> | ...`。
var readContractRowRe = regexp.MustCompile(`(?m)^\|\s*` + "`" + `GET [^` + "`" + `]+` + "`" + `\s*\|([^|]*)\|`)

// backtickNameRe 抽取反引号里的标识符（字段名）。
var backtickNameRe = regexp.MustCompile("`([a-z][a-z0-9_]*)`")

// readContractNonJSON 是**不要求有 json tag** 的字段白名单（必须写理由）：响应头、CLI-only 等。
var readContractNonJSON = map[string]string{}

// TestReadContract_FieldsConsumedInFrontend 文档登记的读面字段必须「后端有 json tag + 前端有消费」。
func TestReadContract_FieldsConsumedInFrontend(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)

	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(readContractDoc)))
	if err != nil {
		t.Fatalf("读取 %s: %v（文档被删/改名？同步更新 readContractDoc）", readContractDoc, err)
	}
	fields := readContractFields(string(raw))
	if len(fields) < 4 {
		t.Fatalf("从 %s 抽到的字段过少（%d），表格格式可能变了", readContractDoc, len(fields))
	}

	jsonTags := goJSONTags(t, root)
	jsSource := v2JSSource(t, root)

	var notInBackend, notInFrontend []string
	for _, f := range fields {
		if _, exempt := readContractNonJSON[f]; exempt {
			continue // 白名单项（响应头/CLI-only）由各自用例断言
		}
		// ① 后端必须真的以该 json tag 产出（改名/删除 ⇒ 红；否则门禁会被「改名」绕过）。
		if !jsonTags[f] {
			notInBackend = append(notInBackend, f)
			continue
		}
		// ② 前端必须真的消费（属性式 `.field` 或索引式 `['field']`）。
		if !frontendConsumes(jsSource, f) {
			notInFrontend = append(notInFrontend, f)
		}
	}
	if len(notInBackend) > 0 {
		t.Fatalf("文档登记但后端**没有** json tag（字段被删/改名）：%v\n"+
			"改法：恢复该字段，或同步更新 %s。", notInBackend, readContractDoc)
	}
	if len(notInFrontend) > 0 {
		t.Fatalf("这些读面字段后端在产出、但前端**没有消费**（提示调用被删？用户会照旧看到「就这么多」）：\n  %s\n"+
			"改法：在对应视图里按字段提示；确属「仅 API 消费」的，写进 readContractNonJSON 并注明消费方。",
			strings.Join(notInFrontend, "\n  "))
	}
}

// frontendConsumes 报告 JS 源码是否消费该字段（属性式或索引式；相似前缀不算）。
func frontendConsumes(js, field string) bool {
	attr := regexp.MustCompile(`\.` + regexp.QuoteMeta(field) + `\b`)
	if attr.MatchString(js) {
		return true
	}
	idx := regexp.MustCompile(`\[['"]` + regexp.QuoteMeta(field) + `['"]\]`)
	return idx.MatchString(js)
}

// readContractFields 从契约表抽出字段名集合。
func readContractFields(doc string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range readContractRowRe.FindAllStringSubmatch(doc, -1) {
		for _, f := range backtickNameRe.FindAllStringSubmatch(m[1], -1) {
			name := f[1]
			if seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// goJSONTags 收集 pkg/** 下所有 `json:"<name>"` 的字段名。
func goJSONTags(t *testing.T, root string) map[string]bool {
	t.Helper()
	re := regexp.MustCompile(`json:"([a-z][a-z0-9_]*)[,"]`)
	out := map[string]bool{}
	err := filepath.WalkDir(filepath.Join(root, "pkg"), func(path string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		for _, m := range re.FindAllStringSubmatch(string(data), -1) {
			out[m[1]] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫描 Go json tag: %v", err)
	}
	if len(out) < 100 {
		t.Fatalf("扫描面过窄（只找到 %d 个 json 字段，下限 100）—— 门禁失效", len(out))
	}
	return out
}

// v2JSSource 拼接全部 v2 视图 JS（不含 *.test.js）。
func v2JSSource(t *testing.T, root string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(root, "web", "static", "v2", "*.js"))
	if err != nil {
		t.Fatalf("Glob v2 js: %v", err)
	}
	var b strings.Builder
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, ".test.js") {
			continue
		}
		data, rerr := os.ReadFile(f)
		if rerr != nil {
			t.Fatalf("读取 %s: %v", f, rerr)
		}
		b.Write(data)
		n++
	}
	if n < 20 {
		t.Fatalf("扫描面过窄（只读到 %d 个 v2 JS，下限 20）—— 门禁失效", n)
	}
	return b.String()
}

// TestReadContractGate_SelfTest 门禁自测（合成样本）：证明抽取与匹配都有效。
func TestReadContractGate_SelfTest(t *testing.T) {
	t.Parallel()
	doc := "" +
		"| 端点 | 字段 | 语义 |\n" +
		"| --- | --- | --- |\n" +
		"| `GET /api/x` | `partial` / `failed_volumes` | 读不到 |\n" +
		"| `GET /api/y` | 响应头 `X-Audit-Partial` | 流式 |\n"
	got := readContractFields(doc)
	want := map[string]bool{"partial": true, "failed_volumes": true}
	if len(got) != len(want) {
		t.Fatalf("抽取字段 = %v，期望 %v", got, want)
	}
	for _, f := range got {
		if !want[f] {
			t.Fatalf("抽到非预期字段 %q（响应头不应被当成 json 字段名）", f)
		}
	}
	// 前端匹配：属性式 / 索引式都算消费；相似前缀不算。
	if !frontendConsumes("if (p.partial) {}", "partial") {
		t.Fatal("应匹配 .partial")
	}
	if !frontendConsumes("var f = p['failed_volumes'];", "failed_volumes") {
		t.Fatal("应匹配 ['failed_volumes']")
	}
	if frontendConsumes("var q = p.partial_size;", "partial") {
		t.Fatal("不应把 partial_size 当成 partial 的消费")
	}
	if frontendConsumes("var q = p.usage_known_x;", "usage_known") {
		t.Fatal("不应把 usage_known_x 当成 usage_known 的消费")
	}
}
