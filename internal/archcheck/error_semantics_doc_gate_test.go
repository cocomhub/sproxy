// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// error_semantics_doc_gate_test.go：**错误语义文档不得漂移**（R74）。
//
// 背景（2026-12-04）：`docs/error-semantics.md` 把 12 个 PR 的结论收口成一页权威文档，
// 里面大量引用「代码位置」和「用例名」作为判据出处。这类引用有一条必然的腐烂路径：
//
//	改文件名 / 拆文件 / 用例改名 / 删除用例 ⇒ 文档还在，但指出处会把人带到空处。
//
// 手工复查不可靠（这页有 11 个路径 + 3 个用例名，且会持续增加），所以做成门禁：
//  1. 文档里以反引号引用的 `pkg/…`、`internal/…`、`cmd/…`、`web/…` 源码路径**必须存在**；
//  2. 文档里以反引号引用的 `TestXxx` **必须能在仓库里找到 `func TestXxx(`**；
//  3. 该文档**必须**出现在 `docs/README.md` 的索引里（否则没人能发现它）。
//
// 判据同样适用于其它「引用代码位置」的权威文档（后续可把文件清单扩成表）。

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// docDriftDocs 是纳入本门禁的「引用代码位置」的权威文档。
var docDriftDocs = []string{
	"docs/error-semantics.md",
	"docs/concurrency-invariants.md",
	"docs/success-contracts.md",
	"docs/read-contracts.md",
}

// docPathRefRe 匹配文档里以反引号包起来的源码路径。
var docPathRefRe = regexp.MustCompile("`((?:pkg|internal|cmd|web)/[^`\\s]+\\.(?:go|js))`")

// docTestRefRe 匹配文档里以反引号包起来的用例名。
var docTestRefRe = regexp.MustCompile("`(Test[A-Z][A-Za-z0-9_]*)`")

// TestErrorSemanticsDoc_NoDrift 校验文档引用的代码路径与用例名都真实存在。
func TestErrorSemanticsDoc_NoDrift(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)

	for _, rel := range docDriftDocs {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("读取 %s: %v（文档被删/改名？同步更新 docDriftDocs）", rel, err)
		}
		doc := string(data)

		var missingPaths []string
		for _, m := range docPathRefRe.FindAllStringSubmatch(doc, -1) {
			p := m[1]
			if _, serr := os.Stat(filepath.Join(root, filepath.FromSlash(p))); serr != nil {
				missingPaths = append(missingPaths, p)
			}
		}
		if len(missingPaths) > 0 {
			t.Fatalf("%s 引用了**不存在**的代码路径（文档已漂移）：\n  %s\n"+
				"改法：更新文档到真实路径；或恢复该文件。",
				rel, strings.Join(missingPaths, "\n  "))
		}

		// 用例名：收集全仓 `func TestXxx(` 声明（只扫 *_test.go）。
		seen := declaredTests(t)
		var missingTests []string
		for _, m := range docTestRefRe.FindAllStringSubmatch(doc, -1) {
			if !seen[m[1]] {
				missingTests = append(missingTests, m[1])
			}
		}
		if len(missingTests) > 0 {
			t.Fatalf("%s 引用了**不存在**的用例（改名的用例/已删除的用例）：\n  %s\n"+
				"改法：更新文档到真实用例名；或恢复该用例。",
				rel, strings.Join(missingTests, "\n  "))
		}
	}
}

// TestErrorSemanticsDoc_IndexedInReadme 文档必须在索引里（否则没人能发现它）。
func TestErrorSemanticsDoc_IndexedInReadme(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "docs", "README.md"))
	if err != nil {
		t.Fatalf("读取 docs/README.md: %v", err)
	}
	idx := string(data)
	for _, rel := range docDriftDocs {
		base := filepath.Base(rel)
		if !strings.Contains(idx, base) {
			t.Fatalf("docs/README.md 未索引 %s（新增权威文档必须进索引）", base)
		}
	}
}

// docGateSkipDirs 是本门禁扫描时跳过的目录。
//
// **刻意不含 `web`**：权威文档会引用 `web/e2e` 里的真实浏览器用例
// （`TestV2Upload_ToastDistinguishesIdempotentResend` 等），跳过 `web` 会把这些用例判成
// 「不存在」。`web/static` 下没有 .go 文件，扫描它没有额外成本。
var docGateSkipDirs = []string{".git", "build", "node_modules", "testdata", ".worktrees", "docs"}

// declaredTests 返回全仓 `func TestXxx(` 的用例名集合。
func declaredTests(t *testing.T) map[string]bool {
	t.Helper()
	root := moduleRoot(t)
	seen := map[string]bool{}
	declRe := regexp.MustCompile(`(?m)^func\s+(Test[A-Z]\w*)\s*\(`)
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			for _, skip := range docGateSkipDirs {
				if d.Name() == skip || rel == skip {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		for _, m := range declRe.FindAllStringSubmatch(string(data), -1) {
			seen[m[1]] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫描用例: %v", err)
	}
	// 扫描面下限：防目录/后缀过滤被改窄后恒绿（本仓 *_test.go 数量远超 200）。
	if len(seen) < 200 {
		t.Fatalf("扫描面过窄（只找到 %d 个用例，下限 200）—— 门禁失效", len(seen))
	}
	return seen
}

// TestDocDriftGate_SelfTest 门禁自测（合成样本）：证明正则**能识别**该识别的形态。
func TestDocDriftGate_SelfTest(t *testing.T) {
	t.Parallel()
	mustMatchPaths := []string{
		"`pkg/files/dirs.go`",
		"`internal/archcheck/x_test.go`",
		"`web/static/v2/error-text.js`",
	}
	for _, s := range mustMatchPaths {
		if !docPathRefRe.MatchString(s) {
			t.Fatalf("路径正则应识别：%s", s)
		}
	}
	if docPathRefRe.MatchString("`docs/error-semantics.md`") {
		t.Fatal("路径正则不应把 docs/*.md 当源码路径（会误报）")
	}
	if !docTestRefRe.MatchString("`TestFoo_Bar`") {
		t.Fatal("用例正则应识别 `TestFoo_Bar`")
	}
	if docTestRefRe.MatchString("`Test`") || docTestRefRe.MatchString("`testFoo`") {
		t.Fatal("用例正则不应识别 `Test` / `testFoo`")
	}
}
