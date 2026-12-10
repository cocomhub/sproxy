// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/ratelimit"
)

// configMu 保护日志重建和 updateConfigHandler 的并发访问。
// rebuildLogger 调用 slog.SetDefault 有全局副作用；
// updateConfigHandler 对同一 Config 对象做字段读写。
var configMu sync.Mutex

// 日志级别字符串映射，用于运行时切换日志级别。
var levelStrings = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

// rebuildLogger 根据配置重建日志。
//
// 装配层注入了 LogManager（`logging` 段落地后的常规形态）时**委托给它**：落盘/轮转
// 参数由装配层持有，领域层不重开文件（否则会静默把日志打回 stdout，丢掉落盘）。
// 未注入（nil）时回退旧行为：只重建 stdout handler（测试与轻量嵌入场景）。
// 返回错误表示管线未接受新参数（配置已由调用方回滚）。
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

// ReloadLogging 把新的 `logging` 段应用到日志管线并刷新全局/响应/Handlers logger。
//
// 供 SIGHUP 热重载等**非 HTTP** 路径调用（HTTP 的 PUT /api/config 在持 configMu 的
// 事务内直接走 rebuildLogger，二者复用同一实现）。未注入 LogManager 时退化为
// 「只重建 stdout handler」。失败时保持原状态并返回错误。
func (h *Handlers) ReloadLogging(cfg *Config) error {
	configMu.Lock()
	defer configMu.Unlock()
	return h.rebuildLogger(cfg)
}

// configResponse 是 GET /api/config 的响应体，脱敏返回运行时配置。
type configResponse struct {
	LogLevel  string `json:"log_level"`
	LogFormat string `json:"log_format"`
	// LogFile 是**当前生效**的日志落盘路径（空 = 仅 stdout）。回显真实值，
	// 让运维确认运行期切换（PUT log_file）是否落地。
	LogFile            string `json:"log_file"`
	AccessKeysSet      bool   `json:"access_keys_set"` // 是否已配置 AccessKey（SproxySig 认证）
	RateLimitRequests  int    `json:"rate_limit_requests"`
	RateLimitWindow    string `json:"rate_limit_window"` // Duration 字符串
	BandwidthEnabled   bool   `json:"bandwidth_enabled"` // rate_limit.bandwidth 生效状态（可观测）
	BandwidthOwnerBPS  int64  `json:"bandwidth_per_owner_bps"`
	MaxStorageBytes    int64  `json:"max_storage_bytes"`
	MaxUploadBytes     int64  `json:"max_upload_bytes"`
	MaxFileMetaBytes   int64  `json:"max_file_meta_bytes"`
	ChunkSize          int64  `json:"chunk_size"`
	UploadSessionTTL   string `json:"upload_session_ttl"`
	VersioningEnabled  bool   `json:"versioning_enabled"`
	VersioningMax      int    `json:"versioning_max_versions"`
	CloudMaxConcurrent int    `json:"cloud_max_concurrent"`
	// CloudTransferConcurrency 转存并发上限（NM5 独立限流；可观测——运维经
	// GET /api/config / sclient config remote 确认实际生效值）。
	CloudTransferConcurrency int    `json:"cloud_transfer_concurrency"`
	CloudSyncThreshold       int64  `json:"cloud_sync_threshold"`
	HubEnabled               bool   `json:"hub_enabled"`
	TLSEnabled               bool   `json:"tls_enabled"`
	Addr                     string `json:"addr"`
	StorageRoot              string `json:"storage_root"` // 相对路径；若配置为绝对路径则返回原值
	WebTunnel                bool   `json:"web_tunnel"`   // web.tunnel：Web UI 领域方法是否默认走加密隧道
	// TrashRetention 是回收站的**实际生效**保留期（trash.ttl；未配置时按 7 天默认）。
	// UI 必须显示真实值——此前页面写死「保留 30 天」，与默认 7 天矛盾（误导用户）。
	TrashRetention string `json:"trash_retention"`
	// DownloadTokenTTLMs 是 URL 票（`?spx_sig=`）的**实际生效**有效期（毫秒）。
	// 前端签票必须用它（而非硬编码），否则服务端配置短于前端常量时 `<video>/<img>`
	// 全量 401（2026-12-11 实测：配置 3h 但认证器取到默认 1h）。
	DownloadTokenTTLMs int64 `json:"download_token_ttl_ms"`
}

