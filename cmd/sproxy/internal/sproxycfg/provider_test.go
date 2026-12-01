// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sproxycfg_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sproxy/internal/sproxycfg"
	"github.com/cocomhub/sproxy/pkg/provider"
	"github.com/cocomhub/sproxy/pkg/server"
)

func TestNew_NoConfigFile(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	vp := sproxycfg.New(filepath.Join(t.TempDir(), "nonexistent.yaml"))
	if vp == nil {
		t.Fatal("New() 文件不存在时应返回非 nil ViperProvider")
	}
	// 不应 panic，Unmarshal 到空结构体也不应报错
	var cfg struct {
		Addr string `mapstructure:"addr"`
	}
	if err := vp.Unmarshal(&cfg); err != nil {
		t.Fatalf("Unmarshal 空配置不应报错: %v", err)
	}
}

func TestNew_WithConfigFile(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	yamlContent := `
addr: ":19000"
storage_root: "/tmp/uploads"
logging:
  level: "debug"
  format: "json"
  file: "/var/log/sproxy.log"
  max_size: "10MiB"
  max_archives: 3
`
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0644); err != nil {
		t.Fatal(err)
	}

	vp := sproxycfg.New(cfgPath)
	if vp == nil {
		t.Fatal("New() 有效配置文件时应返回非 nil ViperProvider")
	}

	var cfg struct {
		Addr        string `mapstructure:"addr"`
		StorageRoot string `mapstructure:"storage_root"`
		Logging     struct {
			Level       string          `mapstructure:"level"`
			Format      string          `mapstructure:"format"`
			File        string          `mapstructure:"file"`
			MaxSize     server.ByteSize `mapstructure:"max_size"`
			MaxArchives int             `mapstructure:"max_archives"`
		} `mapstructure:"logging"`
	}
	if err := vp.Unmarshal(&cfg); err != nil {
		t.Fatalf("Unmarshal 应成功: %v", err)
	}
	if cfg.Addr != ":19000" {
		t.Errorf("addr = %q, want %q", cfg.Addr, ":19000")
	}
	if cfg.StorageRoot != "/tmp/uploads" {
		t.Errorf("storage_root = %q, want %q", cfg.StorageRoot, "/tmp/uploads")
	}
	if cfg.Logging.Level != "debug" || cfg.Logging.Format != "json" {
		t.Errorf("logging = %+v, want level=debug/format=json", cfg.Logging)
	}
	if cfg.Logging.File != "/var/log/sproxy.log" || cfg.Logging.MaxArchives != 3 {
		t.Errorf("logging.file/max_archives 解码错误: %+v", cfg.Logging)
	}
	// ByteSize hook 对 logging.max_size 同样生效（"10MiB" → 10485760）。
	if got := int64(cfg.Logging.MaxSize); got != 10<<20 {
		t.Errorf("logging.max_size = %d, want %d", got, 10<<20)
	}
}

// TestViperUnmarshal_ByteSizeHumanReadable 验证 viper 路径（真实 YAML 文件）下
// owner_quotas/bucket_limits/vol_capacity 支持人类可读大小（ByteSize hook 生效）。
func TestViperUnmarshal_ByteSizeHumanReadable(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	yamlContent := `
storage_root: "./storage"
owner_quotas:
  "*": "5GiB"
  alice: "2GB"
  bob: "1.5MiB"
  anonymous: 1073741824
bucket_limits:
  user/videos/hd: "10MiB"
volumes:
  - name: disk1
    root: /mnt/d1
    vol_capacity: "500GB"
`
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0644); err != nil {
		t.Fatal(err)
	}

	vp := sproxycfg.New(cfgPath)
	var cfg server.Config
	if err := vp.Unmarshal(&cfg); err != nil {
		t.Fatalf("Unmarshal 应成功: %v", err)
	}
	if got := cfg.OwnerQuotaFor("*"); got != 5<<30 {
		t.Errorf("OwnerQuotaFor(*)=%d want %d (5GiB)", got, 5<<30)
	}
	if got := cfg.OwnerQuotaFor("alice"); got != 2*1000*1000*1000 {
		t.Errorf("OwnerQuotaFor(alice)=%d want %d (2GB)", got, 2*1000*1000*1000)
	}
	if got := cfg.OwnerQuotaFor("bob"); got != int64(1.5*1024*1024) {
		t.Errorf("OwnerQuotaFor(bob)=%d want %d (1.5MiB)", got, int64(1.5*1024*1024))
	}
	if got := cfg.OwnerQuotaFor("anonymous"); got != 1073741824 {
		t.Errorf("OwnerQuotaFor(anonymous)=%d want 1073741824（纯数字）", got)
	}
	if got := cfg.BucketLimits["user/videos/hd"]; got != 10<<20 {
		t.Errorf("BucketLimits[user/videos/hd]=%d want %d (10MiB)", got, 10<<20)
	}
	if len(cfg.Volumes) != 1 || int64(cfg.Volumes[0].VolCapacity) != 500*1000*1000*1000 {
		t.Errorf("Volumes[0].VolCapacity=%d want %d (500GB)", int64(cfg.Volumes[0].VolCapacity), 500*1000*1000*1000)
	}
}

