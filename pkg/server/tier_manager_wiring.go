// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/tiermanager"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// newTierManager 构造分层迁移管理器（把 7 个窄能力从装配根注入）。
//
// 本文件是**唯一构造点**（装配根原 `newTierManager(h, interval)` 收窄为这里）。
func newTierManager(h *Handlers, interval time.Duration) *tiermanager.Manager {
	return tiermanager.New(tiermanager.Deps{
		VolSet:     func() *registry.Set { return h.volSet },
		TierPolicy: func() config.TierPolicyConfig { return h.tierPolicy() },
		Config:     func() *config.Config { return h.cfgPtr.Load() },
		Logger:     h.logger,
		MoveFile: func(req *http.Request, owner, relName, fromVol, toVol string) (int, tiermanager.Resp) {
			status, resp := h.moveFileBetweenVolumes(req, owner, relName, fromVol, toVol)
			return status, tiermanager.Resp{Success: resp.Success, Message: resp.Message}
		},
		ListUserFiles: func(volName, owner string) ([]tiermanager.FileEntry, error) {
			entries, err := h.listVolumeUserFiles(volName, owner)
			if err != nil {
				return nil, err
			}
			out := make([]tiermanager.FileEntry, len(entries))
			for i, e := range entries {
				out[i] = tiermanager.FileEntry{RelName: e.relName, Size: e.size, MTime: e.mtime}
			}
			return out, nil
		},
		RecordAudit: func(ctx context.Context, evt tiermanager.Event) {
			h.RecordAudit(ctx, AuditEvent{
				Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
				Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
			})
		},
	}, interval)
}

// tierPolicy 返回当前 TierPolicy 配置（读 cfgPtr 实时值；SIGHUP 软重载生效）。
func (h *Handlers) tierPolicy() config.TierPolicyConfig {
	cfg := h.cfgPtr.Load()
	if cfg == nil {
		return config.TierPolicyConfig{}
	}
	return cfg.TierPolicy
}

// volumeByLoc 返回指定 owner 视图内的卷描述（volSet 未装配/nil 时返回 nil）。
func (h *Handlers) volumeByLoc(owner, name string) *volume.Volume {
	if h.volSet == nil || name == "" {
		return nil
	}
	v, ok := h.volSet.ByNameFor(owner, name)
	if !ok {
		return nil
	}
	return &v
}

// pickHotTarget 返回 owner 视图内第一个 tier=hot 本地卷（≠fromVol）；无则空串。
// 供读时回迁（cold → hot）选择目标卷；无 hot 卷 = 不回迁（从 cold 直接读兜底）。
func (h *Handlers) pickHotTarget(owner, fromVol string) string {
	if h.volSet == nil {
		return ""
	}
	view := volume.AllowedVolumes(h.volSet.All(), owner)
	for _, v := range view {
		if v.Name == fromVol {
			continue
		}
		if v.Type != "" && v.Type != volume.TypeLocal {
			continue
		}
		if v.Tier == "" || v.Tier == "hot" {
			return v.Name
		}
	}
	return ""
}

// FileEntry 是迁移候选文件（user 桶内，递归收集）。
type FileEntry struct {
	RelName string // 用户相对路径（不含 user/ 前缀）
	Size    int64
	MTime   time.Time // 修改时间（tier 降级按龄过滤用）
}

// Resp 是装配层统一回包形态（只用到 Success/Message）。
type Resp struct {
	Success bool
	Message string
}
