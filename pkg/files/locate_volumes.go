// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// locate_volumes.go 提供「同一相对路径在哪些卷可见」的只读定位接口
// （GET /api/volumes/locate?filename=…）。
//
// 为什么需要（显式卷契约 / AD-4 冲突 UX）：
//   - 当前 AD-4 保证同一 owner 视图内同 rel 至多落在**一个**卷，但客户端/用户在写入前
//     无法知道该路径已在哪个卷（只能等 409 文案）；显式卷操作又要求调用方先选对卷。
//   - 本接口只读探测 owner 可见卷（本地卷走 Root.Stat，外部卷走 ExternalStat），不创建
//     任何目录、不修改任何状态；返回候选卷列表供 UI/调用方选择或解释冲突。
//
// 注意：外部卷的 ExternalStat 只回答文件是否存在；目录不保证返回命中（与外部后端能力
// 一致）。响应保持「最佳努力但显式」：单个卷探测失败不阻止其它卷结果，但只返回确定命中。

package files

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// LocatedVolume 是 locate 接口的单个命中项。
type LocatedVolume struct {
	Volume string `json:"volume"`
	Kind   string `json:"kind"` // local | external
}

// LocateVolumes 返回 owner 可见卷中拥有该文件的卷列表（只读、不建目录）。
func (s *Service) LocateVolumes(ctx context.Context, owner, remotePath string) ([]LocatedVolume, error) {
	clean, verr := pathguard.ValidateFilePath(remotePath)
	if verr != nil {
		return nil, &HTTPError{Status: http.StatusBadRequest, Message: "无效的文件路径"}
	}
	owner = normalizeOwner(owner)
	vs := s.rt.volSet()
	out := make([]LocatedVolume, 0, 2)
	if vs == nil {
		return out, nil
	}
	ext := s.rt.externalVolOps()
	for _, v := range vs.All() {
		if !v.Authorize(owner) {
			continue
		}
		if s.volHasLocalRoot(v.Owner, v.Name) {
			if s.probeLocalVolume(v, s.volRoot(v.Owner, v.Name), owner, clean) {
				out = append(out, LocatedVolume{Volume: v.Name, Kind: "local"})
			}
			continue
		}
		if s.probeExternalVolume(ctx, ext, owner, v.Name, clean) {
			out = append(out, LocatedVolume{Volume: v.Name, Kind: "external"})
		}
	}
	return out, nil
}

// probeLocalVolume 只读探测本地卷（Root.Stat，不创建租户目录）。
func (s *Service) probeLocalVolume(v volume.Volume, root *storage.Root, owner, clean string) bool {
	if root == nil {
		return false
	}
	loc, lerr := v.ResolveUserLocation(owner, volume.Path(clean))
	if lerr != nil {
		return false
	}
	if _, serr := root.Stat(loc.FSPath()); serr == nil {
		return true
	} else if !errors.Is(serr, fs.ErrNotExist) {
		s.rt.logger().Warn("locate: 本地卷探测失败（跳过）", "volume", v.Name, "error", serr)
	}
	return false
}

// probeExternalVolume 只读探测外部卷（ExternalStat；仅文件存在性）。
func (s *Service) probeExternalVolume(ctx context.Context, ext ExternalVolumeOps, owner, volName, clean string) bool {
	if ext == nil {
		return false
	}
	size, _, eerr := ext.ExternalStat(ctx, owner, volName, clean)
	if eerr != nil {
		s.rt.logger().Warn("locate: 外部卷探测失败（跳过）", "volume", volName, "error", eerr)
		return false
	}
	return size >= 0
}

// LocateVolumesHTTP 处理 GET /api/volumes/locate?filename=<rel>。
func (s *Service) LocateVolumesHTTP(w http.ResponseWriter, r *http.Request) {
	filename := strings.TrimSpace(r.URL.Query().Get("filename"))
	if filename == "" {
		s.sendJSON(w, map[string]any{"success": false, "message": "缺少 filename"}, http.StatusBadRequest)
		return
	}
	matches, err := s.LocateVolumes(r.Context(), s.rt.actorOf(r), filename)
	if err != nil {
		if he := asHTTPError(err); he != nil {
			s.sendJSON(w, map[string]any{"success": false, "message": he.Message}, he.Status)
			return
		}
		s.sendJSON(w, map[string]any{"success": false, "message": "定位失败"}, http.StatusInternalServerError)
		return
	}
	s.sendJSON(w, map[string]any{
		"success": true, "filename": filename,
		"matches": matches, "total": len(matches),
	}, http.StatusOK)
}
