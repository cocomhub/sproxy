// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// success_contract_gate_test.go：**写面成功契约的枚举必须两端都在线**（R79）。
//
// 与 R78（读面）成对。`docs/success-contracts.md` 的契约表逐行登记了
// 「端点 | 机器字段 | 取值 | 谁消费」。枚举值失效有两种方式，**都不会报错**：
//
//	① 后端不再产出该值（分支被删/文案改动）⇒ 前端永远命中不到，退化成「都一样」；
//	② 前端不再按值分支（拿掉 if）⇒ 后端白算，用户照旧看到「已上传」。
//
// 判据（对 `docs/success-contracts.md` 里以 `POST ` 开头的契约行）：
//   - 「机器字段」列的标识符必须在 `pkg/**` 有 `json:"<name>"`；
//   - 「取值」列的每个枚举值必须**同时**出现在 `pkg/**` 的字符串字面量里
//     与 `web/static/v2/*.js` 的字符串字面量里。
//
// 「同上」这类行不列举取值 ⇒ 自然跳过（取值由其它行覆盖）。

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// successContractDoc 是写面契约的权威文档。
const successContractDoc = "docs/success-contracts.md"

// successContractRowRe 匹配契约行并抓取三列：端点 / 机器字段 / 取值。
var successContractRowRe = regexp.MustCompile("(?m)^\\|\\s*`(POST [^`]+)`\\s*\\|([^|]*)\\|([^|]*)\\|")

// identRe 抽取反引号里的标识符。
var identRe = regexp.MustCompile("`([a-z][a-z0-9_]*)`")

// TestSuccessContract_EnumsProducedAndBranched 文档登记的枚举值必须「后端产出 + 前端分支」。
func TestSuccessContract_EnumsProducedAndBranched(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)

	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(successContractDoc)))
	if err != nil {
		t.Fatalf("读取 %s: %v（文档被删/改名？同步更新 successContractDoc）", successContractDoc, err)
	}
	fields, values := successContractEntries(string(raw))
	if len(fields) < 3 || len(values) < 5 {
		t.Fatalf("从 %s 抽到的字段/取值过少（fields=%d values=%d），表格格式可能变了",
			successContractDoc, len(fields), len(values))
	}

	jsonTags := goJSONTags(t, root)
	goSrc := goSourceStrings(t, root)
	jsSrc := v2JSSource(t, root)

	var missingTag, notProduced, notBranched []string
	for _, f := range fields {
		if !jsonTags[f] {
			missingTag = append(missingTag, f)
		}
	}
	for _, v := range values {
		if !strings.Contains(goSrc, `"`+v+`"`) {
			notProduced = append(notProduced, v)
			continue
		}
		if _, isDefault := successContractDefaultValues[v]; isDefault {
			continue // UI 用 else 分支表达默认成功（见白名单理由）
		}
		if _, noUI := successContractNoUI[v]; noUI {
			continue
		}
		if !strings.Contains(jsSrc, "'"+v+"'") && !strings.Contains(jsSrc, `"`+v+`"`) {
			notBranched = append(notBranched, v)
		}
	}
	if len(missingTag) > 0 {
		t.Fatalf("契约表登记的字段在 pkg/** 没有 json tag（字段被删/改名）：%v", missingTag)
	}
	if len(notProduced) > 0 {
		t.Fatalf("契约表登记的枚举值在 pkg/** 找不到字符串字面量（后端不再产出）：%v\n"+
			"改法：恢复产出，或同步更新 %s。", notProduced, successContractDoc)
	}
	if len(notBranched) > 0 {
		t.Fatalf("契约表登记的枚举值在 web/static/v2/*.js 找不到（前端不再按值分支，用户退化成「都一样」）：\n  %s\n"+
			"改法：前端按字段值分支提示；确属仅 API/SDK 消费的，写进 successContractNoUI 并注明消费方。",
			strings.Join(notBranched, "\n  "))
	}
}

