// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// read_contract_gate_test.go：**读面契约必须两端都在线**（R78）。
//
// 同文件另含 **R80**（反向判据）：代码新增「不完整/未知」字段（`*_known`/`partial`/
// `truncated`/`skipped`/`has_quota`…）必须登记到 `docs/read-contracts.md`，否则读者不知道
// 它存在（下一个人会再造一个同义字段）。两号登记在 `docs/gates.md`（R78/R80 同文件）。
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
	"sort"
	"strings"
	"testing"
)

// readContractDoc 是读面契约的权威文档（登记「结果不完整」字段的表）。
const readContractDoc = "docs/read-contracts.md"

// readContractRowRe 匹配契约表的行：`| \`GET /api/...\` | <字段列> | ...`。
var readContractRowRe = regexp.MustCompile(`(?m)^\|\s*` + "`" + `GET [^` + "`" + `]+` + "`" + `\s*\|([^|]*)\|`)

// backtickNameRe 抽取反引号里的标识符（字段名）。
var backtickNameRe = regexp.MustCompile("`([a-z][a-z0-9_]*)`")

// incompletenessFieldRe 匹配「表达结果不完整/未知」的 json 字段名（R78 的**反向**判据）。
// incompletenessFieldRe 匹配「结果不完整 / 不确定运行」类字段。
//
// `concurrent`（2026-12-04 补）：服务端 busy 时返回的空报告（`total:0` + 全空列表）
// 与「真的跑完且没问题」**数据同形** ⇒ 它是「本次没跑」的唯一机器可判定信号，
// 必须登记到 `docs/read-contracts.md`（并由 R78 强制有前端消费方）。
var incompletenessFieldRe = regexp.MustCompile(`^(?:partial|partial_reasons|truncated|failed_[a-z_]+|[a-z_]*_known|has_quota|skipped|concurrent)$`)

// TestReadContract_IncompletenessFieldsDocumented 代码里新增「不完整/未知」字段必须登记到读面文档。
//
// 为什么反向也要有：R78 只保证「文档登记的字段两端在线」；但如果**代码里新加了一个
// `xxx_known` / `partial` 却没登记**，读者根本不知道它存在（下一个人会再造一个同义字段）。
func TestReadContract_IncompletenessFieldsDocumented(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	jsonTags := goJSONTags(t, root)

	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(readContractDoc)))
	if err != nil {
		t.Fatalf("读取 %s: %v", readContractDoc, err)
	}
	doc := string(raw)

	var missing []string
	for tag := range jsonTags {
		if !incompletenessFieldRe.MatchString(tag) {
			continue
		}
		if !strings.Contains(doc, "`"+tag+"`") {
			missing = append(missing, tag)
		}
	}
	if len(missing) == 0 {
		return
	}
	sort.Strings(missing)
	t.Fatalf("%s 未登记这些「结果不完整/未知」字段：%v\n"+
		"改法：在读面契约表加一行（端点 / 字段 / 语义 / 用户该做什么）——否则没人知道它存在，下一个人会再造一个同义字段。",
		readContractDoc, missing)
}

// TestReadContract_IncompletenessGate_SelfTest 反向判据的自测（合成样本）。
func TestReadContract_IncompletenessGate_SelfTest(t *testing.T) {
	t.Parallel()
	yes := []string{"partial", "partial_reasons", "truncated", "failed_volumes", "usage_known", "has_quota", "skipped", "concurrent"}
	for _, f := range yes {
		if !incompletenessFieldRe.MatchString(f) {
			t.Fatalf("应识别为「不完整/未知」字段：%s", f)
		}
	}
	no := []string{"usage", "outcome", "total", "known_but_reversed", "partialx"}
	for _, f := range no {
		if incompletenessFieldRe.MatchString(f) {
			t.Fatalf("不应误判：%s", f)
		}
	}
}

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

// v2JSSource 拼接**前端全部** JS（`web/static/**`，不含 vendor 与 *.test.js）。
//
// 为什么包含根级 v1 面板：部分读面字段只有 v1 面板在消费（如 `/api/cache/pools` 的
// `available_known` 由 `web/static/cache-pools.js` 渲染）⇒ 只看 `v2/` 会误报「没人消费」。
func v2JSSource(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	n := 0
	err := filepath.WalkDir(filepath.Join(root, "web", "static"), func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "vendor" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".js") || strings.HasSuffix(path, ".test.js") {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		b.Write(data)
		n++
		return nil
	})
	if err != nil {
		t.Fatalf("扫描 web/static: %v", err)
	}
	if n < 40 {
		t.Fatalf("扫描面过窄（只读到 %d 个前端 JS，下限 40）—— 门禁失效", n)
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
