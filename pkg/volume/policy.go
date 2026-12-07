// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume

// policy.go 承载**卷策略**的纯函数（唯一实现），供 `pkg/files`（领域层）与
// `pkg/server`（装配层）共用。
//
// 为什么在这里（2026-12-05 收敛）：`defaultVolumeAllows` 此前在两侧**各写一份**逐字相同的
// 实现，靠 `pkg/server/helper_impl_drift_test.go` 的「函数体逐字一致」门禁维持同步。
// 但 `pkg/files` 受 R2 门禁限制**不得 import `pkg/volume/registry`**（子包），而
// `pkg/server` 用的是 `*registry.Set` ⇒ 无法把函数放进 registry 供两侧共用。
// `pkg/volume` 是两侧都允许导入的公共父包，且判据只依赖 `Volume`/ACL（本包类型）
// ⇒ 以**窄接口**收参，双方各自的卷集合都天然满足（结构类型）。

// VolumeSetLookup 是卷策略需要的**最小**卷集合视图（`*registry.Set` 与 `pkg/files.VolumeSet`
// 都满足它 —— 后者已声明 `Default`/`ByName`）。
type VolumeSetLookup interface {
	// Default 返回默认卷。
	Default() Volume
	// ByName 按名取卷（ok=false 表示不存在或不可见）。
	ByName(name string) (Volume, bool)
}

// DefaultVolumeAllows 判断 owner 是否被**默认卷**的 ACL 放行。
//
// 用途：读/删/改名「全视图未命中 → 回落默认租户」之前的护栏——默认卷不在 owner 视图时
// **不得**回落默认租户 Open（否则可经回落读到默认卷自身遗留文件，AD-6）。
//
// 卷集合未装配（旧装配路径，无卷语义）⇒ 恒 true（唯一根即默认，零回归）。
//
// **调用方注意（typed-nil）**：`vs` 是**接口**，把 nil 具体指针（如 `*registry.Set(nil)`）传进来
// 会得到「非 nil 接口」⇒ 本函数的 `vs == nil` 不成立 ⇒ 下游在 nil 接收者上 panic。
// 调用方必须先判**具体指针**为 nil（见 `Handlers.defaultVolumeAllows` /
// `files.Service.defaultVolumeAllows`）。
func DefaultVolumeAllows(vs VolumeSetLookup, owner string) bool {
	if vs == nil {
		return true
	}
	v, ok := vs.ByName(vs.Default().Name)
	return ok && v.Authorize(owner)
}
