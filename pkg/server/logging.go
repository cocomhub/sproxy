// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// logging.go 是**进程级日志管线的领域侧（窄）接口**：装配层（cmd/sproxy）把
// `internal/logging.Manager` 适配成这个接口注入 RegisterRoutes，使运行期的
// `PUT /api/config` 能热更新日志级别/格式/落点，而不让 `pkg/server` 反向依赖
// 装配层或 `internal/logging` 的具体类型（R6）。
//
// 为什么需要注入而不是继续让 pkg/server 自己重建 logger（历史形态）：
//   - 旧 `rebuildLogger` 直接 `slog.NewTextHandler(os.Stdout, ...)` —— 一旦运维把日志
//     配到文件（logging.file），通过 API 调级会把日志**打回 stdout**（静默丢失落盘），
//     这是「与启动方式无关的日志」必须避免的回归；
//   - 落盘/轮转参数属于进程级装配态，领域层不应持有（也不该重开文件）。
//
// 未注入（nil）时行为保守：只重建 stdout handler（与旧版等价）。
package server

import (
	"io"
	"log/slog"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/telemetry"
)

// wrapTelemetryLogger 是「业务 logger 必须带 trace 上下文」的**唯一包装实现**
// （启动装配与运行期热更新共用）：把 handler 套上 WithContextHandler，使
// InfoContext/DebugContext 自动带 trace_id/span_id。
func wrapTelemetryLogger(l *slog.Logger) *slog.Logger {
	return slog.New(telemetry.WithContextHandler(l.Handler()))
}

// LogManager 是日志管线的窄接口（由装配层的 `internal/logging.Manager` 适配实现）。
// 只暴露**运行期可热更新**的能力：级别/格式/落点。落盘与轮转的装配决策留在装配层。
type LogManager interface {
	// Apply 应用新的日志配置。失败必须返回错误且保持原状态不变（调用方据此拒绝半应用）。
	Apply(cfg config.LoggingConfig) error
	// Logger 返回应用后的 logger（格式热更新会换实例）。
	Logger() *slog.Logger
	// Output 返回稳定写出端（审计 logger 等固定格式消费者跟随落盘切换）。
	Output() io.Writer
	// LevelName 返回当前生效级别名（debug/info/warn/error），用于回显与日志。
	LevelName() string
}

// logManagerHolder 是 LogManager 的零值可用包装（nil 安全）：未注入时全部方法退化为
// 「不接管」语义，调用点因此不必写 `if x != nil` 分支（也避免 typed-nil 陷阱）。
type logManagerHolder struct {
	outer LogManager
}

// set 判断是否已注入。
func (m logManagerHolder) set() bool { return m.outer != nil }

// initial 返回启动期的业务 logger：注入管线时以**管线当前 handler** 为底套 tracer 包装
// （不要用装配层传进来的 base —— 它的 handler 不带 logging.file 落点，会把业务日志
// 写回 stdout）；未注入时由调用方自行包装 base。
func (m logManagerHolder) initial() *slog.Logger {
	if !m.set() {
		return nil
	}
	return wrapTelemetryLogger(m.outer.Logger())
}

// refresh 在管线 Apply 之后刷新派生 logger（把 tracer 包装重新套到新 handler 上）。
func (m logManagerHolder) refresh() *slog.Logger {
	return wrapTelemetryLogger(m.outer.Logger())
}

// apply 把新日志配置交给管线（未注入 ⇒ 无操作，由调用方回退旧行为）。
func (m logManagerHolder) apply(cfg config.LoggingConfig) error {
	if !m.set() {
		return nil
	}
	return m.outer.Apply(cfg)
}