// configHandler 处理 GET /api/config，返回当前运行时配置（脱敏）。
func (h *Handlers) configHandler(w http.ResponseWriter, r *http.Request) {
	cfg := h.cfgPtr.Load()

	resp := configResponse{
		LogLevel:           cfg.Logging.Level,
		LogFormat:          cfg.Logging.Format,
		LogFile:            cfg.Logging.File,
		AccessKeysSet:      h.credentialRing != nil && h.credentialRing.Len() > 0,
		RateLimitRequests:  cfg.RateLimit.Requests,
		RateLimitWindow:    cfg.RateLimit.Window.String(),
		BandwidthEnabled:   cfg.RateLimit.Bandwidth.Enabled,
		BandwidthOwnerBPS:  cfg.RateLimit.Bandwidth.PerOwnerBPS,
		MaxStorageBytes:    cfg.MaxStorageBytes,
		MaxUploadBytes:     int64(cfg.MaxUploadBytes),
		MaxFileMetaBytes:   int64(cfg.MaxFileMetaBytes),
		ChunkSize:          cfg.ChunkSize,
		UploadSessionTTL:   cfg.UploadSessionTTL.String(),
		VersioningEnabled:  cfg.Versioning.Enabled,
		VersioningMax:      cfg.Versioning.MaxVersions,
		CloudMaxConcurrent: cfg.CloudMaxConcurrent,
		// B1：可观测须暴露**实际生效值**（manager 侧归一 TransferConcurrency<1→MaxConcurrent），
		// 否则默认配置下返回 0（配置结构零值）而实际是 3——与文档/注释自相矛盾。
		CloudTransferConcurrency: config.TransferConcurrencyEffective(cfg),
		CloudSyncThreshold:       cfg.CloudSyncThreshold,
		HubEnabled:               cfg.Hub.Enabled,
		TLSEnabled:               cfg.TLS.Enabled,
		Addr:                     cfg.Addr,
		StorageRoot:              resolveDefaultVolumeRoot(cfg),
		WebTunnel:                cfg.Web.Tunnel,
		TrashRetention:           config.EffectiveTrashRetention(cfg.Trash.TTL).String(),
		DownloadTokenTTLMs:       config.EffectiveDownloadTokenTTL(cfg.Registration.DownloadTokenTTL).Milliseconds(),
	}

	sendJSONResponse(w, resp, http.StatusOK)
}

// updateConfigRequest 是 PUT /api/config 的请求体。
//
// 注意：日志字段名保持 `log_level`/`log_format`（**运行期 API 契约不变**），但落点已改为
// `logging.level`/`logging.format`（同 `logging` 段）。这样做是为了不在本 PR 里破坏
// sclient / Web 控制台 / e2e 的既有调用面（配置文件的旧键仍然不兼容）。
type updateConfigRequest struct {
	LogLevel         *string `json:"log_level,omitempty"`
	LogFormat        *string `json:"log_format,omitempty"`
	LogFile          *string `json:"log_file,omitempty"`
	RateLimitReq     *int    `json:"rate_limit_requests,omitempty"`
	RateLimitWin     *string `json:"rate_limit_window,omitempty"`
	MaxStorageBytes  *int64  `json:"max_storage_bytes,omitempty"`
	MaxUploadBytes   *int64  `json:"max_upload_bytes,omitempty"`
	MaxFileMetaBytes *int64  `json:"max_file_meta_bytes,omitempty"`
	WebTunnel        *bool   `json:"web_tunnel,omitempty"`
}

// hasAnyField 判断请求体是否完全没有字段（空 body `{}` 必须被拒绝）。
func (r *updateConfigRequest) hasAnyField() bool {
	return r.LogLevel != nil || r.LogFormat != nil || r.LogFile != nil ||
		r.RateLimitReq != nil || r.RateLimitWin != nil || r.MaxStorageBytes != nil ||
		r.MaxUploadBytes != nil || r.MaxFileMetaBytes != nil || r.WebTunnel != nil
}

