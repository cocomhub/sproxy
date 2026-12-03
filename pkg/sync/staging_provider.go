// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import "context"

// staging_provider.go 声明**本地中间态（staging）路径提供者**能力：把「写一半的中间文件
// 落在哪个本地目录」从各消费方（baidupcs 上传、分块上传统一 staging 区、转存/备份/归档）
// 收敛到**唯一实现**（缓存池，见 `pkg/volume/cache/staging.go`）。
//
// # 与 StagingQuotaGateFS 的分工（不要混为一谈）
//
//   - `StagingQuotaGateFS` / `StagingQuotaTracker` 只做**配额预留/释放**，不持有目录；
//   - `StagingProvider` 只回答「**路径在哪**」与「转正/放弃」，不做配额记账。
//
// 两者是正交能力：装配层用前者防本地盘被打满，本能力把中间文件放进缓存池自有目录，
// 从而让「中间文件」与「缓存副本」共用同一份磁盘数据（中间态收敛，见设计 §9）。
//
// # 硬约定（实现方与消费方都必须遵守）
//
//  1. **中间文件恒带 `.sproxy-staging.<nonce>.tmp` 后缀**；`CommitStaging` 成功之前，
//     目标的完整文件名**不得**出现（读者看不到半成品）。
//  2. 返回的 path 是**绝对路径**，只在 `CommitStaging` / `AbortStaging` 之前有效；
//     消费方写完后必须二选一收口（不得既 Commit 又 Abort）。
//  3. `CommitStaging` 失败**不得**被当成业务失败：远端写入若已成功，中间态只是缓存
//     加速层的一份副本，调用方按「本次未缓存」处理（fail-open）。
//  4. `AbortStaging` 只删除本能力返回过的 staging 文件；实现对越界/非本 impl 生成的
//     路径必须**拒绝删除**（绝不按通配名清理共享目录）。
//
// # 装配方式
//
// 能力由 `StagingProviderSettable` 经装配层注入到具体实现（如 baidupcs 的 `StorageFS`）。
// 未注入 ⇒ 消费方回退既有行为（各实现自己的本地临时目录），零退化。
type StagingProvider interface {
	// StagingPath 为 ref 分配一条本地 staging 路径并**创建**空文件（父目录按需创建）。
	// ref 不可安全落盘（非法路径段/保留前缀等）、策略拒绝或缓存池不可用 ⇒ 返回错误
	// （调用方回退）。实现按 `ref.Size` 做容量预留与上限判定（<=0 = 未知，只做弱约束）。
	StagingPath(ctx context.Context, ref StagingRef) (string, error)
	// CommitStaging 把 path 处的 staging 文件**转正**为 ref 的完整对象（成功后完整文件名
	// 才出现）。path 必须由同一实现通过 StagingPath 返回。
	//
	// **语义前提**：调用方必须**已把内容成功写入远端**——本方法只把本地中间文件登记为
	// 「与远端一致」的缓存副本。远端写入失败时调用会把未交付内容当成 clean 副本（读命中
	// 而远端没有）；待补传请用 `awaiting_upload` 语义，不要经此方法。
	CommitStaging(ctx context.Context, ref StagingRef, path string) error
	// AbortStaging 放弃并删除 path 处的 staging 文件（幂等；path 不存在视为成功）。
	// path 必须落在本实现的 staging 命名空间内，否则返回错误且不删除任何文件。
	AbortStaging(ctx context.Context, ref StagingRef, path string) error
}

// StagingRef 标识一次 staging 写入的目标对象：与缓存条目身份同形（owner/volume/path）。
//
// 是否使用 Owner/Volume 由实现决定（缓存池用它做选盘/亲和与条目身份），但三者都应在
// Path 中至少能自洽：Path 是**卷内相对路径**（以 "/" 分隔，不以上 "/" 开头）。
//
// Size 是**调用方声明的内容大小**（<=0 = 未知）：实现用它做容量预留/策略判定与写入上限，
// 调用方须保证写入字节数不超过它（超过 ⇒ 实现拒绝转正并清理中间文件）。
type StagingRef struct {
	Owner  string
	Volume string
	Path   string
	Size   int64
}

// StagingProviderSettable 是**装配注入点**：实现方（如 baidupcs 的 StorageFS）接受
// 「卷名 + staging 提供者」注入，未注入（或传 nil）即维持既有本地临时目录行为。
//
// 为什么放在 pkg/sync 而不是具体实现包：装配层（pkg/server）需要在不 import 具体后端
// 模块的前提下探测并注入能力（后端模块是独立 go.mod，反向依赖会成环）。
type StagingProviderSettable interface {
	// SetStagingProvider 注入 staging 提供者（装配期一次；实现按**单次注入契约**处理：
	// 重复注入与 sp==nil 一律忽略，不做卸载/替换）。volume 是所属卷名（条目身份 Volume 段）。
	SetStagingProvider(volume string, sp StagingProvider)
}

// AssertStagingProviderSettable 是 `StagingProviderSettable` 的**类型断言查询助手**：
// 装配层据此判断某 FS 实现是否接受 staging 注入（未实现 ⇒ ok=false，无需注入）。
func AssertStagingProviderSettable(v any) (StagingProviderSettable, bool) {
	s, ok := v.(StagingProviderSettable)
	return s, ok
}
