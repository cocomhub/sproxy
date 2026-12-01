// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// e2e_skip_gate_test.go 是「**e2e 不得靠自己跳过**」的门禁（R64）。
//
// 动机（2026-12-01 实测，两次真实事故）：
//  1. `pageFixture` 用 `t.Skipf("browser launch failed")` —— 依赖升级后本机缺对应 chromium
//     版本，**整套 UI e2e 静默跳过**（实测 28 个 SKIP / 0 条断言），而 `go test` 仍输出 `ok`；
//  2. `TestIssuesTab_ScanRequest` 用 `t.Skip("按钮未渲染")` 兜过 —— 实测**每跑必 SKIP**，
//     因为默认装配没有 IssueCenter（面板只有一行 `503 待处理事项未装配`），按钮根本不存在。
//     即该用例长期是**空跑**（它的名字却让人以为覆盖了扫描端点）。
//
// 判据：`web/e2e/*.go` 里除 `ui_e2e_test.go` 的 `pageFixture`（浏览器缺失，且需
// `SPROXY_E2E_ALLOW_SKIP=1` 显式 opt-in）之外，**不允许出现 `t.Skip`/`t.Skipf`**。
//
// 为什么这么严：e2e 的「跳过」几乎总是掩盖环境/装配问题 —— 正确做法是修装配（注入依赖）
// 或改成真断言；真需要跳过时必须显式 opt-in 并写清原因，不能静默。
import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// e2eSkipAllowed 是**唯一**允许跳过的地方（浏览器缺失 + 显式 opt-in）。
const e2eSkipAllowed = "ui_e2e_test.go"

// e2eSkipRE 匹配 t.Skip / t.Skipf 调用（注释里出现不算）。
var e2eSkipRE = regexp.MustCompile(`\bt\.Skipf?\(`)

// e2eSkipMinScanned 是扫描面下限（防目录被搬走/后缀改名后空转）。
const e2eSkipMinScanned = 15

// TestR64_E2ENoSilentSkip 断言 e2e 目录内没有静默跳过。
func TestR64_E2ENoSilentSkip(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	dir := filepath.Join(root, "web", "e2e")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取 %s: %v", dir, err)
	}
	scanned := 0
	var bad []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		if strings.HasSuffix(e.Name(), "_test.go") {
			scanned++
		}
		if e.Name() == e2eSkipAllowed {
			continue
		}
		data, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
		if rerr != nil {
			t.Fatalf("读取 %s: %v", e.Name(), rerr)
		}
		for i, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			// 跳过纯注释行（本文件与既有注释会引用 t.Skip 做说明）。
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			if e2eSkipRE.MatchString(line) {
				bad = append(bad, e.Name()+":"+strconv.Itoa(i+1)+" "+trimmed)
			}
		}
	}
	if scanned < e2eSkipMinScanned {
		t.Fatalf("扫描到的 e2e 测试文件 %d < 下限 %d ⇒ 扫描面被改窄", scanned, e2eSkipMinScanned)
	}
	if len(bad) > 0 {
		t.Fatalf("e2e 不允许静默跳过（会掩盖环境/装配问题，实测两次假全绿）：\n  %s\n"+
			"修法：修装配（如注入缺失的子系统）或改成真断言；确需跳过必须走 %s 的显式 opt-in",
			strings.Join(bad, "\n  "), e2eSkipAllowed)
	}
	t.Logf("R64：%d 个 e2e 测试文件，0 处静默跳过", scanned)
}
