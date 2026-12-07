// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package viperload 承载**配置文件加载骨架**的唯一实现（YAML 路径 + 环境变量前缀
// + 「文件不存在不是错误」的读入语义）。
//
// 为什么需要（2026-12-05 收敛）：`cmd/sproxy` 与 `cmd/sclient` 的配置 provider 各自
// 写了一份完全相同的骨架（viper.New → SetConfigFile/SetConfigType → SetEnvPrefix →
// AutomaticEnv → ReadInConfig + 容忍不存在 + Warn），差别只有 env 前缀与解码钩子。
//
// 这属于**配置加载语义**：容忍不存在的判据（`viper.ConfigFileNotFoundError` 与
// `os.IsNotExist` 两种形态）一旦在一处改动，另一处就会表现为「启动即失败」——
// 而它恰恰是「零配置也能跑」的前提。
package viperload

import (
	"errors"
	"log/slog"
	"os"

	"github.com/spf13/viper"
)

// Option 调整 viper 构造方式（如注入解码钩子）。
type Option func(*options)

type options struct {
	viperOpts []viper.Option
}

// WithViperOptions 透传 viper 自身的构造选项（如 `viper.WithDecodeHook(hook)`）。
//
// 不直接暴露 `viper.Option` 是为了让本包保持「构造骨架」的单一职责：调用方要什么
// 钩子就传什么，本包不解释钩子语义。
func WithViperOptions(opts ...viper.Option) Option {
	return func(o *options) { o.viperOpts = append(o.viperOpts, opts...) }
}

// New 创建 viper 实例并读入配置：
//
//   - 配置文件类型固定为 yaml（本仓全部配置都是 YAML）；
//   - 环境变量前缀 enviromentPrefix（如 "SPROXY" / "SCLIENT"）+ AutomaticEnv；
//   - **文件不存在不是错误**（零配置可启动）；其它读入错误只 Warn，不中断启动
//     （启动期 schema 校验负责拒绝非法配置）。
//
// envPrefix 为空表示该进程不读环境变量（保留给纯文件场景）。
func New(cfgFile, envPrefix string, opts ...Option) *viper.Viper {
	o := options{}
	for _, opt := range opts {
		opt(&o)
	}
	v := viper.NewWithOptions(o.viperOpts...)
	v.SetConfigFile(cfgFile)
	v.SetConfigType("yaml")
	if envPrefix != "" {
		v.SetEnvPrefix(envPrefix)
		v.AutomaticEnv()
	}

	if err := v.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		if !errors.As(err, &notFound) && !os.IsNotExist(err) {
			slog.Warn("读取配置文件出错", "path", cfgFile, "error", err)
		}
	}
	return v
}
