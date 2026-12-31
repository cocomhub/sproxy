// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package configview 承载**运行时配置查询/更新**的 HTTP 面（`GET /api/config`、
// `PUT /api/config`）。
//
// 为什么独立成包（Phase 6 判据 52）：配置 schema/校验/默认值早就在 `pkg/server/config`，
// 而「读快照 + 严格解析请求体 + 字段校验 + 脱敏回显」这一层一直挂在装配根
// `config_api.go`（409 行）。归位后装配只注入窄回调（快照读写 / 凭据环非空 / 默认卷根 /
// 提交 / 审计），真正的**热更新编排**（日志管线重建、限流器参数、配额上限、协调后端）
// 仍留在装配层 —— 那是装配态，属判据 26 的装配本质。
//
// 语义（迁移逐字保留，判据 32）：
//   - GET 返回**脱敏**的运行时配置（不含密钥；access_keys_set 只报「有没有」）；
//   - PUT 请求体**严格解析**（1 KiB 上限 + DisallowUnknownFields + 尾部多余拒绝 + EOF 哈希）；
//   - Copy-on-Write：改副本 → 校验 → 提交；日志管线拒绝时**不提交**（fail-closed）；
//   - 所有拒绝与成功都写业务审计（action=config_update）。
package configview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// mu 保护「读快照 → 改副本 → 提交」的读-改-写（提交含日志管线等全局副作用）。
var mu sync.Mutex

// msgInvalidRequestBody 是请求体解析失败的统一文案。
const msgInvalidRequestBody = "请求体解析失败"

// msgBadRequest 是请求体校验失败的统一文案（与装配根 errors.go 同值）。
const msgBadRequest = "请求体校验失败"

// auditResult 取值（与装配根 AuditResult* 同字面量）。
const (
	auditResultSuccess = "success"
	auditResultDenied  = "denied"
)

// Deps 是配置 HTTP 面的窄能力（装配态经回调注入）。
type Deps struct {
	// Config 返回当前运行时配置快照（快照不可变 ⇒ Copy-on-Write）。
	Config func() *config.Config
	// AccessKeysSet 报告凭据环是否非空（GET 的脱敏字段 access_keys_set）。
	AccessKeysSet func() bool
	// DefaultVolumeRoot 裁决默认卷物理挂载根（GET 的 storage_root）。
	DefaultVolumeRoot func(*config.Config) string
	// Commit 提交已校验的配置副本：日志管线重建（loggingChanged）→ 存储副本 →
	// 配额上限与限流热更新。返回错误表示日志管线拒绝新参数（此时**不提交**，fail-closed）。
	Commit func(cfg *config.Config, loggingChanged bool) error
	// Audit 记录配置变更/拒绝（装配层补 action/objectType）。
	Audit func(ctx context.Context, result, detail string)
}

// Service 是配置 HTTP 面的载体。
type Service struct{ d Deps }

// New 构造配置 HTTP 面。
func New(d Deps) *Service { return &Service{d: d} }

func (s *Service) cfg() *config.Config {
	if s == nil || s.d.Config == nil {
		return nil
	}
	return s.d.Config()
}

func (s *Service) defaultVolumeRoot(cfg *config.Config) string {
	if s == nil || s.d.DefaultVolumeRoot == nil || cfg == nil {
		return ""
	}
	return s.d.DefaultVolumeRoot(cfg)
}

func (s *Service) accessKeysSet() bool {
	if s == nil || s.d.AccessKeysSet == nil {
		return false
	}
	return s.d.AccessKeysSet()
}

func (s *Service) commit(cfg *config.Config, loggingChanged bool) error {
	if s == nil || s.d.Commit == nil {
		return errors.New("config: 未注入提交回调")
	}
	return s.d.Commit(cfg, loggingChanged)
}

func (s *Service) audit(ctx context.Context, result, detail string) {
	if s == nil || s.d.Audit == nil {
		return
	}
	s.d.Audit(ctx, result, detail)
}

// Response 是 GET /api/config 的响应体，脱敏返回运行时配置。
type Response struct {
	LogLevel  string `json:"log_level"`
	LogFormat string `json:"log_format"`
	// LogFile 是**当前生效**的日志落盘路径（空 = 仅 stdout）。
	LogFile                  string `json:"log_file"`
	AccessKeysSet            bool   `json:"access_keys_set"`
	RateLimitRequests        int    `json:"rate_limit_requests"`
	RateLimitWindow          string `json:"rate_limit_window"`
	BandwidthEnabled         bool   `json:"bandwidth_enabled"`
	BandwidthOwnerBPS        int64  `json:"bandwidth_per_owner_bps"`
	MaxStorageBytes          int64  `json:"max_storage_bytes"`
	MaxUploadBytes           int64  `json:"max_upload_bytes"`
	MaxFileMetaBytes         int64  `json:"max_file_meta_bytes"`
	ChunkSize                int64  `json:"chunk_size"`
	UploadSessionTTL         string `json:"upload_session_ttl"`
	VersioningEnabled        bool   `json:"versioning_enabled"`
	VersioningMax            int    `json:"versioning_max_versions"`
	CloudMaxConcurrent       int    `json:"cloud_max_concurrent"`
	CloudTransferConcurrency int    `json:"cloud_transfer_concurrency"`
	CloudSyncThreshold       int64  `json:"cloud_sync_threshold"`
	HubEnabled               bool   `json:"hub_enabled"`
	TLSEnabled               bool   `json:"tls_enabled"`
	Addr                     string `json:"addr"`
	StorageRoot              string `json:"storage_root"`
	WebTunnel                bool   `json:"web_tunnel"`
	// TrashRetention 是回收站的**实际生效**保留期（trash.ttl；未配置时按 7 天默认）。
	TrashRetention string `json:"trash_retention"`
	// DownloadTokenTTLMs 是 URL 票（`?spx_sig=`）的**实际生效**有效期（毫秒）。
	DownloadTokenTTLMs int64 `json:"download_token_ttl_ms"`
}

