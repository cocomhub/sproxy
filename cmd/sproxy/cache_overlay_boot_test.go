// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestBuildServerConfig_MergesUICachePoolsOverlay 锁定「Web UI 创建的缓存池重启后仍在」。
//
// 真实缺陷（2026-12-04 生产实测）：`POST /api/cache/pools` 会把池写进
// `<storage_root>/meta/cache-pools.ui.yaml`（`SaveCachePoolsOverlay` 成功），但**启动流程从不调用**
// `LoadCachePoolsOverlay` / `ApplyCachePoolsOverlay` ⇒ 重启后 UI 创建的池全部消失
// （覆盖文件还在，只是没人读）。用户观察到的「之前接口创建的在重启后好像没了」就是它。
//
// 本用例走真实 `buildServerConfig`（不是直接调 Apply），确保**接线**也在测试覆盖内。
func TestBuildServerConfig_MergesUICachePoolsOverlay(t *testing.T) {
	// 不能并行：buildServerConfig 读写包级 cfgProvider/cfgFile（CLI 全局状态）。
	root := t.TempDir()
	storageRoot := filepath.Join(root, "data")
	yamlPath := filepath.Join(root, "sproxy.yaml")
	// YAML 里声明一个池（同名池以 YAML 优先），并给 storage_root。
	body := "storage_root: " + storageRoot + "\n" +
		"cache_pools:\n" +
		"  - name: yaml-pool\n" +
		"    storages:\n" +
		"      - path: " + filepath.Join(root, "yaml-cache") + "\n" +
		"        max_bytes: 1048576\n"
	if err := os.WriteFile(yamlPath, []byte(body), 0o600); err != nil {
		t.Fatalf("写配置: %v", err)
	}
	// 覆盖文件里有两个池：一个全新、一个与 YAML 同名（应跳过）。
	overlay := []config.CachePoolConfig{
		{Name: "ui-pool", Storages: []config.CacheStorageConfig{
			{Path: filepath.Join(root, "ui-cache"), MaxBytes: 1048576}}},
		{Name: "yaml-pool", Storages: []config.CacheStorageConfig{
			{Path: filepath.Join(root, "other-cache"), MaxBytes: 1048576}}},
	}
	if err := config.SaveCachePoolsOverlay(config.CachePoolsOverlayPath(storageRoot), overlay); err != nil {
		t.Fatalf("写覆盖文件: %v", err)
	}

	cmd := &cobra.Command{Use: "test"}
	registerConfigFlagsForTest(cmd)
	cfgFile = yamlPath
	cfgProvider = nil

	cfg, err := buildServerConfig(cmd)
	if err != nil {
		t.Fatalf("buildServerConfig: %v", err)
	}
	if _, ok := cfg.CachePoolByName("ui-pool"); !ok {
		t.Fatal("UI 创建的池必须在启动时并入配置（否则重启即消失）")
	}
	if !cfg.UICachePool("ui-pool") {
		t.Fatal("并入的池必须标记 UI 归属（否则无法经 API 删除）")
	}
	if cfg.UICachePool("yaml-pool") {
		t.Fatal("YAML 同名池不得被标记为 UI 归属")
	}
	// YAML 声明的盘路径不能被覆盖文件的同名条目改写。
	p, _ := cfg.CachePoolByName("yaml-pool")
	if len(p.Storages) != 1 || p.Storages[0].Path != filepath.Join(root, "yaml-cache") {
		t.Fatalf("同名池必须以 YAML 为准，实际 %+v", p.Storages)
	}
}

// TestBuildServerConfig_IgnoresBrokenOverlay 锁定「UI 产物绝不阻断启动」。
func TestBuildServerConfig_IgnoresBrokenOverlay(t *testing.T) {
	root := t.TempDir()
	storageRoot := filepath.Join(root, "data")
	yamlPath := filepath.Join(root, "sproxy.yaml")
	if err := os.WriteFile(yamlPath, []byte("storage_root: "+storageRoot+"\n"), 0o600); err != nil {
		t.Fatalf("写配置: %v", err)
	}
	overlayPath := config.CachePoolsOverlayPath(storageRoot)
	if err := os.MkdirAll(filepath.Dir(overlayPath), 0o700); err != nil {
		t.Fatalf("建目录: %v", err)
	}
	// 坏 YAML。
	if err := os.WriteFile(overlayPath, []byte("pools: [oops"), 0o600); err != nil {
		t.Fatalf("写坏覆盖文件: %v", err)
	}

	cmd := &cobra.Command{Use: "test"}
	registerConfigFlagsForTest(cmd)
	cfgFile = yamlPath
	cfgProvider = nil

	if _, err := buildServerConfig(cmd); err != nil {
		t.Fatalf("覆盖文件损坏不得阻断启动：%v", err)
	}
}