// updateConfigHandler 处理 PUT /api/config，更新运行时配置项。
// 只更新请求体中的字段，不修改未指定的字段。
func (h *Handlers) updateConfigHandler(w http.ResponseWriter, r *http.Request) {
	configMu.Lock()
	defer configMu.Unlock()

	r.Body = http.MaxBytesReader(w, r.Body, 1<<10) // 1 KiB

	var req updateConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.auditConfigDenied(r, msgInvalidRequestBody)
		sendJSONResponse(w, map[string]any{"success": false, "message": msgInvalidRequestBody}, http.StatusBadRequest)
		return
	}
	// I-3：读完全部 body 触发 bodyValidator EOF 哈希校验（Decode 不读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		h.auditConfigDenied(r, "请求体哈希校验失败")
		sendJSONResponse(w, UploadResponse{Success: false, Message: msgBadRequest}, http.StatusBadRequest)
		return
	}

	// 检查是否所有字段均为 nil，拒绝空请求体（{}）
	if !req.hasAnyField() {
		h.auditConfigDenied(r, "empty request body: no fields to update")
		sendJSONResponse(w, map[string]any{"success": false, "message": "empty request body: no fields to update"}, http.StatusBadRequest)
		return
	}

	// Copy-on-Write: 浅拷贝 Config 后修改副本，避免与并发读取的 goroutine 产生 data race。
	// Config 当前字段均为值类型（string、int、struct、time.Duration），浅拷贝安全。
	cfg := *h.cfgPtr.Load()
	changed, applyErr := h.applyConfigUpdates(r, &req, &cfg)
	if applyErr != nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": applyErr.Error()}, http.StatusBadRequest)
		return
	}

	if changed {
		// Copy-on-Write: 存储新配置的副本 + RateLimiter 热更新 + 日志管线重建。
		if err := h.commitConfigUpdate(&cfg, &req); err != nil {
			// 日志管线拒绝新参数（如目标文件不可打开）⇒ **不提交**新配置（fail-closed：
			// 内存配置与实际生效日志必须一致，否则运维看到的新值从未生效）。
			h.auditConfigDenied(r, "log apply failed: "+err.Error())
			sendJSONResponse(w, map[string]any{"success": false, "message": err.Error()}, http.StatusBadRequest)
			return
		}
	}

	h.RecordAudit(r.Context(), AuditEvent{
		Action: "config_update", ObjectType: "config",
		Result: AuditResultSuccess,
	})
	sendJSONResponse(w, map[string]any{
		"success": true,
		"changed": changed,
	}, http.StatusOK)
}

// auditConfigDenied 记录一次被拒绝的配置变更（含操作主体，便于追责）。
func (h *Handlers) auditConfigDenied(r *http.Request, detail string) {
	h.RecordAudit(r.Context(), AuditEvent{
		Action: "config_update", ObjectType: "config",
		Result: AuditResultDenied, Detail: detail,
	})
}

// applyConfigUpdates 把请求体字段逐项应用到配置副本（含校验）。任一字段校验失败 →
// 记录审计拒绝并返回错误（message 直接作 HTTP 响应体）；全部合法返回是否有变更。
// 按逻辑分组委托给 applyLoggingUpdates / applyQuotaUpdates 与 WebTunnel 单字段。
func (h *Handlers) applyConfigUpdates(r *http.Request, req *updateConfigRequest, cfg *Config) (changed bool, updateErr error) {
	logChanged, err := h.applyLoggingUpdates(r, req, cfg)
	if err != nil {
		return false, err
	}
	quotaChanged, err := h.applyQuotaUpdates(r, req, cfg)
	if err != nil {
		return false, err
	}
	if req.WebTunnel != nil {
		cfg.Web.Tunnel = *req.WebTunnel
		changed = true
	}
	return logChanged || quotaChanged || changed, nil
}

// applyLoggingUpdates 应用日志级别/格式/落盘文件字段（含校验；非法值记审计拒绝并返回错误）。
// 字段落到 `Config.Logging`（`logging` 段）；`log_file` 是新增的运行期字段（空串 = 仅 stdout）。
func (h *Handlers) applyLoggingUpdates(r *http.Request, req *updateConfigRequest, cfg *Config) (changed bool, updateErr error) {
	validLevels := map[string]bool{"debug": true, "info": true, "warn": true, "error": true}
	validFormats := map[string]bool{"text": true, "json": true}
	if req.LogLevel != nil {
		if !validLevels[*req.LogLevel] {
			h.auditConfigDenied(r, "invalid log_level: "+*req.LogLevel)
			return false, fmt.Errorf("invalid log_level, must be debug/info/warn/error")
		}
		cfg.Logging.Level = *req.LogLevel
		changed = true
	}

	if req.LogFormat != nil {
		if !validFormats[*req.LogFormat] {
			h.auditConfigDenied(r, "invalid log_format: "+*req.LogFormat)
			return false, fmt.Errorf("invalid log_format, must be text/json")
		}
		cfg.Logging.Format = *req.LogFormat
		changed = true
	}

	if req.LogFile != nil {
		cfg.Logging.File = *req.LogFile
		changed = true
	}
	if changed {
		// 与配置加载/SIGHUP 同源校验（枚举 + 轮转参数关系），避免 API 绕过约束。
		if err := config.ValidateLogging(cfg.Logging); err != nil {
			h.auditConfigDenied(r, err.Error())
			return false, err
		}
	}
	return changed, nil
}

