// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/state"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// 本文件是 Deps 的**nil 安全访问器**（判据 16：写了访问器 ≠ 用了访问器 ⇒ 全部调用点
// 必须经这里，不得直读 s.d.X）。
//
// 为什么必须 nil 安全：`Service` 在测试里以 `&Service{}` 零值构造（未注入 Deps），
// 直调 `s.d.Fn(...)` 会在未装配时 panic —— 生产路径不会，但测试/降级路径会。

func (s *Service) boundVolSet() *registry.Set {
	if s == nil || s.d.VolSet == nil {
		return nil
	}
	return s.d.VolSet()
}

func (s *Service) volumeAllowed(owner, volName string) bool {
	if s == nil || s.d.VolumeAllowedFor == nil {
		return false
	}
	return s.d.VolumeAllowedFor(owner, volName)
}

func (s *Service) requestOwner(r *http.Request) string {
	if s == nil || s.d.Owner == nil {
		return ""
	}
	return s.d.Owner(r)
}

func (s *Service) normalizeOwner(name string) string {
	if s == nil || s.d.NormalizeOwner == nil {
		return name
	}
	return s.d.NormalizeOwner(name)
}

func (s *Service) requestRole(r *http.Request) string {
	if s == nil || s.d.RoleOfRequest == nil {
		return ""
	}
	return s.d.RoleOfRequest(r)
}

func (s *Service) recordAudit(ctx context.Context, evt Event) {
	if s == nil || s.d.EmitEvent == nil {
		return
	}
	s.d.EmitEvent(ctx, evt)
}

func (s *Service) settingsState() state.StateStore {
	if s == nil || s.d.SettingsStateStore == nil {
		return nil
	}
	return s.d.SettingsStateStore()
}

func (s *Service) settingsStateDir() string {
	if s == nil || s.d.SettingsStateDir == nil {
		return ""
	}
	return s.d.SettingsStateDir()
}

func (s *Service) collectVolumeSettings(ctx context.Context, be registry.ExternalBackend) ([]registry.VolumeSettings, bool, error) {
	if s == nil || s.d.CollectVolumeSettings == nil {
		return nil, false, nil
	}
	return s.d.CollectVolumeSettings(ctx, be)
}

func (s *Service) auditSetting(ctx context.Context, name, section, result, detail string) {
	if s == nil || s.d.AuditSettings == nil {
		return
	}
	s.d.AuditSettings(ctx, name, section, result, detail)
}
