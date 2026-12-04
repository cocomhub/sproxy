// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// sentinel_compare_gate_test.go：**哨兵错误不得用 `==` / `!=` 判定**（R73）。
//
// 背景（2026-12-04 审计）：`pkg/server/ai_insight_handler.go` 两处写 `err == ErrNotTextFile`。
// 当时生产者恰好返回裸哨兵所以能工作，但：
//   - 只要有人在中间加一层 `fmt.Errorf("…: %w", err)`，判定就**静默失效**（错误码从 400 变 500）；
//   - 这类失效没有编译错误、没有测试红，只能靠人读代码发现。
//
// 正确姿势：`errors.Is(err, ErrX)`（包装链上任意一层都能命中）。
//
// 例外（白名单 RHS，均为「**直接返回值**」比较，标准做法）：
//   io.EOF / io.ErrUnexpectedEOF（io.Reader 契约）/ http.ErrServerClosed / sql.ErrNoRows。
// 其它确需例外（如实现 `Is(target error) bool` 时必须比较 target）用行尾标记
// `// sproxy:err-eq-ok <理由>`。

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// sentinelCompareRe 匹配「哨兵错误直接比较」。
//
// 两侧都要求「一侧是**错误变量**（`err` / `errXxx` / `xxxErr`），另一侧是哨兵名」——
// 这样 `r.ErrClass == ""`（字符串字段）与 `Is(target error)`（比较 target）都不会误报。
var sentinelCompareRe = regexp.MustCompile(
	`(?:==|!=)\s*((?:\w+\.)?Err[A-Z]\w*)`)

// isSentinelCompare 报告该行是否为「**不应出现**的哨兵直接比较」，返回命中的哨兵名。
//
// 合并三件事，扫描与自测共用（避免出现「门禁逻辑散落两处、自测测不到实际路径」）：
//  1. 正则命中 `== ErrX` / `!= ErrX`；
//  2. `ErrClass*` 是**字符串常量**（失败分类取值，不是 error）⇒ 不算；
//  3. 标准库「直接返回值」白名单（io.EOF 等）⇒ 不算。
func isSentinelCompare(line string) (string, bool) {
	m := sentinelCompareRe.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	rhs := m[1]
	if strings.HasPrefix(strings.TrimPrefix(rhs, "syncpkg."), "ErrClass") {
		return "", false
	}
	if _, ok := sentinelCompareAllowRHS[rhs]; ok {
		return "", false
	}
	return rhs, true
}

// sentinelCompareAllowRHS 是允许「直接返回值比较」的哨兵（标准库契约）。
var sentinelCompareAllowRHS = map[string]string{
	"io.EOF":               "io.Reader 契约：直接返回值比较是标准做法",
	"io.ErrUnexpectedEOF":  "同上",
	"http.ErrServerClosed": "ListenAndServe 直接返回值",
	"sql.ErrNoRows":        "QueryRow.Scan 直接返回值",
	"http.ErrAbortHandler": "panic 值比较（不是错误链）",
}

// TestNoSentinelDirectCompare 扫描并断言「哨兵判定走 errors.Is」。
func TestNoSentinelDirectCompare(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)

	var bad []string
	scanned := 0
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
			for _, skip := range errorTextDecisionSkipDirs {
				if d.Name() == skip || rel == skip {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		if !strings.HasPrefix(rel, "pkg/") && !strings.HasPrefix(rel, "internal/") &&
			!strings.HasPrefix(rel, "cmd/") {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		scanned++
		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			if _, hit := isSentinelCompare(line); !hit {
				continue
			}
			if strings.Contains(line, "sproxy:err-eq-ok") {
				continue
			}
			if i > 0 && strings.Contains(lines[i-1], "sproxy:err-eq-ok") {
				continue
			}
			bad = append(bad, rel+":"+strconv.Itoa(i+1)+"  "+trimmed[:min(len(trimmed), 110)])
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	if scanned < 400 {
		t.Fatalf("扫描面过窄（只扫到 %d 个 .go，下限 400）—— 门禁失效", scanned)
	}
	if len(bad) > 0 {
		t.Fatalf("以下地方用 `==`/`!=` 比较哨兵错误（一旦被 %%w 包装就静默失效）：\n  %s\n"+
			"改法：`errors.Is(err, ErrX)`；确属标准库「直接返回值」或 `Is(target)` 实现的，"+
			"加行尾 `// sproxy:err-eq-ok <理由>` 或加入白名单表。",
			strings.Join(bad, "\n  "))
	}
}

// TestSentinelCompareGate_SelfTest 门禁自测（合成样本）——扫描型门禁**必须**能证明自己有效。
func TestSentinelCompareGate_SelfTest(t *testing.T) {
	t.Parallel()
	mustMatch := []string{
		`if err == ErrNotTextFile {`,
		`if err != ErrNotFound {`,
		`if errors.Is(err, ErrX) || werr == pkg.ErrBad {`,
	}
	for _, s := range mustMatch {
		if _, hit := isSentinelCompare(s); !hit {
			t.Fatalf("门禁应识别但漏了：%q", s)
		}
	}
	mustNotMatch := []string{
		`if errors.Is(err, ErrNotFound) {`,
		`if err != nil {`,
		`if r.ErrClass == "" {`,                      // 字符串字段比较
		`if r.ErrClass == syncpkg.ErrClassNetwork {`, // 字符串常量（不是 error）
	}
	for _, s := range mustNotMatch {
		if _, hit := isSentinelCompare(s); hit {
			t.Fatalf("门禁误报：%q", s)
		}
	}
}