// applyQuotaUpdates 应用限流/容量字段（rate_limit_requests / rate_limit_window /
// max_upload_bytes；max_storage_bytes 委托 applyMaxStorageUpdate）。
func (h *Handlers) applyQuotaUpdates(r *http.Request, req *updateConfigRequest, cfg *Config) (changed bool, updateErr error) {
	if req.RateLimitReq != nil {
		if *req.RateLimitReq <= 0 {
			h.auditConfigDenied(r, "invalid rate_limit_requests")
			return false, fmt.Errorf("rate_limit_requests must be non-negative")
		}
		cfg.RateLimit.Requests = *req.RateLimitReq
		changed = true
	}

	if req.RateLimitWin != nil {
		d, err := time.ParseDuration(*req.RateLimitWin)
		if err != nil || d <= 0 {
			h.auditConfigDenied(r, "invalid rate_limit_window duration")
			return false, fmt.Errorf("invalid rate_limit_window duration")
		}
		cfg.RateLimit.Window = d
		changed = true
	}

	storageChanged, err := h.applyMaxStorageUpdate(r, req, cfg)
	if err != nil {
		return false, err
	}
	changed = changed || storageChanged

	if req.MaxUploadBytes != nil {
		if *req.MaxUploadBytes < 0 {
			h.auditConfigDenied(r, "invalid max_upload_bytes")
			return false, fmt.Errorf("max_upload_bytes must be non-negative")
		}
		cfg.MaxUploadBytes = ByteSize(*req.MaxUploadBytes)
		changed = true
	}
	if req.MaxFileMetaBytes != nil {
		if *req.MaxFileMetaBytes < 0 {
			h.auditConfigDenied(r, "invalid max_file_meta_bytes")
			return false, fmt.Errorf("max_file_meta_bytes must be non-negative")
		}
		cfg.MaxFileMetaBytes = ByteSize(*req.MaxFileMetaBytes)
		changed = true
	}
	return changed, nil
}

// applyMaxStorageUpdate 应用 max_storage_bytes 字段（校验 + storageMgr/globalPool
// 联动 SetMaxBytes）。
func (h *Handlers) applyMaxStorageUpdate(r *http.Request, req *updateConfigRequest, cfg *Config) (bool, error) {
	if req.MaxStorageBytes == nil {
		return false, nil
	}
	if *req.MaxStorageBytes < 0 {
		h.auditConfigDenied(r, "invalid max_storage_bytes")
		return false, fmt.Errorf("max_storage_bytes must be non-negative")
	}
	cfg.MaxStorageBytes = *req.MaxStorageBytes
	if h.storageMgr != nil {
		h.storageMgr.SetMaxBytes(*req.MaxStorageBytes)
	}
	if h.globalPool != nil {
		h.globalPool.SetMaxBytes(*req.MaxStorageBytes)
	}
	return true, nil
}

// commitConfigUpdate 提交已应用的配置变更：Copy-on-Write 存储新副本 + RateLimiter
// 热更新（同一实例复用 mu，不重建 handler 链）+ 日志管线重建。调用方保证
// changed=true。返回错误表示日志管线拒绝了新参数（此时**不提交**新配置）。
func (h *Handlers) commitConfigUpdate(cfg *Config, req *updateConfigRequest) error {
	// 日志先于 cfgPtr.Store：管线拒绝（如目标文件不可打开）时内存配置保持旧值，
	// 避免"配置显示已改、实际未生效"。
	if req.LogLevel != nil || req.LogFormat != nil || req.LogFile != nil {
		if err := h.rebuildLogger(cfg); err != nil {
			return fmt.Errorf("应用 logging 配置失败: %w", err)
		}
	}
	h.cfgPtr.Store(cfg)

	// RateLimiter 热更新：同一实例复用 mu 更新参数（enabled/limit/window），
	// 不重建 handler 链（xfer LocalHandler 已持有构造期引用），不清空时间戳。
	// 启动未启用限流（cfg.RateLimit.Enabled=false）时字段为 nil：PUT 不能开启
	// （无 middleware 挂载，开也无效），静默跳过以对齐现有「不可热开启」语义。
	// 注意：nil 分支的字段访问与启动分支读 cfg 位置一致，均值在 cfgPtr.Store 之后
	// 读取的均是已更新副本，无竞态。
	if h.rateLimiter != nil {
		h.rateLimiter.UpdateConfig(cfg.RateLimit.Enabled, cfg.RateLimit.Requests, cfg.RateLimit.Window)
		// 新维度（per-endpoint 规则 + 全局并发上限）随热更新同步（roadmap 12.1-6 片 2）：
		// 每次 PUT 都全量同步 cfgPtr 里的当前值——装配期与热更新共用同一 UpdateDimensions。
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
