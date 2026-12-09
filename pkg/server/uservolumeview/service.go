// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package uservolumeview 是**用户自有卷**的 HTTP 面（创建/列出/删除 + 缓存联动失效）。
//
// 为什么不是并入 `pkg/server/uservolume`：该包的 `Store` 被 `pkg/server/volumecache`
// 导入，而本面要**调用** volumecache 的失效/快照接口 ⇒ 并入会成环。故与
// `meshview`/`hubview` 同形，用 `xxxview` 后缀独立成包（R79 允许：不同职责后缀）。
package uservolumeview

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/server/volumecache"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// Service 是用户卷 HTTP 面的装配态。
type Service struct {
	userVolumes    *uservolume.Store
	caches         CacheService
	volSet         func() *registry.Set
	syncMgr        *syncmgr.Manager
	volumeUsage    func(v volume.Volume, owner string) (int64, bool)
	disabledReason func(name string) (string, bool)
	forgetSettings func(ctx context.Context, name string)
	logger         *slog.Logger
	recordAudit    func(ctx context.Context, evt Record)
}

// CacheService 是本面用到的缓存联动能力（volumecache.Service 满足）。
type CacheService interface {
	NoteVolume(owner string, v volume.Volume)
	SnapshotVolume(name string) *volumecache.Snapshot
	RestoreVolume(name string, snap *volumecache.Snapshot)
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
func (s *Service) SetDeps(userVolumes *uservolume.Store, caches CacheService,
	volSet func() *registry.Set, syncMgr *syncmgr.Manager,
	volumeUsage func(volume.Volume, string) (int64, bool),
	disabledReason func(string) (string, bool),
	forgetSettings func(context.Context, string),
	logger *slog.Logger, recordAudit func(context.Context, Record)) {
	if s == nil {
		return
	}
	s.userVolumes, s.caches, s.volSet = userVolumes, caches, volSet
	s.syncMgr, s.volumeUsage = syncMgr, volumeUsage
	s.disabledReason, s.forgetSettings = disabledReason, forgetSettings
	s.logger, s.recordAudit = logger, recordAudit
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
