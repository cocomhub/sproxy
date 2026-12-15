// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

import (
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// ResolveTransferFS 解析转存目标卷的用户视图（可信卷语义）：按 owner 命名空间取
// VolumeViewFor + 卷描述；owner 为空时仅当卷名全局唯一才解析（兼容 owner-less 接口，
// 跨 owner 同名歧义 fail-closed）。
func ResolveTransferFS(set *registry.Set, owner, volumeName string) (syncpkg.FS, string, volume.Volume, bool) {
	if set == nil {
		return nil, "", volume.Volume{}, false
	}
	if owner == "" {
		var vol volume.Volume
		n := 0
		for _, v := range set.All() {
			if v.Name == volumeName {
				vol = v
				n++
			}
		}
		if n != 1 {
			return nil, "", volume.Volume{}, false
		}
		owner = vol.Owner
	}
	fs, ok := set.VolumeViewFor(owner, volumeName, registry.ViewUser)
	if !ok || fs == nil {
		return nil, "", volume.Volume{}, false
	}
	vol, vok := set.ByNameFor(owner, volumeName)
	if !vok {
		return fs, "", volume.Volume{}, false
	}
	return fs, registry.SchemeOf(vol.Type), vol, true
}