// TestBuildServerConfig_SkipsInvalidOverlayPool 锁定「非法的 UI 池被跳过而不是让整个启动失败」。
func TestBuildServerConfig_SkipsInvalidOverlayPool(t *testing.T) {
	root := t.TempDir()
	storageRoot := filepath.Join(root, "data")
	yamlPath := filepath.Join(root, "sproxy.yaml")
	if err := os.WriteFile(yamlPath, []byte("storage_root: "+storageRoot+"\n"), 0o600); err != nil {
		t.Fatalf("写配置: %v", err)
	}
	// 两个池：前者盘路径与 storage_root 重叠（非法），后者合法。
	overlay := []config.CachePoolConfig{
		{Name: "bad", Storages: []config.CacheStorageConfig{
			{Path: storageRoot, MaxBytes: 1048576}}},
		{Name: "good", Storages: []config.CacheStorageConfig{
			{Path: filepath.Join(root, "good-cache"), MaxBytes: 1048576}}},
	}
	if err := config.SaveCachePoolsOverlay(config.CachePoolsOverlayPath(storageRoot), overlay); err != nil {
		t.Fatalf("写覆盖文件: %v", err)
	}

	cmd := &cobra.Command{Use: "test"}
	registerConfigFlagsForTest(cmd)
	cfgFile = yamlPath
	cfgProvider = nil

	cfg, err := buildServerConfig(cmd)
	if err != nil {
		t.Fatalf("单个非法 UI 池不得阻断启动：%v", err)
	}
	if _, ok := cfg.CachePoolByName("bad"); ok {
		t.Fatal("非法 UI 池必须被跳过（否则启动即 fail-closed 失败）")
	}
	if _, ok := cfg.CachePoolByName("good"); !ok {
		t.Fatal("合法 UI 池必须保留")
	}
}

// registerConfigFlagsForTest 注册 buildServerConfig 读取的 flag（否则 GetString 取默认值）。
func registerConfigFlagsForTest(cmd *cobra.Command) {
	cmd.Flags().String(flagAddr, "", "")
	cmd.Flags().String(flagStorageRoot, "", "")
	cmd.Flags().Bool(flagNoTLS, false, "")
	cmd.Flags().Bool(flagAllowNoAuth, false, "")
}

// TestReportUICachePoolsOverlay_LogsAfterPipelineReady 锁定「恢复结论必须写进正式日志管线」。
//
// 真实缺陷（2026-12-04 生产实测）：`buildServerConfig` 在 `initLoggerStrict` **之前**执行，
// 那一刻的 slog.Info 只落 stdout（`/tmp/spX.out`）。运维查 `logging.file` 只会看到「没有任何
// 缓存池恢复记录」⇒ 与「池没恢复」无法区分。用户报告的「接口创建的重启后好像没了」正是这条
// 可观测性缺口放大的误判。
func TestReportUICachePoolsOverlay_LogsAfterPipelineReady(t *testing.T) {
	// 不能并行：uiPoolsRestored 是启动期包级暂存（单 goroutine 语义，测试需串行）。
	prev := uiPoolsRestored
	t.Cleanup(func() { uiPoolsRestored = prev })

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	uiPoolsRestored = struct{ added, skipped, rejected, err string }{
		added:    "probe-cli,tmp",
		skipped:  "mydisk-cipher",
		rejected: "bad: path 重叠",
		err:      "",
	}
	reportUICachePoolsOverlay(logger)
	got := buf.String()
	for _, want := range []string{"已恢复 Web UI 创建的缓存池", "probe-cli,tmp", "mydisk-cipher", "不合法"} {
		if !strings.Contains(got, want) {
			t.Fatalf("日志缺少 %q:\n%s", want, got)
		}
	}
	// 消费后必须清空（避免下一次启动/测试读到上一次的结论）。
	if uiPoolsRestored.added != "" || uiPoolsRestored.skipped != "" || uiPoolsRestored.err != "" {
		t.Fatalf("消费后应清空暂存：%+v", uiPoolsRestored)
	}
	// 无恢复时不得输出噪音。
	buf.Reset()
	reportUICachePoolsOverlay(logger)
	if buf.Len() != 0 {
		t.Fatalf("无恢复时不应输出：%s", buf.String())
	}
}

// TestRunServerMain_ReportsOverlayAfterLoggerInit 是**接线守卫**：只看函数本身测不出「没被调用」。
//
// 判据（源码顺序断言，本仓 R67 门禁自测同款做法）：
//  1. `runServerMain` 里必须出现 `initLoggerStrict(cfg)` 与 `reportUICachePoolsOverlay(logger)`；
//  2. 后者的位置必须在**前者之后** —— 放到之前就又回到「日志只落 stdout」的老问题。
func TestRunServerMain_ReportsOverlayAfterLoggerInit(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("root.go")
	if err != nil {
		t.Fatalf("读 root.go: %v", err)
	}
	body := string(src)
	initIdx := strings.Index(body, "initLoggerStrict(cfg)")
	callIdx := strings.Index(body, "reportUICachePoolsOverlay(logger)")
	if initIdx < 0 {
		t.Fatal("root.go 中找不到 initLoggerStrict(cfg)（启动日志管线装配点已改名？）")
	}
	if callIdx < 0 {
		t.Fatal("root.go 中找不到 reportUICachePoolsOverlay(logger) 调用（恢复结论不会进 logging.file）")
	}
	if callIdx < initIdx {
		t.Fatal("reportUICachePoolsOverlay 必须在 initLoggerStrict 之后调用，否则日志只落 stdout")
	}
}
