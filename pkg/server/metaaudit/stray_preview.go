// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// stray_preview.go：`blob_stray_meta` 事项的**只读预检**（给出候选数与下一步命令）。
//
// 为什么在 metaaudit 包：stray 的概念与上报都在本包；真删是不可逆动作（必须人工执行），
// 这里只做 dry-run 并返回可直接抄的摘要，装配根不再多一行（R78 棘轮）。

import (
	"context"
	"fmt"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// resolveStrayBackend 解析预检目标卷后端：ctx actor owner 优先；无 actor 时仅当
// 候选卷唯一，或同名候选中**恰有一个**实现 StrayMetaReclaimer 时可解析（否则 fail-closed）。
func resolveStrayBackend(ctx context.Context, vols *registry.Set, volumeName string) (registry.ExternalBackend, error) {
	if actor := authn.ActorFrom(ctx); actor != "" {
		if be := vols.ExternalFor(storage.NormalizeOwner(actor), volumeName); be != nil {
			return be, nil
		}
	}
	if be := vols.ExternalFor("", volumeName); be != nil {
		return be, nil
	}
	cands := volume.VolumesByName(vols.All(), volumeName)
	if len(cands) == 1 {
		be := vols.ExternalFor(cands[0].Owner, volumeName)
		if be == nil {
			return nil, fmt.Errorf("卷 %q 不存在或未装配后端", volumeName)
		}
		return be, nil
	}
	var capable []registry.ExternalBackend
	for _, v := range cands {
		be := vols.ExternalFor(v.Owner, volumeName)
		if rc, ok := any(be).(registry.StrayMetaReclaimer); ok && rc != nil {
			capable = append(capable, be)
		}
	}
	if len(capable) == 1 {
		return capable[0], nil
	}
	if len(cands) == 0 {
		return nil, fmt.Errorf("卷 %q 不存在", volumeName)
	}
	return nil, fmt.Errorf("卷 %q 存在多个同名候选且无法唯一解析（需要 owner 上下文）", volumeName)
}

// PreviewStrayMetaReclaim 对卷跑一次「索引外 meta 回收」预检（dry-run），返回人类可读摘要。
//
// 返回空串表示预检未发现可回收项（调用方据此判「事项可能已失效」）。
func PreviewStrayMetaReclaim(ctx context.Context, vols *registry.Set, volumeName string) (string, error) {
	if vols == nil {
		return "", fmt.Errorf("卷集合未装配")
	}
	be, rerr := resolveStrayBackend(ctx, vols, volumeName)
	if rerr != nil {
		return "", rerr
	}
	rc, ok := any(be).(registry.StrayMetaReclaimer)
	if !ok || rc == nil {
		return "", fmt.Errorf("卷 %q 的后端不支持回收索引外 meta（需 secretdata 卷）", volumeName)
	}
	rep, err := rc.ReclaimStrayMetas(ctx, "", true)
	if err != nil {
		return "", err
	}
	if rep.Candidates == 0 {
		return "", nil
	}
	return fmt.Sprintf("预检发现 %d 个索引外 meta 可回收（dry-run，未删任何东西）；确认后执行："+
		"`sclient volume reclaim-stray --volume %s --backup-dir <备份目录> --dry-run=false`",
		rep.Candidates, volumeName), nil
}
