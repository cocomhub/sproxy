// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// volume_ambiguity.go：未指定 ?volume= 时的歧义 fail-closed 检查。
//
// 兼容期策略：单卷/唯一命中仍沿用既有默认回落（旧客户端 Volume="" auto 契约不破坏）；
// 若同一路径在 owner 可见的多个卷中**同时存在**，缺失 volume 的定位不再任取首个/默认，
// 而是 409 要求显式指定卷（AD-4 安全方向）。

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/volume"
)

// localVolumesHoldingRel 返回 owner 可见本地卷中持有 rel 的卷名（只读探测；错误按未命中）。
func (s *Service) localVolumesHoldingRel(owner, rel string) []string {
	vs := s.rt.volSet()
	if vs == nil || rel == "" {
		return nil
	}
	var out []string
	for _, v := range volume.AllowedVolumes(vs.All(), owner) {
		if !v.Authorize(owner) || !s.volHasLocalRoot(v.Owner, v.Name) {
			continue
		}
		rt := s.volRoot(v.Owner, v.Name)
		if rt == nil {
			continue
		}
		if _, err := rt.Stat(owner + "/" + rel); err == nil {
			out = append(out, v.Name)
		}
	}
	return out
}

// externalVolumesHoldingRel 返回候选外部卷中持有 remotePath 的卷名（只读探测；错误按未命中）。
func (s *Service) externalVolumesHoldingRel(ctx context.Context, owner string, vols []string, remotePath string) []string {
	ops := s.rt.externalVolOps()
	if ops == nil || len(vols) == 0 {
		return nil
	}
	var out []string
	for _, name := range vols {
		if n, _, err := ops.ExternalStat(ctx, owner, name, remotePath); err == nil && n >= 0 {
			out = append(out, name)
		}
	}
	return out
}

// rejectAmbiguousVolumeTarget 在未指定 volume 时拒绝跨卷同路径歧义（409 要求显式 volume）。
func (s *Service) rejectAmbiguousVolumeTarget(ctx context.Context, owner, rel, remotePath string) error {
	vs := s.rt.volSet()
	if vs == nil {
		return nil
	}
	allowed := volume.AllowedVolumes(vs.All(), owner)
	if len(allowed) <= 1 {
		return nil
	}
	local := s.localVolumesHoldingRel(owner, rel)
	ext := s.externalVolumesHoldingRel(ctx, owner, s.externalCandidateVolumes(owner, ""), remotePath)
	if len(local)+len(ext) <= 1 {
		return nil
	}
	return &HTTPError{Status: http.StatusConflict, Message: errMsgVolumeAmbiguous, Reason: reasonVolumeRequired}
}
