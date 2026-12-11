// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// volume_state_display_e2e_test.go —— 卷状态列必须**说真话**（2026-12-04 审计）：
//
//   - 服务端**没给** `state` 时，旧实现默认 `healthy`/`active` ⇒ 把「不知道」显示成「健康/可用」；
//   - 状态是机器枚举（healthy/degraded/unknown/active/disabled），旧实现原样显示在中文界面里。
//
// 判据（真实入口 + route mock）：
//   缺 state ⇒ 「未知」；disabled ⇒ 「不可用」；healthy ⇒ 「健康」；且不得出现英文机器值。

import (
	"testing"

	"github.com/mxschmitt/playwright-go"
)

// e2eVolumesBodyMissingState 三个卷：缺 state / disabled / healthy。
const e2eVolumesBodyMissingState = `{"volumes":[
 {"name":"nostate","type":"local","mode":"","capacity":0,"usage":0,"usage_known":true},
 {"name":"broken","type":"webdav","mode":"","capacity":0,"usage":0,"usage_known":true,"state":"disabled"},
 {"name":"okvol","type":"local","mode":"","capacity":100,"usage":10,"usage_known":true,"state":"healthy"}]}`

// TestVolumeState_UnknownAndDisabledAreTruthful 状态列的三种结论必须可区分且为中文。
func TestVolumeState_UnknownAndDisabledAreTruthful(t *testing.T) {
	// sproxy:serial: Playwright 浏览器 fixture 共享页面/路由拦截状态，串行更稳。
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page, stop := pageFixture(t)
	defer stop()

	cacheE2EJSONRoute(t, page, "**/api/volumes", e2eVolumesBodyMissingState)

	cacheE2EOpenConsoleSection(t, page, baseURL, "volumes")
	if err := waitLoc(page, "#v2-vl-body tr:not([data-loading])", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("等待卷表: %v", err)
	}
	text, err := page.Locator("#v2-vl-body").TextContent()
	if err != nil {
		t.Fatalf("读取卷表: %v", err)
	}
	// 三种结论都要出现：缺 state ⇒ 未知；disabled ⇒ 不可用；healthy ⇒ 健康。
	for _, want := range []string{"未知", "不可用", "健康"} {
		if !containsAny(text, []string{want}) {
			t.Fatalf("状态列缺 %q: %q", want, text)
		}
	}
	// 不得把机器值直接给用户看（旧实现原样显示 healthy/disabled）。
	for _, raw := range []string{"healthy", "disabled", "degraded", "active"} {
		if containsAny(text, []string{raw}) {
			t.Fatalf("界面不得显示英文机器值 %q: %q", raw, text)
		}
	}
}
