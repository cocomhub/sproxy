// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package uservolumeview 是**用户自有卷**的 HTTP 面（创建/列出/删除 + 缓存联动失效）。
//
// 与同包的 `Store`（用户卷元数据持久化）同属「用户卷」领域：Store 管状态，本 Service
// 管 HTTP 面与运行期联动（缓存/同步/封装）。**不再单独拆 `xxxview` 包** —— 缓存联动
// 通过 `CacheService` 窄接口注入（快照用不透明句柄 `CacheSnapshot`），因此本包无需
// import `pkg/server/volumecache`，与其对 `Store` 的依赖不会成环。
package uservolume

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/jobreg"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
)

// Service 是用户卷 HTTP 面的装配态。
type Service struct {
	userVolumes      *Store
	caches           CacheService
	volSet           func() *registry.Set
	syncMgr          *syncmgr.Manager
	volumeUsage      func(v volume.Volume, owner string) (int64, bool)
	disabledReason   func(owner, name string) (string, bool)
	volumeState      func(owner, name string) (state, reason string)
	clearVolumeState func(owner, name string)
	AuditService     *audit.Service
	forgetSettings   func(ctx context.Context, owner, name string)
	logger           *slog.Logger
	recordAudit      func(ctx context.Context, evt Record)
	// createJobs 是后台建卷作业表（同 (owner,name) 单飞；零值可用）。
	createJobs jobreg.Registry
}

// CacheSnapshot 是缓存卷状态的不透明快照句柄（具体类型由缓存实现决定；
// 用不透明句柄而非具体类型，是为了让本包不必 import `pkg/server/volumecache`）。
type CacheSnapshot = any // 别名：与实现侧的 any 签名同一类型（可满足接口）

// CacheService 是本面用到的缓存联动能力（`volumecache.Service` 满足）。
type CacheService interface {
	NoteVolume(owner string, v volume.Volume)
	SnapshotVolumeHandle(name string) CacheSnapshot
	RestoreVolumeHandle(name string, snap CacheSnapshot)
	ForgetVolume(name string)
	InvalidateVolume(name string)
	InvalidatePath(name, fsPath string)
	InvalidateObject(name, fsPath string)
}

// Record 是本域上报记录（装配层映射到 server.AuditEvent 落审计）。
type Record struct {
	Action, Volume, ObjectType, Object, Result, Detail string
}

// SetDeps 一次性注入依赖（nil 字段 = 未装配）。
func (s *Service) SetDeps(userVolumes *Store, caches CacheService,
	volSet func() *registry.Set, syncMgr *syncmgr.Manager,
	volumeUsage func(volume.Volume, string) (int64, bool),
	disabledReason func(owner, name string) (string, bool),
	forgetSettings func(context.Context, string, string),
	logger *slog.Logger, recordAudit func(context.Context, Record)) {
	if s == nil {
		return
	}
	s.userVolumes, s.caches, s.volSet = userVolumes, caches, volSet
	s.syncMgr, s.volumeUsage = syncMgr, volumeUsage
	s.disabledReason, s.forgetSettings = disabledReason, forgetSettings
	s.logger, s.recordAudit = logger, recordAudit
}

// SetVolumeStateProvider 注入运行时卷状态查询（active/scanning/disabled；nil = 回落旧逻辑）。
func (s *Service) SetVolumeStateProvider(fn func(owner, name string) (state, reason string)) {
	if s != nil {
		s.volumeState = fn
	}
}

// SetVolumeStateClearer 注入运行时状态清除（成功删除/重建时清掉旧 disabled/scanning 残留；
// nil = 无操作）。
func (s *Service) SetVolumeStateClearer(fn func(owner, name string)) {
	if s != nil {
		s.clearVolumeState = fn
	}
}

// clearState 清除某卷的运行时状态残留（nil-safe）。
func (s *Service) clearState(owner, name string) {
	if s != nil && s.clearVolumeState != nil {
		s.clearVolumeState(owner, name)
	}
}

// SetAuditService 注入审计服务（用户卷密码卷扫描的 WAL 进度作用域用；nil = 不记录）。
func (s *Service) SetAuditService(svc *audit.Service) {
	if s != nil {
		s.AuditService = svc
	}
}

// volumeStateOf 返回卷的运行时状态（扫描中/装配失败/可用）。
func (s *Service) volumeStateOf(owner, name string) (state, reason string) {
	if s != nil && s.volumeState != nil {
		if st, r := s.volumeState(owner, name); st != "" {
			return st, r
		}
	}
	if s != nil && s.disabledReason != nil {
		if reason, ok := s.disabledReason(owner, name); ok {
			return "disabled", reason
		}
	}
	return "active", ""
}

// wrapScanJournal 为 secretdata 卷创建请求挂上审计 WAL 扫描进度作用域（失败仅告警，
// 不阻断建卷/扫描：断点续扫本身仍由 `.scan` 检查点保障）。
func (s *Service) wrapScanJournal(ctx context.Context, owner, typ, name string) context.Context {
	if typ != volume.TypeSecretdata || s.AuditService == nil {
		return ctx
	}
	j, err := secretdata.OpenAuditScanJournal(ctx, s.AuditService, owner, name)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("用户卷扫描审计作用域打开失败（仅告警，不影响扫描）",
				"volume", name, "owner", owner, "error", err)
		}
		return ctx
	}
	if j == nil {
		return ctx
	}
	return volume.WithScanJournal(ctx, j)
}

// --- nil 安全访问器（判据 16 + 36：判返回值而非函数本身）---

func (s *Service) set() *registry.Set {
	if s == nil || s.volSet == nil {
		return nil
	}
	return s.volSet()
}

func (s *Service) cachesOrNil() CacheService {
	if s == nil {
		return nil
	}
	return s.caches
}

func (s *Service) audit(ctx context.Context, evt Record) {
	if s == nil || s.recordAudit == nil {
		return
	}
	s.recordAudit(ctx, evt)
}

// sendJSON 写出 JSON 响应（唯一实现 internal/httpjson；参数顺序 body→code）。
func sendJSON(w http.ResponseWriter, body any, code int) { httpjson.Send(w, code, body) }

// 审计结果取值（与 pkg/audit 同值）。
const (
	ResultSuccess = "success"
	ResultError   = "error"
)

// usageOf / disabledReason 是 nil 安全访问器（判据 16）。
func (s *Service) usageOf(v volume.Volume, owner string) (int64, bool) {
	if s == nil || s.volumeUsage == nil {
		return 0, false
	}
	return s.volumeUsage(v, owner)
}

// msgUserVolumeUnavailable 是「用户卷功能未装配」文案。
const msgUserVolumeUnavailable = "用户卷功能未装配"
