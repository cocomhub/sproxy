// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_cmdk_activedescendant_e2e_test.go —— 命令面板的 combobox 可访问性（真实浏览器断言）。
//
// 缺陷背景（2026-12-05）：面板结构已齐（role=dialog/combobox/listbox/option + aria-selected），
// 但**没有 `aria-activedescendant`** —— 焦点始终在输入框，按 ↑↓ 时读屏没有任何反馈
// （`aria-selected` 是状态，不会主动朗读）。这是 combobox 标准模式（APG）的必需项。

import (
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// TestV2_CmdkActiveDescendantFollowsSelection 锁「↑↓ 改变高亮项时 aria-activedescendant 同步」。
func TestV2_CmdkActiveDescendantFollowsSelection(t *testing.T) {
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	if _, err := page.Goto(baseURL+"/ui/v2/", playwright.PageGotoOptions{Timeout: playwright.Float(10000)}); err != nil {
		t.Fatalf("导航: %v", err)
	}
	if err := page.Locator("#v2-cmdk-open").Click(playwright.LocatorClickOptions{Timeout: playwright.Float(8000)}); err != nil {
		t.Fatalf("打开命令面板: %v", err)
	}
	if err := waitLoc(page, "#v2-cmdk-list [role=option]", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("命令项未渲染: %v", err)
	}

	read := func() (string, string) {
		t.Helper()
		raw, err := page.Evaluate(`() => {
			const input = document.querySelector('#v2-cmdk-input');
			const sel = document.querySelector('#v2-cmdk-list [aria-selected="true"]');
			return { ad: input ? (input.getAttribute('aria-activedescendant') || '') : '',
			         selId: sel ? (sel.id || '') : '' };
		}`, nil)
		if err != nil {
			t.Fatalf("读取 aria: %v", err)
		}
		m, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("aria 数据 = %v", raw)
		}
		ad, _ := m["ad"].(string)
		selID, _ := m["selId"].(string)
		return ad, selID
	}

	ad, selID := read()
	if ad == "" || selID == "" || ad != selID {
		t.Fatalf("初始状态：aria-activedescendant=%q，当前高亮项 id=%q（二者必须相同且非空）", ad, selID)
	}

	// 按 ↓ 移动高亮 ⇒ aria-activedescendant 必须跟着变。
	first := ad
	if err := page.Keyboard().Press("ArrowDown"); err != nil {
		t.Fatalf("ArrowDown: %v", err)
	}
	ad2, selID2 := read()
	if ad2 == first {
		t.Fatalf("按 ↓ 后 aria-activedescendant 没变（仍是 %q）—— 读屏用户听不到当前项", first)
	}
	if ad2 != selID2 {
		t.Fatalf("移动后不对称：aria-activedescendant=%q，高亮项 id=%q", ad2, selID2)
	}

	// 输入无效查询 ⇒ 空态出现且 aria-activedescendant 被清除（不能指向已不存在的项）。
	if err := page.Locator("#v2-cmdk-input").Fill("zzz-no-such-command-xyz"); err != nil {
		t.Fatalf("输入: %v", err)
	}
	if err := waitLoc(page, "#v2-cmdk-list .cmdk-empty", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("空态未出现: %v", err)
	}
	ad3, _ := read()
	if ad3 != "" {
		t.Fatalf("空态下 aria-activedescendant 应为空（指向不存在的项会让读屏报错），实为 %q", ad3)
	}
	if err := page.Keyboard().Press("Escape"); err != nil {
		t.Fatalf("Esc: %v", err)
	}
}
