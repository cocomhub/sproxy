// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// error_text_decision_gate_test.go：**禁止用错误文案做判定**（R72）。
//
// 背景（2026-12-03 部署实测）：`CancelTask` / `groupErrorStatus` / `sendBackupFSError` 等
// 曾用 `strings.Contains(err.Error(), "task not found")` / `"语义空洞"` / `"不可达"`
// 决定 4xx/5xx。后果：把文案本地化后**状态码静默退化成 500/400**，而且测试红在与文案
// 无关的地方（本轮实测：改中文文案后两个用例立刻 `expected 404, got 400`）。
//
// 判据：`pkg/` `internal/` `cmd/` 的**非测试**源码里，`strings.Contains(<x>.Error(), "…")`
// 只允许出现在:
//   ① 已有理由标记 `sproxy:errtext-ok` 的行（或紧邻上一行）；
//   ② 白名单文件的 justify 表（每条必须写「为什么只能按文案」）。
// 正确姿势：定义**哨兵错误**（`var ErrX = errors.New(...)`）+ `%w` 包装 + `errors.Is`。
//
// 为什么允许少量例外：部分**上游第三方库**（BaiduPCS-Go / pikpak API / SFTP）不返回
// 类型化错误，只有状态文本 —— 那种情况下按文案判定是唯一手段，但必须标明理由，
// 免得下一个人把同样的写法抄到我们自己的错误链上。

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// errorTextDecisionRe 匹配「用 Error() 文案做判断」的形态。
//
// 覆盖两种：
//  1. `strings.Contains/HasPrefix/HasSuffix(<x>.Error(), …)` —— 直接按文案分支；
//  2. `isXxxNotFound(<x>.Error())` / `classify…(<x>.Error())` —— **把文案交给分类 helper**
//     （形态更隐蔽：`isNotFoundText(err.Error())` 就是在按文案判定，只是藏进了函数）。
var errorTextDecisionRe = regexp.MustCompile(
	`strings\.(?:Contains|HasPrefix|HasSuffix)\(\s*\w+\.Error\(\)` +
		`|\w*(?i:NotFound|Retryable|Transient|Fatal|Exists|Classif)\w*\(\s*(?:\[\]byte\()?\s*\w+\.Error\(\)`)

// errorTextDecisionAllow 是白名单文件（上游无类型化错误）。
var errorTextDecisionAllow = map[string]string{
	"pkg/volume/ext/baidupcs/storage_read.go": "上游 BaiduPCS-Go 无类型化错误，只有状态文本",
	"pkg/volume/ext/pikpak/api.go":            "`file_restore_own` 是上游 API 的错误码（协议字段）",
	"pkg/volume/sftp/sftp_fs.go":              "SFTP 只有 RFC 4254 状态文本",
}

// errorTextDecisionSkipDirs 不参与扫描。
var errorTextDecisionSkipDirs = []string{
	".git", "build", "node_modules", "testdata", "web", ".worktrees", "docs", "tools",
}

// TestNoErrorTextDecisions 扫描并断言「判定不绑文案」。
func TestNoErrorTextDecisions(t *testing.T) {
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
		// 只扫我们自己的代码（pkg/ internal/ cmd/）。
		if !strings.HasPrefix(rel, "pkg/") && !strings.HasPrefix(rel, "internal/") &&
			!strings.HasPrefix(rel, "cmd/") {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		scanned++
		if _, ok := errorTextDecisionAllow[rel]; ok {
			return nil // 白名单（理由见上表）
		}
		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue // 注释里的示例不算
			}
			if !errorTextDecisionRe.MatchString(line) {
				continue
			}
			// 同行或紧邻上一行的理由标记。
			if strings.Contains(line, "sproxy:errtext-ok") {
				continue
			}
			if i > 0 && strings.Contains(lines[i-1], "sproxy:errtext-ok") {
				continue
			}
			bad = append(bad, rel+":"+strconv.Itoa(i+1)+"  "+trimmed[:min(len(trimmed), 110)])
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	// 扫描面下限：防目录/后缀过滤被改窄后恒绿。
	if scanned < 400 {
		t.Fatalf("扫描面过窄（只扫到 %d 个 .go 文件，下限 400）—— 门禁失效", scanned)
	}
	if len(bad) > 0 {
		t.Fatalf("以下地方用**错误文案**做判定（文案一改就静默改变行为/状态码）：\n  %s\n"+
			"正确姿势：定义哨兵错误 + `%%w` 包装 + `errors.Is`。\n"+
			"确属上游库无类型化错误的，加白名单（errorTextDecisionAllow）或行尾标记 `// sproxy:errtext-ok <理由>`。",
			strings.Join(bad, "\n  "))
	}
}

// TestErrorTextDecisionGate_SelfTest 门禁**自身**的识别能力（合成样本，不依赖当前代码库）。
//
// 为什么必须有（2026-12-03 实证）：这条门禁的正则曾在写入时混进一个 **0x08（退格符）**
// （`\b` 被当成转义写进了源码），于是第二种形态**永远匹配不到**，而门禁本身仍然"绿"。
// 合成样本自测能立刻发现这类「门禁失效但不报错」。
func TestErrorTextDecisionGate_SelfTest(t *testing.T) {
	t.Parallel()
	mustMatch := []string{
		`if strings.Contains(err.Error(), "task not found") {`,
		`if strings.HasPrefix(err.Error(), "x") {`,
		`if isNotFoundText(err.Error()) {`,
		`if isBinaryNotFound([]byte(err.Error())) {`,
		`if classifyFromErr(err.Error()) {`,
	}
	for _, s := range mustMatch {
		if !errorTextDecisionRe.MatchString(s) {
			t.Fatalf("门禁应识别但漏了：%q", s)
		}
	}
	mustNotMatch := []string{
		`if errors.Is(err, ErrNotFound) {`,
		`logger.Warn("失败", "error", err.Error())`, // 展示而非判定
		`return fmt.Errorf("包装: %w", err)`,
		`if strings.Contains(msg, "x") {`, // 参数是字符串，不是错误链
	}
	for _, s := range mustNotMatch {
		if errorTextDecisionRe.MatchString(s) {
			t.Fatalf("门禁误报（这不是文案判定）：%q", s)
		}
	}
}