// HandleGet 处理 GET /api/config，返回当前运行时配置（脱敏）。
func (s *Service) HandleGet(w http.ResponseWriter, _ *http.Request) {
	cfg := s.cfg()
	resp := Response{
		LogLevel:           cfg.Logging.Level,
		LogFormat:          cfg.Logging.Format,
		LogFile:            cfg.Logging.File,
		AccessKeysSet:      s.accessKeysSet(),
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
		// B1：可观测须暴露**实际生效值**（manager 侧归一 TransferConcurrency<1→MaxConcurrent）。
		CloudTransferConcurrency: config.TransferConcurrencyEffective(cfg),
		CloudSyncThreshold:       cfg.CloudSyncThreshold,
		HubEnabled:               cfg.Hub.Enabled,
		TLSEnabled:               cfg.TLS.Enabled,
		Addr:                     cfg.Addr,
		StorageRoot:              s.defaultVolumeRoot(cfg),
		WebTunnel:                cfg.Web.Tunnel,
		TrashRetention:           config.EffectiveTrashRetention(cfg.Trash.TTL).String(),
		DownloadTokenTTLMs:       config.EffectiveDownloadTokenTTL(cfg.Registration.DownloadTokenTTL).Milliseconds(),
	}
	httpjson.Send(w, http.StatusOK, resp)
}

// UpdateRequest 是 PUT /api/config 的请求体。
//
// 注意：日志字段名保持 `log_level`/`log_format`（**运行期 API 契约不变**），但落点已改为
// `logging.level`/`logging.format`（同 `logging` 段）。
type UpdateRequest struct {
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
func (r *UpdateRequest) hasAnyField() bool {
	return r.LogLevel != nil || r.LogFormat != nil || r.LogFile != nil ||
		r.RateLimitReq != nil || r.RateLimitWin != nil || r.MaxStorageBytes != nil ||
		r.MaxUploadBytes != nil || r.MaxFileMetaBytes != nil || r.WebTunnel != nil
}

// loggingChanged 报告请求体是否触及 logging 段（决定提交前是否重建日志管线）。
func (r *UpdateRequest) loggingChanged() bool {
	return r.LogLevel != nil || r.LogFormat != nil || r.LogFile != nil
}

// HandleUpdate 处理 PUT /api/config，更新运行时配置项。
// 只更新请求体中的字段，不修改未指定的字段。
func (s *Service) HandleUpdate(w http.ResponseWriter, r *http.Request) {
	mu.Lock()
	defer mu.Unlock()

	r.Body = http.MaxBytesReader(w, r.Body, 1<<10) // 1 KiB

	var req UpdateRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		s.deny(w, r, msgInvalidRequestBody)
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		s.deny(w, r, "请求体含多余内容")
		return
	}
	// I-3：读完全部 body 触发 bodyValidator EOF 哈希校验（Decode 不读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		s.audit(r.Context(), auditResultDenied, "请求体哈希校验失败")
		httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": msgBadRequest})
		return
	}

	// 检查是否所有字段均为 nil，拒绝空请求体（{}）
	if !req.hasAnyField() {
		s.deny(w, r, "empty request body: no fields to update")
		return
	}

	// Copy-on-Write: 浅拷贝 Config 后修改副本，避免与并发读取的 goroutine 产生 data race。
	// Config 当前字段均为值类型（string、int、struct、time.Duration），浅拷贝安全。
	cfg := *s.cfg()
	changed, applyErr := s.applyUpdates(r, &req, &cfg)
	if applyErr != nil {
		httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": applyErr.Error()})
		return
	}

	if changed {
		// Copy-on-Write: 存储新配置的副本 + RateLimiter 热更新 + 日志管线重建。
		if err := s.commit(&cfg, req.loggingChanged()); err != nil {
			// 日志管线拒绝新参数（如目标文件不可打开）⇒ **不提交**新配置（fail-closed）。
			s.deny(w, r, "log apply failed: "+err.Error())
			return
		}
	}

	s.audit(r.Context(), auditResultSuccess, "")
	httpjson.Send(w, http.StatusOK, map[string]any{"success": true, "changed": changed})
}

