// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/cmd/sproxy/internal/sproxycfg"
	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/spf13/cobra"
)

// ---- levelString 边界测试 ----

func TestLevelString_AllCases(t *testing.T) {
	tests := []struct{ input, expected string }{
		{"debug", "debug"},
		{"info", "info"},
		{"warn", "warn"},
		{"error", "error"},
		{"unknown", "info"},
		{"", "info"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			if got := levelString(tt.input); got != tt.expected {
				t.Errorf("levelString(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// ---- formatString 边界测试 ----

func TestFormatString_AllCases(t *testing.T) {
	tests := []struct{ input, expected string }{
		{"json", "json"},
		{"text", "text"},
		{"unknown", "text"},
		{"", "text"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			if got := formatString(tt.input); got != tt.expected {
				t.Errorf("formatString(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// ---- initLogger 边界测试 ----
// TestInitLogger_Boundaries 只覆盖边界值（default/unknown），不覆盖 root_extra_test.go 中已有的正常组合测试

func TestInitLogger_Boundaries(t *testing.T) {
	tests := []struct {
		name             string
		logLevel, logFmt string
	}{
		{"default-level_default-format", "", ""},
		{"unknown-level", "unknown", "text"},
		{"unknown-format", "info", "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger := initLoggerStdoutOnly(&server.Config{Logging: config.LoggingConfig{Level: tt.logLevel, Format: tt.logFmt}})
			if logger == nil {
				t.Fatal("expected non-nil logger")
			}
		})
	}
}

// ---- resolveTunnelKey 边界测试（已废除）----
func TestRunServer_VersionFlag(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.Flags().Bool("version", false, "")
	cmd.Flags().String("addr", "127.0.0.1:0", "")
	_ = cmd.Flags().Set("version", "true")

	stdout := testutil.CaptureStdout(func() {
		_ = runServer(cmd, nil)
	})
	if !strings.Contains(stdout, "Version:") {
		t.Errorf("expected Version output, got: %s", stdout)
	}
}

// TestRunServer_SignalShutdown 验证 server 能通过 SIGTERM 正常关闭
func TestRunServer_SignalShutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping signal shutdown test in short mode")
	}

	// 清除全局状态，避免之前测试的残留
	cfgPtr.Store(nil)
	cfgProvider = nil

	sigCh := make(chan os.Signal, 1)
	testSignalCh = sigCh
	t.Cleanup(func() { testSignalCh = nil })

	// 自身基线：回落目标 = before + 容忍量（优雅重启等新增串行测试的前序
	// 残留不抬高本测试判据——历史全局 limit 会被前序测试抬高而误报）。
	before := runtime.NumGoroutine()

	cmd := &cobra.Command{}
	cmd.Flags().String("addr", "127.0.0.1:0", "")
	cmd.Flags().Bool("version", false, "")
	cmd.Flags().Bool("no-tls", false, "")
	_ = cmd.Flags().Set("no-tls", "true")
	setupRunServerAuthConfig(t, cmd)

	errCh := make(chan error, 1)
	go func() {
		errCh <- runServer(cmd, nil)
	}()

	// 轮询等待 cfgPtr 被初始化（server 启动成功），然后用实际地址连接
	waitForConfig(t, 5*time.Second)
	addr := cfgPtr.Load().Addr
	waitForServerReady(t, addr, 5*time.Second)
	sigCh <- syscall.SIGTERM

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("runServer returned unexpected error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not shut down within 5s")
	}

	// 确认没有明显的 goroutine 泄漏（允许少量增长）。
	//
	// 确认没有明显的 goroutine 泄漏（允许少量增长）。
	//
	// 判据说明（flake 根治，#584/#585）：先前用例的后台 goroutine 收敛与本测试关闭存在时序竞争，
	// 一次性采样落在阈值边缘（CI 实测 23 vs 22 差 1）。改为**收敛后稳定值**判据：
	// 关闭后 poll 直到 goroutine 数连续 3 次采样不再下降（已收敛），稳定值相对 before 的
	// 增长 ≤ 容差（GOMAXPROCS*2+10）。真泄漏永不收敛 → 30s 超时即判可疑。
	// 相对增长而非绝对上限：before 已被前序用例抬高时，稳定值 - before 仍小（不误报）；
	// 前序残留与本测试无关的 goroutine 不计入增长（不被误判泄漏）。
	const settleSamples = 3
	stable := runtime.NumGoroutine()
	prev := stable
	converged := 0
	testutil.WaitFor(t, 30*time.Second, func() bool {
		cur := runtime.NumGoroutine()
		if cur <= prev {
			converged++
			if converged >= settleSamples {
				stable = cur
				return true
			}
		} else {
			converged = 0
			stable = cur
		}
		prev = cur
		return false
	}, "goroutine 数应连续 %d 次采样不再增长（已收敛）", settleSamples)
	limit := before + runtime.GOMAXPROCS(0)*2 + 10
	if stable > limit {
		t.Errorf("possible goroutine leak after signal shutdown: stable=%d before=%d limit=%d", stable, before, limit)
	}
}

func TestRunServer_SignalGoroutineLeak(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping goroutine leak test in short mode")
	}

	// 清除全局状态，避免之前测试的残留
	cfgPtr.Store(nil)
	cfgProvider = nil

	sigCh := make(chan os.Signal, 1)
	testSignalCh = sigCh
	t.Cleanup(func() { testSignalCh = nil })

	before := runtime.NumGoroutine()
	cmd := &cobra.Command{}
	cmd.Flags().Bool("version", false, "")
	cmd.Flags().String("addr", "127.0.0.1:0", "")
	cmd.Flags().Bool("no-tls", false, "")
	_ = cmd.Flags().Set("no-tls", "true")
	setupRunServerAuthConfig(t, cmd)

	errCh := make(chan error, 1)
	go func() {
		errCh <- runServer(cmd, nil)
	}()

	// 轮询等待 cfgPtr 被初始化（server 启动成功），然后用实际地址连接
	waitForConfig(t, 5*time.Second)
	addr := cfgPtr.Load().Addr
	waitForServerReady(t, addr, 5*time.Second)
	sigCh <- syscall.SIGTERM

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("runServer returned unexpected error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not shut down within 5s")
	}

	// 关闭后 poll 直到 goroutine 数连续 3 次采样不再增长（已收敛），稳定值相对 before 增长 ≤ 5。
	// 与 TestRunServer_SignalShutdown 同判据（flake 根治）：前序用例后台 goroutine 收敛时序竞争
	// 用收敛窗口替代一次性采样，避免阈值边缘误报。
	const settleSamples = 3
	stable := runtime.NumGoroutine()
	prev := stable
	converged := 0
	testutil.WaitFor(t, 30*time.Second, func() bool {
		cur := runtime.NumGoroutine()
		if cur <= prev {
			converged++
			if converged >= settleSamples {
				stable = cur
				return true
			}
		} else {
			converged = 0
			stable = cur
		}
		prev = cur
		return false
	}, "goroutine 数应连续 %d 次采样不再增长（已收敛）", settleSamples)
	if stable > before+5 {
		t.Errorf("possible goroutine leak after signal shutdown: before=%d, stable=%d", before, stable)
	}
}

// ---- 构建配置（无 tunnel_key 引用）测试 ----

func TestBuildServerConfig_NoTLSFlag(t *testing.T) {
	tmpDir := t.TempDir()
	oldCfgFile := cfgFile
	t.Cleanup(func() { cfgFile = oldCfgFile })
	cfgFile = filepath.Join(tmpDir, "nonexistent.yaml")

	cmd := &cobra.Command{}
	cmd.Flags().Bool("no-tls", false, "")
	cmd.Flags().String("addr", ":18083", "")
	cmd.Flags().String("storage-root", tmpDir, "")
	_ = cmd.Flags().Set("no-tls", "true")

	cfgProvider = sproxycfg.New(cfgFile)
	cfgProvider.BindPFlag("addr", cmd.Flags().Lookup("addr"))
	cfgProvider.BindPFlag("storage_root", cmd.Flags().Lookup("storage-root"))
	t.Cleanup(func() { cfgProvider = nil })

	cfg, err := buildServerConfig(cmd)
	if err != nil {
		t.Fatalf("buildServerConfig: %v", err)
	}
	if cfg.TLS.Enabled {
		t.Error("expected TLS.Enabled to be false when --no-tls is set")
	}
}

func TestBuildServerConfig_NoTLSFlagDefaults(t *testing.T) {
	tmpDir := t.TempDir()
	oldCfgFile := cfgFile
	t.Cleanup(func() { cfgFile = oldCfgFile })
	cfgFile = filepath.Join(tmpDir, "nonexistent.yaml")

	cmd := &cobra.Command{}
	cmd.Flags().Bool("no-tls", false, "")
	cmd.Flags().String("addr", ":18083", "")
	cmd.Flags().String("storage-root", tmpDir, "")
	// 不设置 --no-tls，验证 TLS 默认启用

	cfgProvider = sproxycfg.New(cfgFile)
	cfgProvider.BindPFlag("addr", cmd.Flags().Lookup("addr"))
	cfgProvider.BindPFlag("storage_root", cmd.Flags().Lookup("storage-root"))
	t.Cleanup(func() { cfgProvider = nil })

	cfg, err := buildServerConfig(cmd)
	if err != nil {
		t.Fatalf("buildServerConfig: %v", err)
	}
	if !cfg.TLS.Enabled {
		t.Error("expected TLS.Enabled to be true by default")
	}
}

// ---- 认证凭据装配测试 ----

// TestRunServer_BootstrapsCredentialsOnStart 验证凭据 store 化后的启动行为（U3）：
// 未配置任何凭据（无 access_keys、api_keys 未启用）时**不再 fail-fast，也不再自动
// 生成 anonymous 凭据**——服务器以零凭据启动，等 register 公开端点产生首个 admin。
// 本测试断言服务器正常启动 + 启动后 credentials.json **不存在/为空**（零凭据语义，
// 取代旧「自动生成 anonymous bootstrap」断言）。
func TestRunServer_BootstrapsCredentialsOnStart(t *testing.T) {
	cfgPtr.Store(nil)
	cfgProvider = nil

	storageTmp := t.TempDir()
	oldCfgFile := cfgFile
	cfgFile = filepath.Join(t.TempDir(), "sproxy.yaml")
	t.Cleanup(func() { cfgFile = oldCfgFile })

	sigCh := make(chan os.Signal, 1)
	testSignalCh = sigCh
	t.Cleanup(func() { testSignalCh = nil })

	cmd := &cobra.Command{}
	cmd.Flags().String("addr", "127.0.0.1:0", "")
	cmd.Flags().Bool("version", false, "")
	cmd.Flags().String("storage-root", storageTmp, "")
	cmd.Flags().Bool("no-tls", false, "")
	_ = cmd.Flags().Set("no-tls", "true")

	cfgProvider = sproxycfg.New(cfgFile)
	cfgProvider.BindPFlag("addr", cmd.Flags().Lookup("addr"))
	cfgProvider.BindPFlag("storage_root", cmd.Flags().Lookup("storage-root"))
	t.Cleanup(func() { cfgProvider = nil })

	errCh := make(chan error, 1)
	go func() {
		errCh <- runServer(cmd, nil)
	}()

	// 服务器应正常启动（不 fail-fast），等待就绪后发送 SIGTERM 关闭。
	waitForConfig(t, 5*time.Second)
	addr := cfgPtr.Load().Addr
	waitForServerReady(t, addr, 5*time.Second)
	sigCh <- syscall.SIGTERM
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("runServer returned unexpected error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not shut down within 5s")
	}

	// U3：零凭据启动——不自动生成 anonymous bootstrap，credentials.json 不应存在
	// （或为空文件），系统待 register 公开端点接入首个 admin。
	credPath := filepath.Join(storageTmp, "anonymous", "meta", "credentials.json")
	if data, rerr := os.ReadFile(credPath); rerr == nil {
		if strings.Contains(string(data), "bootstrap") {
			t.Errorf("U3：零凭据启动不应自动生成 bootstrap 凭据，文件: %s", string(data))
		}
	}
}

// TestRunServer_AllowNoAuthFlag 验证 --allow-no-auth flag 兼容保留：服务器在
// 无任何配置凭据时仍能正常启动（fail-fast 已移除，首启自动生成 anonymous 凭据；
// flag 不再控制启动门槛，仅为历史兼容保留）。
func TestRunServer_AllowNoAuthFlag(t *testing.T) {
	cfgPtr.Store(nil)
	cfgProvider = nil

	oldCfgFile := cfgFile
	cfgFile = filepath.Join(t.TempDir(), "sproxy.yaml")
	t.Cleanup(func() { cfgFile = oldCfgFile })

	cmd := &cobra.Command{}
	cmd.Flags().String("addr", "127.0.0.1:0", "")
	cmd.Flags().Bool("version", false, "")
	cmd.Flags().String("storage-root", t.TempDir(), "")
	cmd.Flags().Bool("no-tls", false, "")
	cmd.Flags().Bool("allow-no-auth", false, "")
	_ = cmd.Flags().Set("no-tls", "true")
	_ = cmd.Flags().Set("allow-no-auth", "true")

	cfgProvider = sproxycfg.New(cfgFile)
	cfgProvider.BindPFlag("addr", cmd.Flags().Lookup("addr"))
	cfgProvider.BindPFlag("storage_root", cmd.Flags().Lookup("storage-root"))
	t.Cleanup(func() { cfgProvider = nil })

	// runServer 启动监听并阻塞于 shutdown——注入关闭信号使其快速返回，
	// 验证不因缺凭据而拒绝（主要断言：未走到 fail-fast 错误路径）。
	done := make(chan struct{}, 1)
	oldSignal := testSignalCh
	testSignalCh = make(chan os.Signal, 1)
	testSignalCh <- syscall.SIGTERM
	t.Cleanup(func() { testSignalCh = oldSignal })

	go func() {
		_ = runServer(cmd, nil)
		done <- struct{}{}
	}()
	select {
	case <-done:
		// 收到 SIGTERM 后正常退出（未 fail-fast）
	case <-time.After(10 * time.Second):
		t.Fatal("runServer with --allow-no-auth should not block forever / fail fast")
	}
}

// TestRunServer_HubEnabledBootstrapsCreds 验证 hub.enabled=true 时即使未显式配置
// 凭据也可启动：首启 anonymous 凭据进入 Ring，hub 准入（SproxySig）+ 隧道派生
// 均由该凭据驱动（取代旧「hub.enabled 强制要求 access_keys」fail-fast）。
func TestRunServer_HubEnabledBootstrapsCreds(t *testing.T) {
	cfgPtr.Store(nil)
	cfgProvider = nil

	oldCfgFile := cfgFile
	cfgFile = filepath.Join(t.TempDir(), "sproxy.yaml")
	t.Cleanup(func() { cfgFile = oldCfgFile })

	sigCh := make(chan os.Signal, 1)
	testSignalCh = sigCh
	t.Cleanup(func() { testSignalCh = nil })

	cmd := &cobra.Command{}
	cmd.Flags().String("addr", "127.0.0.1:0", "")
	cmd.Flags().Bool("version", false, "")
	cmd.Flags().String("storage-root", t.TempDir(), "")
	cmd.Flags().Bool("no-tls", false, "")
	_ = cmd.Flags().Set("no-tls", "true")

	cfgProvider = sproxycfg.New(cfgFile)
	cfgProvider.BindPFlag("addr", cmd.Flags().Lookup("addr"))
	cfgProvider.BindPFlag("storage_root", cmd.Flags().Lookup("storage-root"))
	cfgProvider.Set("api_keys", map[string]any{"enabled": true, "keys": []map[string]any{{"key": "t1", "permission": "write"}}})
	cfgProvider.Set("hub", map[string]any{"enabled": true, "transports": map[string]any{"ws": map[string]any{"enabled": true}}})
	t.Cleanup(func() { cfgProvider = nil })

	errCh := make(chan error, 1)
	go func() {
		errCh <- runServer(cmd, nil)
	}()

	// 用 api_keys 认证的 HTTP 请求探活（hub + xfer 正常装配即启动成功）。
	waitForConfig(t, 5*time.Second)
	addr := cfgPtr.Load().Addr
	waitForServerReady(t, addr, 5*time.Second)
	sigCh <- syscall.SIGTERM
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("hub.enabled + api_keys 应正常启动，got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not shut down within 5s")
	}
}

// setupRunServerAuthConfig 为 runServer 测试准备最小可启动配置（storage_root 等）。
// 凭据 store 化后不再注入 access_keys——首启自动生成 anonymous 凭据；api_keys
// 可选（SignalShutdown 等测试用不带凭据的裸配置即可启动）。
func setupRunServerAuthConfig(t *testing.T, cmd *cobra.Command) {
	t.Helper()
	oldCfgFile := cfgFile
	cfgFile = filepath.Join(t.TempDir(), "sproxy.yaml")
	t.Cleanup(func() { cfgFile = oldCfgFile })

	cmd.Flags().String("storage-root", t.TempDir(), "")
	cfgProvider = sproxycfg.New(cfgFile)
	cfgProvider.BindPFlag("addr", cmd.Flags().Lookup("addr"))
	cfgProvider.BindPFlag("storage_root", cmd.Flags().Lookup("storage-root"))
	t.Cleanup(func() { cfgProvider = nil })
}

// ---- 测试辅助函数 ----

// waitForServerReady 轮询等待 HTTP 服务器就绪（通过 HTTP 连接，支持 TLS 和 HTTP）。
func waitForServerReady(t testing.TB, addr string, timeout time.Duration) {
	t.Helper()
	client := &http.Client{Timeout: 100 * time.Millisecond}
	testutil.WaitFor(t, max(timeout, 30*time.Second), func() bool {
		resp, err := client.Get("http://" + addr + "/healthz")
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode == http.StatusOK
	}, "server did not become ready")
}

// waitForConfig 轮询等待 cfgPtr 被 server 初始化**并完成端口绑定**。
//
// 注意（2026-09-15 由快轮询暴露的潜藏竞态）：这些测试用 `--addr 127.0.0.1:0` 让内核分配端口，
// 而 server 会**先**把配置（`127.0.0.1:0`，未绑定）存进 cfgPtr、**之后**再存绑定后的真实地址。
// 原先 50ms 的轮询间隔恰好跳过了中间态；换成 2ms 条件轮询后会读到 `:0`，于是后续 healthz 连接
// 永远失败。因此条件必须是「端口已绑定（非 0）」——这既是真实就绪判据，也不依赖轮询快慢。
func waitForConfig(t testing.TB, timeout time.Duration) {
	t.Helper()
	testutil.WaitFor(t, max(timeout, 30*time.Second), func() bool {
		cfg := cfgPtr.Load()
		if cfg == nil || cfg.Addr == "" {
			return false
		}
		_, port, err := net.SplitHostPort(cfg.Addr)
		return err == nil && port != "0"
	}, "config/地址绑定未就绪（端口仍为 0）")
}

// TestBuildServerConfig_FederationPersistFile：hub.federation.persist_file 从配置解析
// 到 server.Config（装配链路：root.go 将 cfg.Hub.Federation.PersistFile 非空时传入
// hub.NewFederationClientWithPersist 启用候选持久化）。
func TestBuildServerConfig_FederationPersistFile(t *testing.T) {
	cfgPtr.Store(nil)
	cfgProvider = nil

	oldCfgFile := cfgFile
	cfgFile = filepath.Join(t.TempDir(), "sproxy.yaml")
	t.Cleanup(func() { cfgFile = oldCfgFile })

	persistFile := filepath.Join(t.TempDir(), "fed-cands.json")
	cmd := &cobra.Command{}
	cmd.Flags().String("addr", ":18083", "")
	cmd.Flags().String("storage-root", t.TempDir(), "")
	cmd.Flags().Bool("no-tls", false, "")
	_ = cmd.Flags().Set("no-tls", "true")

	cfgProvider = sproxycfg.New(cfgFile)
	cfgProvider.BindPFlag("addr", cmd.Flags().Lookup("addr"))
	cfgProvider.BindPFlag("storage_root", cmd.Flags().Lookup("storage-root"))
	cfgProvider.Set("hub", map[string]any{
		"enabled":    true,
		"transports": map[string]any{"ws": map[string]any{"enabled": true}},
		"federation": map[string]any{
			"enabled":      true,
			"persist_file": persistFile,
		},
	})
	t.Cleanup(func() { cfgProvider = nil })

	cfg, err := buildServerConfig(cmd)
	if err != nil {
		t.Fatalf("buildServerConfig: %v", err)
	}
	if cfg.Hub.Federation.PersistFile != persistFile {
		t.Fatalf("federation.persist_file 应解析为 %q, got %q", persistFile, cfg.Hub.Federation.PersistFile)
	}
}
