// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume

import (
	"path/filepath"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// VolumeSetView 是「卷集合的只读视图」：`pkg/files.VolumeSet` 与
// `pkg/volume/registry.Set` 都满足它，因此本文件的两个函数对两侧都可用。
type VolumeSetView interface {
	All() []Volume
	Root(name string) *storage.Root
	Pool(name string) *quota.Pool
}

// volumeForTenant 按「租户根绝对路径 == <卷根>/<tenantID>」定位租户所在卷。
//
// 判定依据：`volumeTenant`/`tenantFor` 恰以该路径 `OpenRoot` 建立租户，
// 故 `Clean` 后精确相等即可（不做前缀匹配，避免相似前缀误判）。
func volumeForTenant(vs VolumeSetView, tnt *storage.Tenant) (Volume, bool) {
	if vs == nil || tnt == nil || tnt.Root() == nil {
		return Volume{}, false
	}
	tenantAbs, ok := tnt.Root().Abs("")
	if !ok {
		return Volume{}, false
	}
	tenantAbs = filepath.Clean(tenantAbs)
	for _, v := range vs.All() {
		rt := vs.Root(v.Name)
		if rt == nil {
			continue
		}
		volOwnerAbs, ok2 := rt.Abs(tnt.ID)
		if !ok2 {
			continue
		}
		if filepath.Clean(volOwnerAbs) == tenantAbs {
			return v, true
		}
	}
	return Volume{}, false
}

// VolumeForTenant 返回租户所在卷名（未命中 ⇒ 空串）。
//
// 唯一实现（2026-12-09 收敛）：此前 `pkg/files.volumeNameForTenant`、
// `pkg/files.volumePoolForTenant`、`pkg/server.volumePoolForTenant` 三份**逐字同构**的
// 定位循环（最大 0.62 相似度、靠源码体断言守卫），其中两份的差异只有「返回卷名还是卷池」。
func VolumeForTenant(vs VolumeSetView, tnt *storage.Tenant) string {
	if v, ok := volumeForTenant(vs, tnt); ok {
		return v.Name
	}
	return ""
}

// PoolForTenant 返回租户所在卷的容量池（未命中 / 无池 ⇒ nil，调用方按「无卷语义」跳过）。
func PoolForTenant(vs VolumeSetView, tnt *storage.Tenant) *quota.Pool {
	v, ok := volumeForTenant(vs, tnt)
	if !ok {
		return nil
	}
	return vs.Pool(v.Name)
}