// deny 记录一次被拒绝的配置变更并回 400（含操作主体，便于追责）。
func (s *Service) deny(w http.ResponseWriter, r *http.Request, detail string) {
	s.audit(r.Context(), auditResultDenied, detail)
	httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": detail})
}

// applyUpdates 把请求体字段逐项应用到配置副本（含校验）。任一字段校验失败 →
// 记录审计拒绝并返回错误（message 直接作 HTTP 响应体）；全部合法返回是否有变更。
func (s *Service) applyUpdates(r *http.Request, req *UpdateRequest, cfg *config.Config) (changed bool, updateErr error) {
	logChanged, err := s.applyLoggingUpdates(r, req, cfg)
	if err != nil {
		return false, err
	}
	quotaChanged, err := s.applyQuotaUpdates(r, req, cfg)
	if err != nil {
		return false, err
	}
	if req.WebTunnel != nil {
		cfg.Web.Tunnel = *req.WebTunnel
		changed = true
	}
	return logChanged || quotaChanged || changed, nil
}

// applyLoggingUpdates 应用日志级别/格式/落盘文件字段（含校验）。
func (s *Service) applyLoggingUpdates(r *http.Request, req *UpdateRequest, cfg *config.Config) (changed bool, updateErr error) {
	validLevels := map[string]bool{"debug": true, "info": true, "warn": true, "error": true}
	validFormats := map[string]bool{"text": true, "json": true}
	if req.LogLevel != nil {
		if !validLevels[*req.LogLevel] {
			s.audit(r.Context(), auditResultDenied, "invalid log_level: "+*req.LogLevel)
			return false, fmt.Errorf("invalid log_level, must be debug/info/warn/error")
		}
		cfg.Logging.Level = *req.LogLevel
		changed = true
	}

	if req.LogFormat != nil {
		if !validFormats[*req.LogFormat] {
			s.audit(r.Context(), auditResultDenied, "invalid log_format: "+*req.LogFormat)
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
			s.audit(r.Context(), auditResultDenied, err.Error())
			return false, err
		}
	}
	return changed, nil
}

// applyRateLimitUpdates 应用限流参数（requests / window）。
func (s *Service) applyRateLimitUpdates(r *http.Request, req *UpdateRequest, cfg *config.Config) (changed bool, updateErr error) {
	if req.RateLimitReq != nil {
		if *req.RateLimitReq <= 0 {
			s.audit(r.Context(), auditResultDenied, "invalid rate_limit_requests")
			return false, fmt.Errorf("rate_limit_requests must be non-negative")
		}
		cfg.RateLimit.Requests = *req.RateLimitReq
		changed = true
	}

	if req.RateLimitWin != nil {
		d, err := time.ParseDuration(*req.RateLimitWin)
		if err != nil || d <= 0 {
			s.audit(r.Context(), auditResultDenied, "invalid rate_limit_window duration")
			return false, fmt.Errorf("invalid rate_limit_window duration")
		}
		cfg.RateLimit.Window = d
		changed = true
	}
	return changed, nil
}

// applyByteLimitUpdates 应用字节上限字段（max_storage_bytes / max_upload_bytes /
// max_file_meta_bytes）。
func (s *Service) applyByteLimitUpdates(r *http.Request, req *UpdateRequest, cfg *config.Config) (changed bool, updateErr error) {
	if req.MaxStorageBytes != nil {
		if *req.MaxStorageBytes < 0 {
			s.audit(r.Context(), auditResultDenied, "invalid max_storage_bytes")
			return false, fmt.Errorf("max_storage_bytes must be non-negative")
		}
		cfg.MaxStorageBytes = *req.MaxStorageBytes
		changed = true
	}
	if req.MaxUploadBytes != nil {
		if *req.MaxUploadBytes < 0 {
			s.audit(r.Context(), auditResultDenied, "invalid max_upload_bytes")
			return false, fmt.Errorf("max_upload_bytes must be non-negative")
		}
		cfg.MaxUploadBytes = config.ByteSize(*req.MaxUploadBytes)
		changed = true
	}
	if req.MaxFileMetaBytes != nil {
		if *req.MaxFileMetaBytes < 0 {
			s.audit(r.Context(), auditResultDenied, "invalid max_file_meta_bytes")
			return false, fmt.Errorf("max_file_meta_bytes must be non-negative")
		}
		cfg.MaxFileMetaBytes = config.ByteSize(*req.MaxFileMetaBytes)
		changed = true
	}
	return changed, nil
}

// applyQuotaUpdates 应用限流/容量字段（按组委托给两个 helper）。
func (s *Service) applyQuotaUpdates(r *http.Request, req *UpdateRequest, cfg *config.Config) (changed bool, updateErr error) {
	rateChanged, err := s.applyRateLimitUpdates(r, req, cfg)
	if err != nil {
		return false, err
	}
	byteChanged, err := s.applyByteLimitUpdates(r, req, cfg)
	if err != nil {
		return false, err
	}
	return rateChanged || byteChanged, nil
}
