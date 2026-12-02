// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package sproxycfg 提供 Viper 封装的配置提供者，供 cmd/sproxy 使用。
//
// cmd/sproxy 通过此包间接使用 Viper，不直接 import viper，
// 从而允许 pkg/server 的配置接口不依赖 Viper 类型。
package sproxycfg

import (
	"errors"
	"log/slog"
	"os"
	"reflect"

	"github.com/cocomhub/sproxy/internal/size"
	"github.com/cocomhub/sproxy/pkg/provider"
	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

// ViperProvider 包装 *viper.Viper，实现 provider.Provider 和 provider.Refresher。
type ViperProvider struct {
	v *viper.Viper
}

// New 创建并初始化 ViperProvider。
// cfgFile 是 YAML 配置文件路径；如果文件不存在则不报错。
func New(cfgFile string) *ViperProvider {
	v := viper.NewWithOptions(viper.WithDecodeHook(composedDecodeHook()))
	v.SetConfigFile(cfgFile)
	v.SetConfigType("yaml")
	v.SetEnvPrefix("SPROXY")
	v.AutomaticEnv()

	if err := v.ReadInConfig(); err != nil {
		var cfnfe viper.ConfigFileNotFoundError
		if !errors.As(err, &cfnfe) && !os.IsNotExist(err) {
			slog.Warn("读取配置文件出错", "path", cfgFile, "error", err)
		}
	}
	return &ViperProvider{v: v}
}

// Unmarshal 解码 Viper 中的配置到目标结构体，**再应用环境变量覆盖**。
//
// 覆盖必须在解码之后做：viper 的 `AutomaticEnv` 只对「已知键」（BindPFlag / 配置文件中
// 出现 / SetDefault）生效，实测 277 个标量配置项里只有 addr / storage_root 能认 env。
// 详见 env_override.go 的包注释（含实测数据）。
func (p *ViperProvider) Unmarshal(obj any) error {
	if err := p.v.Unmarshal(obj); err != nil {
		return err
	}
	return applyEnvOverrides(obj)
}

// StaleLoggingKeys 返回配置里**仍存在但已不再生效**的旧日志键（顶层 `log_level` /
// `log_format`：2026-12 起日志配置迁到 `logging` 段，旧键不再被读取）。
//
// 为什么要探测：静默忽略会让运维误以为 `log_level: debug` 还在生效，排查时浪费一轮。
// 装配层据此打印迁移告警（只告警、不中断启动——旧键本身不会造成错误行为）。
// 返回顺序固定（log_level 在前），便于日志与测试断言。
func (p *ViperProvider) StaleLoggingKeys() []string {
	if p == nil || p.v == nil {
		return nil
	}
	out := make([]string, 0, 2)
	for _, key := range []string{"log_level", "log_format"} {
		if p.v.InConfig(key) {
			out = append(out, key)
		}
	}
	return out
}

// Refresh 重新读取配置文件。
func (p *ViperProvider) Refresh() error {
	return p.v.ReadInConfig()
}

// BindPFlag 绑定 cobra flag 到 Viper key。
func (p *ViperProvider) BindPFlag(key string, flag *pflag.Flag) {
	_ = p.v.BindPFlag(key, flag)
}

// Set 直接设置 Viper key 的值，主要用于测试。
func (p *ViperProvider) Set(key string, value any) {
	p.v.Set(key, value)
}

// byteSizeDecodeHook 把 string 值（含 "5GiB"/"2GB"）解码到 server.ByteSize 字段。
// 只拦截 目标类型 == server.ByteSize 的 string 输入，其余原样透传（不吞默认 hook 行为）。
func byteSizeDecodeHook() mapstructure.DecodeHookFunc {
	return func(f reflect.Type, t reflect.Type, data any) (any, error) {
		if f.Kind() != reflect.String || t != reflect.TypeFor[server.ByteSize]() {
			return data, nil
		}
		s, ok := data.(string)
		if !ok {
			return data, nil
		}
		v, err := size.ParseSize(s)
		if err != nil {
			return nil, err
		}
		return server.ByteSize(v), nil
	}
}

// composedDecodeHook 组合 viper 默认 hook（duration + 逗号切片）与 ByteSize hook。
// viper 在 WithDecodeHook 注入后**整体替换**默认 hook 链，若不手动 Compose，
// time.Duration 字段与逗号分隔切片（如 sync_remotes 的 host:port 列表）将无法解码。
func composedDecodeHook() mapstructure.DecodeHookFunc {
	return mapstructure.ComposeDecodeHookFunc(
		mapstructure.StringToTimeDurationHookFunc(),
		mapstructure.StringToSliceHookFunc(","),
		byteSizeDecodeHook(),
	)
}

// compile-time interface checks
var _ provider.Provider = (*ViperProvider)(nil)
var _ provider.Refresher = (*ViperProvider)(nil)
