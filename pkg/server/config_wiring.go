// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// config_wiring.go 是运行时配置 HTTP 面的**装配点**（Phase 6：HTTP 面已归域
// pkg/server/configview）。
//
// 注入的窄能力：配置快照 / 凭据环非空 / 默认卷根 / 提交回调 / 审计出口。
// 真正的**热更新编排**（日志管线重建、限流器参数与协调后端、配额上限、信号面限流）
// 留在本文件 —— 那是装配态（判据 26），域侧只做请求解析与字段校验。

import (
	"context"
	"log/slog"
	"os"
	"sync"

	"github.com/cocomhub/sproxy/pkg/server/configview"
	"github.com/cocomhub/sproxy/pkg/server/ratelimit"
)

// configView 返回运行时配置 HTTP 面的载体。
func (h *Handlers) configView() *configview.Service {
	return configview.New(configview.Deps{
		Config: func() *Config {
			if h.cfgPtr == nil {
				return nil
			}
			return h.cfgPtr.Load()
		},
		AccessKeysSet:     func() bool { return h.credentialRing != nil && h.credentialRing.Len() > 0 },
		DefaultVolumeRoot: resolveDefaultVolumeRoot,
		Commit:            h.commitConfigUpdate,
		Audit: func(ctx context.Context, result, detail string) {
			h.RecordAudit(ctx, AuditEvent{
				Action: "config_update", ObjectType: "config", Result: result, Detail: detail,
			})
		},
	})
}

// commitConfigUpdate 提交已校验的配置变更：日志管线重建（仅 logging 段变更时）→
// 存储新副本 → 配额上限与限流热更新。返回错误表示日志管线拒绝新参数（此时**不提交**，
// fail-closed：内存配置与实际生效日志必须一致）。
func (h *Handlers) commitConfigUpdate(cfg *Config, loggingChanged bool) error {
	// 日志先于 cfgPtr.Store：管线拒绝（如目标文件不可打开）时内存配置保持旧值，
	// 避免"配置显示已改、实际未生效"。
	if loggingChanged {
		if err := h.rebuildLogger(cfg); err != nil {
			return err
		}
	}
	h.cfgPtr.Store(cfg)

	if h.storageMgr != nil {
		h.storageMgr.SetMaxBytes(cfg.MaxStorageBytes)
	}
	if h.globalPool != nil {
		h.globalPool.SetMaxBytes(cfg.MaxStorageBytes)
	}
	// RateLimiter 热更新：同一实例复用 mu 更新参数（enabled/limit/window），
	// 不重建 handler 链（xfer LocalHandler 已持有构造期引用），不清空时间戳。
	// 启动未启用限流（cfg.RateLimit.Enabled=false）时字段为 nil：PUT 不能开启
	// （无 middleware 挂载，开也无效），静默跳过以对齐现有「不可热开启」语义。
	if h.rateLimiter != nil {
		h.rateLimiter.UpdateConfig(cfg.RateLimit.Enabled, cfg.RateLimit.Requests, cfg.RateLimit.Window)
		// 新维度（per-endpoint 规则 + 全局并发上限）随热更新同步：每次 PUT 都全量同步
		// cfgPtr 里的当前值——装配期与热更新共用同一 UpdateDimensions。
		h.rateLimiter.UpdateDimensions(cfg.RateLimit.Endpoints, cfg.RateLimit.EndpointDefault, cfg.RateLimit.MaxConcurrent)
		// 协调后端随热更新重建（coordinated 开关 / backend 变更即时生效）；
		// 失败回退 local + 警告。
		if cfg.RateLimit.Coordinated {
			if coord, cerr := ratelimit.NewCoordinator(cfg.RateLimit.Backend, int64(cfg.RateLimit.Requests), cfg.RateLimit.Window, h.globalRoot.AbsPath(), h.logger); cerr != nil {
				h.logger.Warn("rate limit coordinator rebuild failed, fallback to local", "error", cerr)
				h.rateLimiter.SetCoordinator(nil)
			} else {
				h.rateLimiter.SetCoordinator(coord)
			}
		} else {
			h.rateLimiter.SetCoordinator(nil)
		}
	}
	if h.signalPostRL != nil {
		h.signalPostRL.UpdateConfig(cfg.RateLimit.Enabled, cfg.RateLimit.Requests, cfg.RateLimit.Window)
	}
	return nil
}

// configMu 保护日志重建的并发访问（slog.SetDefault 有全局副作用）。
var configMu sync.Mutex

// 日志级别字符串映射，用于运行时切换日志级别。
var levelStrings = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

// rebuildLogger 根据配置重建日志：注入 LogManager 时委托它（落盘/轮转由装配层持有，
// 领域层不重开文件）；未注入时回退只重建 stdout handler。失败返回错误由调用方回滚。
func (h *Handlers) rebuildLogger(cfg *Config) error {
	// 注意：调用方必须持有 configMu（updateConfigHandler 已在入口处加锁）。
	if h.logManager.set() {
		if err := h.logManager.apply(cfg.Logging); err != nil {
			return err
		}
		// 重新套 tracer 包装（管线可能已重建 handler）并刷新全局/响应 logger。
		h.logger = h.logManager.refresh()
		slog.SetDefault(h.logger)
		SetResponseLogger(h.logger)
		return nil
	}
	level := slog.LevelInfo
	if l, ok := levelStrings[cfg.Logging.Level]; ok {
		level = l
	}
	opts := &slog.HandlerOptions{Level: level}
	var handler slog.Handler
	switch cfg.Logging.Format {
	case "json":
		handler = slog.NewJSONHandler(os.Stdout, opts)
	default:
		handler = slog.NewTextHandler(os.Stdout, opts)
	}
	logger := slog.New(handler)
	slog.SetDefault(logger)
	h.logger = logger
	SetResponseLogger(logger)
	return nil
}

// ReloadLogging 把新的 `logging` 段应用到日志管线并刷新全局/响应/Handlers logger，
// 供 SIGHUP 等非 HTTP 路径调用；失败保持原状态。
func (h *Handlers) ReloadLogging(cfg *Config) error {
	configMu.Lock()
	defer configMu.Unlock()
	return h.rebuildLogger(cfg)
}