// TestViperUnmarshal_ByteSizeBadValue 验证 viper 路径非法人类可读值解码失败（fail-closed）。
func TestViperUnmarshal_ByteSizeBadValue(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	yamlContent := `
owner_quotas:
  alice: "5XB"
`
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0644); err != nil {
		t.Fatal(err)
	}

	vp := sproxycfg.New(cfgPath)
	var cfg server.Config
	if err := vp.Unmarshal(&cfg); err == nil {
		t.Fatal("非法人类可读大小应解码失败")
	}
}

func TestRefresh(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")

	// 写入初始配置
	yamlInitial := `addr: ":18080"`
	if err := os.WriteFile(cfgPath, []byte(yamlInitial), 0644); err != nil {
		t.Fatal(err)
	}

	vp := sproxycfg.New(cfgPath)

	// 修改配置文件
	yamlUpdated := `addr: ":19090"`
	if err := os.WriteFile(cfgPath, []byte(yamlUpdated), 0644); err != nil {
		t.Fatal(err)
	}

	// Refresh 重读配置
	if err := vp.Refresh(); err != nil {
		t.Fatalf("Refresh 应成功: %v", err)
	}

	var cfg struct {
		Addr string `mapstructure:"addr"`
	}
	if err := vp.Unmarshal(&cfg); err != nil {
		t.Fatalf("Unmarshal 应成功: %v", err)
	}
	if cfg.Addr != ":19090" {
		t.Errorf("Refresh 后 addr = %q, want %q", cfg.Addr, ":19090")
	}
}

func TestSet_and_Unmarshal(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	vp := sproxycfg.New(filepath.Join(t.TempDir(), "nonexistent.yaml"))

	// 通过 Set 设置配置值
	vp.Set("addr", ":18888")
	vp.Set("logging.level", "warn")

	var cfg struct {
		Addr    string `mapstructure:"addr"`
		Logging struct {
			Level string `mapstructure:"level"`
		} `mapstructure:"logging"`
	}
	if err := vp.Unmarshal(&cfg); err != nil {
		t.Fatalf("Unmarshal 应成功: %v", err)
	}
	if cfg.Addr != ":18888" {
		t.Errorf("addr = %q, want %q", cfg.Addr, ":18888")
	}
	if cfg.Logging.Level != "warn" {
		t.Errorf("log_level = %q, want %q", cfg.Logging.Level, "warn")
	}
}

func TestInterfaceCheck(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	// 运行时验证 ViperProvider 实现了 Provider 和 Refresher 接口
	vp := sproxycfg.New(filepath.Join(t.TempDir(), "nonexistent.yaml"))

	var _ provider.Provider = vp
	var _ provider.Refresher = vp
	// 如果能编译到这里，说明接口满足
}

// TestViperUnmarshal_ACMEMapstructure 验证 viper 路径下 ACME 配置的 mapstructure 标签
// 与 yaml 键名一致（I31 回归）。此前 ACMEConfig.HTTP01/HTTP01Port 的 mapstructure 标签
// 写成 http_01/http_01_port，与 yaml 键 http01/http01_port 不一致，导致 viper 解码
// 恒为默认值（HTTP01 恒 false、HTTP01Port 恒空串）。
//
// 必须使用真实 viper（本包）而非 yaml.Unmarshal：pkg/server 的 yaml 路径不受标签漂移影响，
// 只有 viper 的 mapstructure 路径会静默丢值。
func TestViperUnmarshal_ACMEMapstructure(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	yamlContent := `
tls:
  acme:
    http01: true
    http01_port: 80
`
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0644); err != nil {
		t.Fatal(err)
	}

	vp := sproxycfg.New(cfgPath)
	cfg, err := server.LoadFromProvider(vp)
	if err != nil {
		t.Fatalf("LoadFromProvider: %v", err)
	}
	if !cfg.TLS.ACME.HTTP01 {
		t.Error("ACME.HTTP01 viper 解码失败：http01: true 未被还原")
	}
	if cfg.TLS.ACME.HTTP01Port != "80" {
		t.Errorf("ACME.HTTP01Port viper 解码失败：want %q, got %q", "80", cfg.TLS.ACME.HTTP01Port)
	}
}

// TestStaleLoggingKeys 锁定「旧的顶层日志键要被识别出来并告警」。
//
// 背景：2026-12 起日志配置改为 `logging` 段，旧顶层 `log_level` / `log_format` **不再生效**
// （不兼容迁移）。若只是静默忽略，运维会以为 `log_level: debug` 还在起作用——排查时
// 白白浪费一轮。因此装配层必须能探测出这些遗留键并响亮告警。
func TestStaleLoggingKeys(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "legacy.yaml")
	legacy := `
addr: ":19000"
log_level: "debug"
log_format: "json"
`
	if err := os.WriteFile(cfgPath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	got := sproxycfg.New(cfgPath).StaleLoggingKeys()
	want := []string{"log_level", "log_format"}
	if len(got) != len(want) {
		t.Fatalf("StaleLoggingKeys() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("StaleLoggingKeys() = %v, want %v", got, want)
		}
	}
}

// TestStaleLoggingKeys_NoneForNewForm 锁定新形态（logging 段）不误报。
func TestStaleLoggingKeys_NoneForNewForm(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "new.yaml")
	modern := `
addr: ":19000"
logging:
  level: "debug"
  format: "json"
`
	if err := os.WriteFile(cfgPath, []byte(modern), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sproxycfg.New(cfgPath).StaleLoggingKeys(); len(got) != 0 {
		t.Fatalf("新配置不应报告遗留键，got %v", got)
	}
}
