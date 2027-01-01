// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// config_load.go 是**加载与保存**：LoadFromProvider（从 provider 解码 + 默认值 + 校验）、
// LoadConfig（配置文件路径版本，保留供测试兼容）、SaveConfig（0600 落盘，含敏感信息策略说明）。
//
// 拆分说明见 config.go 顶部。

package config

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/provider"
	"gopkg.in/yaml.v3"
)

// ConfigDirProvider 可由配置提供者实现，告知配置文件所在目录
// （用于自动发现路径变量文件与相对 base_dir 解析）。
type ConfigDirProvider interface {
	ConfigDir() string
}

// ConfigKeyPresenceProvider 可由配置提供者实现，用于区分显式配置键与 Default() 合成值。
type ConfigKeyPresenceProvider interface {
	HasConfigKey(key string) bool
}

// LoadFromProvider 从 provider.Provider 解码配置，设置默认值并校验。
func LoadFromProvider(p provider.Provider) (*Config, error) {
	cfg := Default()
	if err := p.Unmarshal(cfg); err != nil {
		return nil, fmt.Errorf("配置解码失败: %w", err)
	}
	if kp, ok := p.(ConfigKeyPresenceProvider); ok && !kp.HasConfigKey("volumes") {
		cfg.Volumes = nil // 未显式配置 volumes：交给 SetDefaults 按 storage_root 合成默认卷
	}
	if verr := checkConfigVersion(cfg.ConfigVersion); verr != nil {
		return nil, fmt.Errorf("配置校验失败: %w", verr)
	}
	cfg.SetDefaults()
	pathOpts := PathLoadOptions{}
	if cdp, ok := p.(ConfigDirProvider); ok {
		pathOpts.ConfigDir = cdp.ConfigDir()
	}
	if err := resolveConfigPaths(cfg, pathOpts); err != nil {
		return nil, fmt.Errorf("配置路径解析失败: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	// allow_ips 已启用但未含回环：运维本机可能因误配被锁死——启动打印响亮告警
	// （设计文档 docs/archive/2026-09-24-ip-whitelist.md 风险 2；回环仍须显式在白名单，无自动放行双通道）。
	if len(cfg.Auth.AllowIPs) > 0 && !netutil.AllowIPsCoverLoopback(cfg.Auth.AllowIPs) {
		slog.Warn("auth.allow_ips 已启用但未包含 127.0.0.1/::1——运维本机来源将被 403，请确认有意为之")
	}
	return cfg, nil
}

// LoadConfig 加载配置文件。路径为空或文件不存在时返回默认配置，不自动创建文件。
func LoadConfig(path string) (*Config, error) {
	return LoadConfigWithOptions(path, PathLoadOptions{})
}

// LoadConfigWithOptions 加载配置文件并解析路径变量/相对路径锚点。
func LoadConfigWithOptions(path string, opts PathLoadOptions) (*Config, error) {
	if strings.TrimSpace(opts.ConfigDir) == "" && path != "" {
		opts.ConfigDir = filepath.Dir(path)
	}
	if path == "" {
		cfg := Default()
		if err := resolveConfigPaths(cfg, opts); err != nil {
			return nil, fmt.Errorf("配置路径解析失败: %w", err)
		}
		return cfg, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			cfg := Default()
			if rerr := resolveConfigPaths(cfg, opts); rerr != nil {
				return nil, fmt.Errorf("配置路径解析失败: %w", rerr)
			}
			return cfg, nil
		}
		return nil, fmt.Errorf("读取配置文件失败: %w", err)
	}
	return LoadConfigBytesWithOptions(data, opts)
}

// LoadConfigBytes 从已读取的原始 YAML 字节加载配置（供 backup 等需要同一份字节做
// 解析与归档的调用方使用，避免读文件两次导致解析配置与归档原文不一致）。
func LoadConfigBytes(data []byte) (*Config, error) {
	return LoadConfigBytesWithOptions(data, PathLoadOptions{})
}

// LoadConfigBytesWithOptions 按给定路径变量选项加载原始 YAML 字节。
func LoadConfigBytesWithOptions(data []byte, opts PathLoadOptions) (*Config, error) {
	cfg := Default()
	if len(data) == 0 {
		if err := resolveConfigPaths(cfg, opts); err != nil {
			return nil, fmt.Errorf("配置路径解析失败: %w", err)
		}
		return cfg, nil
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件失败: %w", err)
	}
	if !yamlHasTopLevelKey(data, "volumes") {
		cfg.Volumes = nil
	}
	if verr := checkConfigVersion(cfg.ConfigVersion); verr != nil {
		return nil, fmt.Errorf("配置校验失败: %w", verr)
	}
	cfg.SetDefaults()
	if err := resolveConfigPaths(cfg, opts); err != nil {
		return nil, fmt.Errorf("配置路径解析失败: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("配置校验失败: %w", err)
	}
	if len(cfg.Auth.AllowIPs) > 0 && !netutil.AllowIPsCoverLoopback(cfg.Auth.AllowIPs) {
		slog.Warn("auth.allow_ips 已启用但未包含 127.0.0.1/::1——运维本机来源将被 403，请确认有意为之")
	}
	return cfg, nil
}

func SaveConfig(cfg *Config, path string) error {
	// 敏感信息策略（「AuthToken 脱敏」项的审计结论，2026-09-14）：
	//   - 落盘**必须**含明文密钥（tunnel_key / access_keys[].secret / api_keys[].key 等），
	//     否则重启后无法工作；故配置文件本身不脱敏，靠 0600 权限约束（见下方 os.WriteFile）。
	//   - 需脱敏的是对外**展示**面：客户端配置回显走 pkg/client.HandleConfigShow（S49 凭据全掩）；
	//     服务端当前无 config dump 通道，若将来新增（如 `sproxy config show`）必须复用同一掩码约定。
	//   - 日志面：装配层只打印白名单字段（cmd/sproxy/root.go 的 config loaded / TLS enabled），
	//     不整体 dump Config，故无密钥入日志路径。
	// 另：本文件已无 AuthToken 字段（术语已由 AccessKey 替代），旧待办所指对象不存在。
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}

	if err := os.WriteFile(path, data, 0600); err != nil {
		return fmt.Errorf("写入配置文件失败: %w", err)
	}

	return nil
}

func yamlHasTopLevelKey(data []byte, key string) bool {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return true
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return true
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == key {
			return true
		}
	}
	return false
}
