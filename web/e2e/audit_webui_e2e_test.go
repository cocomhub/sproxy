// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// audit_webui_e2e_test.go — 加密卷（secretdata）v2 建卷弹窗 E2E。
//
// 本文件保留两项内容：
//   - e2e 专用 secretdata 后端类型注册（工厂用测试密钥直接构造 secretdata.NewBackend，
//     绕过 secret_url → secrets 卷依赖；in-process RegisterRoutes 不跑 cmd/sproxy 的
//     setupSecretBackends 补装，装配职责在测试侧补齐）；
//   - TestV2VolumeDialog_TargetPreview：v2 卷管理页建卷弹窗的**目标语义预览**——
//     填/改 target 后显示「将在 <卷> 卷下新建子目录 <路径>」，非法/空前缀隐藏。
//
// 服务端装配（secretdata 卷由 cmd/sproxy setupSecretBackends 补装，pkg/server 不负责）：
// 本文件注册 e2e 专用 secretdata 后端类型，其工厂用测试密钥直接构造 secretdata.NewBackend
// （绕过 secret_url → secrets 卷依赖）。

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	"github.com/cocomhub/sproxy/pkg/server"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
	"github.com/mxschmitt/playwright-go"
)

// auditVaultType 是 e2e 建卷使用的加密封装卷类型名。用真实类型名 "secretdata"——
// 前端卷徽标分类的事实源是 registry.CategoryOf（装配层注入 files.VolumeTypeClassifier，
// 见 pkg/files/read_ops.go 的 volumeCategoryFor），测试须用真名才能验证「卷徽标分类
// （wrapper 🔒）」链路。
// 工厂构造 secretdata.NewBackend（测试密钥 + 测试卷根，规避 secrets 卷依赖）；web/e2e
// 不经 cmd/sproxy，注册 "secretdata" 不与生产装配冲突。
//
// **测试隔离**：注册会出现在 /api/backends，故本文件**不调用 t.Parallel()**（Go 串行
// 测试在并行测试恢复前跑完），并在服务器清理后经 UnregisterBackendForTest 移除——避免
// 污染并行用例看到的 /api/backends。
const auditVaultType = "secretdata"

// registerAuditVaultBackend 注册 secretdata 后端 + 创建表单 schema。
// 工厂闭包捕获 root/secret（调用方在服务器装配前传入）。不设 Once：测试结束清理
// （UnregisterBackendForTest）移除类型后，同一进程 -count=N 再次调用需能重注册。
func registerAuditVaultBackend(typ, root string, secret []byte) {
	registry.RegisterBackendSchema(typ, []registry.FieldSchema{{
		Key: "target", Type: "volume-select", Required: true, AllowWrapper: true,
	}})
	registry.RegisterBackend(typ, func(_ context.Context, v volume.Volume) (registry.ExternalBackend, error) {
		return secretdata.NewBackend(context.Background(), v, syncpkg.NewLocalFS(root, nil), secretdata.Options{
			Secret:  secret,
			Block:   shardseal.BlockPolicy{Mode: "random", Min: 4096, Max: 16384},
			TempDir: filepath.Join(root, "tmp"),
		})
	})
}

// auditVaultE2EServer 启动带用户卷装配的 e2e 服务（main 本地卷 + SetUserVolumeStore +
// 已注册 secretdata 后端）。返回 baseURL 与清理函数。
func auditVaultE2EServer(t *testing.T, vaultRoot string) (string, func()) {
	t.Helper()
	base := t.TempDir()
	mainRoot := filepath.Join(base, "main")
	if err := os.MkdirAll(mainRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := []byte("0123456789abcdef0123456789abcdef")
	registerAuditVaultBackend(auditVaultType, vaultRoot, secret)
	// 测试结束移除测试注册的后端 + schema：防止同一进程后续（并行）用例看到本注册被污染。
	// 注册表仅影响后续建卷，已构造的后端对象仍被本服务器 volSet 持有，不受影响。
	t.Cleanup(func() { registry.UnregisterBackendForTest(auditVaultType) })

	baseURL, h, cfg, cleanup := testServerCfgWithHandlers(t, func(c *server.Config) {
		c.Volumes = []server.VolumeConfig{{Name: "main", Root: mainRoot}}
	})
	t.Cleanup(cleanup)
	h.SetUserVolumeStore(uservolume.New(cfg.StorageRoot))
	return baseURL, func() {}
}

// TestV2VolumeDialog_TargetPreview 锁建卷弹窗的目标语义预览：填/改 target 后显示
// 「将在 <卷> 卷下新建子目录 <路径>」，非法/空前缀隐藏；纯交互面用真实浏览器验证。
func TestV2VolumeDialog_TargetPreview(t *testing.T) {
	// sproxy:serial: 全局后端注册表 UnregisterBackendForTest 需串行（防污染并行用例）
	vaultRoot := filepath.Join(t.TempDir(), "vault")
	if err := os.MkdirAll(vaultRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	baseURL, _ := auditVaultE2EServer(t, vaultRoot)
	page, stop := pageFixture(t)
	defer stop()
	if _, err := page.Goto(baseURL+"/ui/v2/#/system/volumes", playwright.PageGotoOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("goto v2 volumes: %v", err)
	}
	if err := waitLoc(page, "#v2-vl-create", playwright.WaitForSelectorStateVisible, 10000); err != nil {
		t.Fatalf("卷管理页未显示创建按钮（权限/引导门控）：%v", err)
	}
	if err := page.Locator("#v2-vl-create").Click(); err != nil {
		t.Fatalf("open create volume: %v", err)
	}
	if err := waitLoc(page, "#v2-vc-type", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("volume dialog not visible: %v", err)
	}
	if _, err := page.Locator("#v2-vc-type").SelectOption(playwright.SelectOptionValues{Values: &[]string{auditVaultType}}); err != nil {
		t.Fatalf("select type: %v", err)
	}
	if err := waitLoc(page, "#v2-vc-f-target", playwright.WaitForSelectorStateVisible, 8000); err != nil {
		t.Fatalf("target field not rendered: %v", err)
	}
	if err := page.Locator("#v2-vc-name").Fill("enc1"); err != nil {
		t.Fatalf("fill name: %v", err)
	}
	if err := page.Locator("#v2-vc-f-target").Fill("main/enc1"); err != nil {
		t.Fatalf("fill target: %v", err)
	}
	if _, err := page.WaitForFunction(`() => {
		const el = document.querySelector('#v2-vc-target-preview');
		return !!(el && !el.hidden && el.textContent.includes('main') && el.textContent.includes('enc1'));
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		box, _ := page.Locator("#v2-vc-target-preview").InnerText()
		t.Fatalf("目标预览未显示 main/enc1（实际=%q）: %v", box, err)
	}
	if err := page.Locator("#v2-vc-f-target").Fill("main/"); err != nil {
		t.Fatalf("fill invalid target: %v", err)
	}
	if _, err := page.WaitForFunction(`() => {
		const el = document.querySelector('#v2-vc-target-preview');
		return !!(el && el.hidden);
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: e2eTimeout()}); err != nil {
		t.Fatalf("非法目标（无子目录）时预览应隐藏: %v", err)
	}
	_ = page.Locator("[data-vc=cancel]").Click()
}
