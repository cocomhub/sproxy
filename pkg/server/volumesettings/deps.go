// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumesettings

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// Service 是卷设置 HTTP 面的装配态（卷详情/设置的读、写、刷新、持久化装配）。
//
// 依赖都是**窄能力**：卷集 + 用户卷 + 状态存储 + 缓存接线 + 审计/日志，均为函数字段或
// 接口（不持整个装配根 —— 判据：「`h.` 引用数高 ≠ 高耦合」）。
type Service struct {
	volSet           func() *registry.Set
	userVolumes      func() *uservolume.Store
	cfg              func() *config.Config
	stateStore       func() state.StateStore
	localStore       *state.LocalStateStore
	cacheWiring      cacheSettingsBinder
	volumeStatusMeta func(v volume.Volume, owner string) (usage int64, usageKnown bool, state string)
	logger           *slog.Logger
	recordAudit      func(ctx context.Context, evt Record)
}

// cacheSettingsBinder 是缓存设置面的窄接口（装配层的 cacheWiring 满足它）。
type cacheSettingsBinder interface {
	HandleCacheSettingsPut(w http.ResponseWriter, r *http.Request, name, section string)
	BindSettingsStore(st registry.SettingsStore)
	CacheVolumeSettingsSection(ctx context.Context, name string) (registry.VolumeSettings, bool, error)
}

// SetDeps 一次性注入依赖（nil 字段 = 未装配）。
func (s *Service) SetDeps(volSet func() *registry.Set,
	userVolumes func() *uservolume.Store,
	cfg func() *config.Config,
	stateStore func() state.StateStore,
	localStore *state.LocalStateStore,
	cacheWiring cacheSettingsBinder,
	volumeStatusMeta func(volume.Volume, string) (int64, bool, string),
	logger *slog.Logger,
	recordAudit func(context.Context, Record)) {
	if s == nil {
		return
	}
	s.volSet, s.userVolumes, s.cfg = volSet, userVolumes, cfg
	s.stateStore, s.localStore = stateStore, localStore
	s.cacheWiring, s.volumeStatusMeta = cacheWiring, volumeStatusMeta
	s.logger, s.recordAudit = logger, recordAudit
}

// --- nil 安全访问器（判据 16）---

func (s *Service) set() *registry.Set {
	if s == nil || s.volSet == nil {
		return nil
	}
	return s.volSet()
}

// Record 是本域上报记录（装配层映射到 server.AuditEvent 落审计；R35-c 不占 pkg/audit）。
type Record struct {
	Action, Volume, ObjectType, Object, Result, Detail string
}

func (s *Service) userVols() *uservolume.Store {
	if s == nil || s.userVolumes == nil {
		return nil
	}
	return s.userVolumes()
}

func (s *Service) audit(ctx context.Context, name, section, result, detail string) {
	if s == nil || s.recordAudit == nil {
		return
	}
	s.recordAudit(ctx, Record{Action: ActionVolumeSettingsUpdate, Volume: name, Object: name + "/" + section,
		ObjectType: "volume", Result: result, Detail: detail})
}

func (s *Service) StateStoreFn() state.StateStore {
	if s == nil || s.stateStore == nil {
		return nil
	}
	return s.stateStore()
}

func (s *Service) statusMeta(v volume.Volume, owner string) (int64, bool, string) {
	if s == nil || s.volumeStatusMeta == nil {
		return 0, false, ""
	}
	return s.volumeStatusMeta(v, owner)
}

// ActionVolumeSettingsUpdate 是卷设置更新审计动作（与装配层 auditActionVolumeSettingsUpdate 同值）。
const ActionVolumeSettingsUpdate = "volume_settings_update"