// successContractNoUI 是「后端产出但**故意**不由 v2 UI 分支」的枚举值白名单（必须写理由）。
var successContractNoUI = map[string]string{}

// successContractDefaultValues 是 UI 用 **else 分支**表达的「默认成功值」。
//
// 理由：视图对「最常见的成功」不需要显式比较 —— `uploadOkToast` 的默认分支就是「已上传」，
// rename/delete 同理。这类值**不要求**在 JS 里出现字面量；但非默认值（replaced/unchanged/absent）
// 必须显式分支，否则用户就分不清「覆盖 vs 新建」「幂等 vs 真的删了」。
var successContractDefaultValues = map[string]string{
	"created": "上传/新建目录的默认成功（UI 走 else 分支「已上传」）",
	"renamed": "重命名的默认成功（UI 走 else 分支「已重命名」）",
	"deleted": "删除的默认成功（UI 走 else 分支「已删除」）",
}

// successContractEntries 从契约表抽出（字段集合, 枚举值集合）。
func successContractEntries(doc string) (fields []string, values []string) {
	fseen, vseen := map[string]bool{}, map[string]bool{}
	rows := successContractRowRe.FindAllStringSubmatch(doc, -1)
	// 端点路径里的词（如 `/upload/complete` 的 `complete`）不是枚举值：它们会出现在
	// 取值列的说明文字里（「重复 `complete` ⇒ `unchanged`」）⇒ 必须先排除。
	endpointWords := map[string]bool{}
	for _, m := range rows {
		for w := range strings.SplitSeq(m[1], "/") {
			w = strings.TrimSpace(w)
			if w != "" {
				endpointWords[strings.ToLower(w)] = true
			}
		}
	}
	for _, m := range rows {
		for _, f := range identRe.FindAllStringSubmatch(m[2], -1) {
			if !fseen[f[1]] {
				fseen[f[1]] = true
				fields = append(fields, f[1])
			}
		}
		for _, v := range identRe.FindAllStringSubmatch(m[3], -1) {
			// 取值列里的 `AllowMissing` 这类大写标识符不是枚举值，identRe 已过滤（要求小写开头）；
			// 端点路径词（`complete`/`upload`）也排除。
			if endpointWords[v[1]] {
				continue
			}
			if !vseen[v[1]] {
				vseen[v[1]] = true
				values = append(values, v[1])
			}
		}
	}
	return fields, values
}

// goSourceStrings 拼接 pkg/** 生产源码（不含测试）。
func goSourceStrings(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	n := 0
	err := filepath.WalkDir(filepath.Join(root, "pkg"), func(path string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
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
		t.Fatalf("扫描 pkg/** 源码: %v", err)
	}
	if n < 50 {
		t.Fatalf("扫描面过窄（只读到 %d 个 Go 文件，下限 50）—— 门禁失效", n)
	}
	return b.String()
}

// TestSuccessContractGate_SelfTest 门禁自测（合成样本）。
func TestSuccessContractGate_SelfTest(t *testing.T) {
	t.Parallel()
	doc := "" +
		"| 端点 | 机器字段 | 取值 | 谁消费 |\n" +
		"| --- | --- | --- | --- |\n" +
		"| `POST /x` | `outcome` | `created` / `replaced` | UI |\n" +
		"| `POST /y` | `outcome` | 同上（重复 ⇒ `unchanged`） | UI |\n" +
		"| `POST /z` | `removed` | 数量 | UI |\n"
	fields, values := successContractEntries(doc)
	if len(fields) != 2 {
		t.Fatalf("字段 = %v，期望 outcome/removed", fields)
	}
	want := map[string]bool{"created": true, "replaced": true, "unchanged": true}
	if len(values) != len(want) {
		t.Fatalf("取值 = %v，期望 %v", values, want)
	}
	for _, v := range values {
		if !want[v] {
			t.Fatalf("抽到非预期取值 %q（「同上」行只应贡献被反引号标出的值）", v)
		}
	}
}
