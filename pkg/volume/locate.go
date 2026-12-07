// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume

// locate.go 承载**「按显式卷名定位文件」**的策略（唯一实现）。
//
// 为什么要收敛（2026-12-05）：该分支此前在 `pkg/files`（`Service.locateForRead` 的 explicitVol 分支）
// 与 `pkg/server`（`Handlers.locateForRead` 的同名分支）**各写一份**逐字相同的实现，
// 连同各自的 `*FileExists` 探针（`volumeFileExists` / `localVolumeFileExists`）共 4 份，
// 靠 `pkg/server/helper_impl_drift_test.go` 的「函数体逐字一致」门禁维持同步。
//
// 放 `pkg/volume` 的理由与 `DefaultVolumeAllows` 相同：`pkg/files` 受 R2 门禁不得 import
// `pkg/volume/registry`（子包），而本判据只依赖 `Volume`/`storage.Root`（本包可见类型）。

import (
	"errors"
	"io/fs"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// VolumeSetRootLookup 是「按名取卷 + 取本地根」的最小视图。
//
// `*registry.Set` 与 `pkg/files.VolumeSet` 都满足（后者已声明 `ByName`/`Root`）。
type VolumeSetRootLookup interface {
	// ByName 按名取卷（ok=false 表示不存在或不可见）。
	ByName(name string) (Volume, bool)
	// Root 返回该卷的本地根（非本地卷/未装配 ⇒ nil）。
	Root(name string) *storage.Root
}

// ExistsOnLocalRoot 判断 `owner/rel` 是否存在于该卷的本地根。
//
// 语义（fail-closed 的三态）：
//   - 卷没有本地根（外部/封装卷）⇒ (false, nil)：**不是**「不存在」，而是「本探针不适用」，
//     调用方据此跳过本地卷分支（外部卷走各自的 stat 接缝）；
//   - `fs.ErrNotExist` ⇒ (false, nil)；
//   - 其它错误 ⇒ (false, err)，**必须**上抛（读不到 ≠ 不存在）。
func ExistsOnLocalRoot(vs VolumeSetRootLookup, volName, owner, rel string) (bool, error) {
	if vs == nil {
		return false, nil
	}
	rt := vs.Root(volName)
	if rt == nil {
		return false, nil
	}
	_, err := rt.Stat(owner + "/" + rel)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, errors.New("探测卷 " + volName + " 文件状态失败: " + err.Error())
}

// LocateExplicitVolume 在**指定卷**上定位文件（读/删/改名/下载的显式 `?volume=` 分支）。
//
// 语义（与 `VolumeRouter` 的全视图定位互补）：
//   - 卷不存在，或 owner 不在该卷 ACL 视图 ⇒ (nil, "", false) —— **fail-closed**，
//     调用方按 404 处理，不泄露卷存在性；
//   - 该卷不是本地卷（无本地根）⇒ 文件不存在于本地根 ⇒ false（外部卷由调用方另行处理）；
//   - 定位成功 ⇒ 返回 (租户, 卷名, true)。
//
// `tenantOf` 由调用方注入（两侧各有租户缓存：`files` 的 runtime / `server` 的 Handlers）。
func LocateExplicitVolume(
	vs VolumeSetRootLookup,
	owner, rel, explicitVol string,
	tenantOf func(volName, owner string) *storage.Tenant,
) (tnt *storage.Tenant, volName string, ok bool) {
	if explicitVol == "" || vs == nil {
		return nil, "", false
	}
	v, found := vs.ByName(explicitVol)
	if !found || !v.Authorize(owner) {
		return nil, "", false
	}
	exists, err := ExistsOnLocalRoot(vs, v.Name, owner, rel)
	if err != nil || !exists {
		return nil, "", false
	}
	if tenantOf == nil {
		return nil, "", false
	}
	t := tenantOf(v.Name, owner)
	if t == nil {
		return nil, "", false
	}
	return t, v.Name, true
}
