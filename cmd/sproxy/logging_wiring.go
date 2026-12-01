// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// logging_wiring.go 把装配层的日志管线（`internal/logging.Manager`）适配成
// `pkg/server.LogManager` 窄接口注入 RegisterRoutes，并在进程退出时关闭文件 sink。
//
// 为什么需要适配层（而不是让 pkg/server 直接 import internal/logging）：
//   - `pkg/server` 是领域/装配层（G2），`internal/logging` 是进程装配细节（stdout/文件/
//     轮转的生命周期归 `cmd/sproxy`）；R6/R1 的分层约定要求领域层只看到窄接口。
//   - 适配层还负责把「管线当前 handler」重新套上 tracer 包装（见 wrapTelemetryLogger），
//     这是装配语义，不属于领域。
package main

import (
	"io"
	"log/slog"
	"sync"

	"github.com/cocomhub/sproxy/internal/logging"
	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// 进程级日志管线句柄（启动时 initLoggerStrict 写入，退出时 Close）。
// 关闭语义 = 「摘除并关闭当前实例」：天然幂等（Manager.Close 自身也幂等），
// 且不会有 Once 被别的用例/实例提前消费而漏关文件句柄的问题。
var (
	loggerMu  sync.Mutex
	loggerMgr *logging.Manager
)

// setLoggerManager 记录当前进程的日志管线（替换时关闭上一实例，防泄漏文件句柄）。
func setLoggerManager(m *logging.Manager) {
	loggerMu.Lock()
	prev := loggerMgr
	loggerMgr = m
	loggerMu.Unlock()
	if prev != nil && prev != m {
		_ = prev.Close()
	}
}

// currentLoggerManager 返回当前管线（nil = 尚未装配或已关闭）。
func currentLoggerManager() *logging.Manager {
	loggerMu.Lock()
	defer loggerMu.Unlock()
	return loggerMgr
}

// closeLoggerManager 摘除并关闭当前日志管线（幂等；进程退出前调用）。
func closeLoggerManager() {
	loggerMu.Lock()
	m := loggerMgr
	loggerMgr = nil
	loggerMu.Unlock()
	if m != nil {
		_ = m.Close()
	}
}

// logManagerAdapter 把 *logging.Manager 适配为 server.LogManager（窄接口）。
type logManagerAdapter struct {
	m *logging.Manager
}

// compile-time 断言：装配层实现必须满足领域侧窄接口。
var _ server.LogManager = logManagerAdapter{}

// Apply 应用新日志配置（委托管线；失败即返回错误，调用方据此不提交配置）。
func (a logManagerAdapter) Apply(cfg config.LoggingConfig) error {
	return a.m.Apply(logging.Options{
		Level:       cfg.Level,
		Format:      cfg.Format,
		File:        cfg.File,
		MaxSize:     int64(cfg.MaxSize),
		MaxArchives: cfg.MaxArchives,
		KeepStdout:  cfg.KeepStdout,
		Compress:    cfg.Compress,
	})
}

// Logger 返回管线当前 logger。
func (a logManagerAdapter) Logger() *slog.Logger { return a.m.Logger() }

// Output 返回管线的稳定写出端（审计 logger 跟随落盘切换）。
func (a logManagerAdapter) Output() io.Writer { return a.m.Output() }

// LevelName 返回当前生效级别名。
func (a logManagerAdapter) LevelName() string { return a.m.LevelName() }

// currentLogManager 把当前管线包装为领域侧窄接口；管线不存在（初始化失败的兜底路径）
// 时返回 nil —— RegisterRoutes 会回退「只重建 stdout handler」的旧行为。
func currentLogManager() server.LogManager {
	m := currentLoggerManager()
	if m == nil {
		return nil
	}
	return logManagerAdapter{m: m}
}
