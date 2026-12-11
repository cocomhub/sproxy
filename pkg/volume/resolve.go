// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume

// resolve.go 承载**「owner + 卷内相对路径 → (卷名, 租户)」的唯一实现**。
//
// 为什么要收敛（2026-12-11，装配根瘦身 Phase 4）：同一条解析在 `pkg/server` 被复制成
// **4 个 per-domain 变体** —— `locateOwnerFile`（真身）、`locateOwnerFileForFiles`
// （纯类型转换）、`locateOwnerFileForVerify`（纯字段拆包）、`locateOwnerFileForVersioning`
// （**逐字委托** ForVerify）。根因不是"域太大"，而是**解析入口只有一个且挂在 God object
// `*Handlers` 上** ⇒ 每下放一个域就要为它写一个只差签名的适配器（45 个域包累计 81 个
// 解析类注入点）。把解析收敛到本包后，域包只注入**一个**能力（判据 43/44）。
//
// 放 `pkg/volume` 的理由与同族的 `locate.go`（「按显式卷名定位」）一致：本判据只依赖
// `Volume` / `storage.Root` / `Router`（本包可见类型），`pkg/files` 与 `pkg/server` 共用
// 同一份实现，不会成环。

import "github.com/cocomhub/sproxy/pkg/storage"

// Resolution 是一次「owner + 卷内相对路径」的解析结果。
//
// 与 `RouterLocation` 的差别只有两点（都是装配层语义，Router 本身不持有）：
//   - `VolumeName` 已**回填默认卷名**（`RouterLocation.Volume` 空串 = 默认卷，但不携带名字）；
//   - `Tenant` 与卷名同源于一次解析，调用方无需二次查询。
type Resolution struct {
	// VolumeName 是命中的卷名；空串表示**未装配卷集**（旧装配路径），不是"默认卷"。
	VolumeName string
	// Tenant 是该卷上 owner 的租户句柄；nil 表示不可用（调用方 fail-closed）。
	Tenant *storage.Tenant
}

// Resolver 是「owner+rel → 卷/租户」的**唯一实现**（装配根与 pkg/files 共用）。
//
// 并发安全：本身不持有可变状态，只依赖注入的函数与 `TenantCache`（后者自身并发安全）。
type Resolver struct {
	router  *Router
	tenants *storage.TenantCache
	// defaultVolume 返回默认卷名（装配层持有卷集；nil = 未装配卷集 ⇒ 不回填）。
	//
	// 为什么用函数而非字符串：默认卷名随运行时配置/卷集重建而变化，取值必须**延迟**到
	// 调用时刻（与 `Handlers.volSet` 的可替换性一致）。
	defaultVolume func() string
}

// NewResolver 构造 Resolver。三个参数都可为 nil（nil ⇒ 对应能力不可用，fail-closed）：
//   - router 为 nil ⇒ `Locate` 恒未命中；
//   - tenants 为 nil ⇒ `TenantFor` 恒返回 nil；
//   - defaultVolume 为 nil ⇒ `Locate` 不回填默认卷名（`Resolution.VolumeName` 保持空串）。
func NewResolver(router *Router, tenants *storage.TenantCache, defaultVolume func() string) *Resolver {
	return &Resolver{router: router, tenants: tenants, defaultVolume: defaultVolume}
}

// Locate 解析 owner 的卷内相对路径落在哪个卷、以及该卷上 owner 的租户。
//
// 语义与装配根既有 `locateOwnerFile` **逐字一致**（迁移期由对照测试锁定）：
//   - owner 归一化由 `Router.Locate` 内部完成（`storage.NormalizeOwner`）；
//   - 命中默认卷时回填默认卷名（装配层自持，Router 不携带）；
//   - 未命中 / 非法 owner / 未装配 ⇒ `(Resolution{}, false)`。
func (r *Resolver) Locate(owner, rel string) (Resolution, bool) {
	if r == nil || r.router == nil {
		return Resolution{}, false
	}
	loc, ok := r.router.Locate(owner, rel)
	if !ok {
		return Resolution{}, false
	}
	volName := loc.Volume
	if volName == "" && r.defaultVolume != nil {
		volName = r.defaultVolume()
	}
	return Resolution{VolumeName: volName, Tenant: loc.Tenant}, true
}

// TenantFor 返回 owner 的租户（空 owner → anonymous）。
//
// 语义与装配根既有 `tenantFor` **逐字一致**：归一化后查 `TenantCache`；未装配缓存 /
// 已关闭 / 非法 owner ⇒ nil（调用方按 400 处理，**绝不回落全局根**）。
func (r *Resolver) TenantFor(owner string) *storage.Tenant {
	if r == nil || r.tenants == nil {
		return nil
	}
	return r.tenants.TenantFor(storage.NormalizeOwner(owner))
}
