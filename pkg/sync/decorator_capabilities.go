// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import "github.com/cocomhub/sproxy/pkg/files/meta"

// DecoratorCapabilities 是**透明装饰器必须共同支持的可选能力集合**（聚合接口）。
//
// # 为什么要有它（机制，2026-11-13）
//
// 历史教训（两次）：新增**可选能力接口**（如 `StorageInspector`、`meta.ChecksumProvider`）后，
// 若某个透明装饰器漏转发，**编译仍通过**，但上层 `fs.(能力)` 断言恒为 false ⇒
// **静默回落重路径** ⇒ 优化归零（#1127 的收益就曾在真实装饰链上失效）。
//
// 本接口把「装饰器必须支持哪些能力」变成**编译期契约**：
//   - 每个透明装饰器写一句 `var _ DecoratorCapabilities = (*XxxFS)(nil)`；
//   - **新增可选能力**时，只要把它加进本接口 ⇒ **所有装饰器立即编译失败** ⇒ 强制补齐转发；
//   - 若某能力**只部分装饰器支持**（有豁免），则**不要**放进来 —— 它由 R21 门禁
//     （`internal/archcheck/capability_parity_gate_test.go`）按「登记 + 豁免」逐项把关。
//
// ⇒ 两层合起来：**聚合接口管「共同能力」（编译期）** + **R21 管「差异能力」（运行期门禁 + 文档）**。
//
// # 注意（不要放进来的东西）
//
//   - `FS` 本身（基础接口，另有断言）；
//   - `StagingQuotaTracker`（配额钩子的**参数**接口，非 FS 能力）；
//   - **处理层**（如 `EncryptedFS`/`SecretdataFS`）**不适用**：它们改字节语义
//     （RangeReader 的 offset 在密文空间），可选能力**不得**透明转发。
type DecoratorCapabilities interface {
	WriteIfAbsent
	ReserveSpace
	LocalVolume
	RangeReader
	MetaExtraUpdater
	NameLister
	// MD5Lister（带摘要的列举）：与 NameLister 同类只读能力 ⇒ 纳入聚合接口，
	// 漏转发会在编译期失败（否则消费方回落 ListDir，实测慢 95 倍）。
	MD5Lister
	DirectURLProvider
	BatchVerifier
	RapidRefresher
	DirMetaCleaner
	StorageInspector
	TreeInspector
	StagedPathReuse
	Mover
	Copier
	Linker
	StagingQuotaCapable
	StagingQuotaExempt
	// ContentLocator（按内容 sha256 反查路径）：**只读**能力，所有透明装饰器都应转发
	// （否则装配链上永远断言失败 ⇒ 功能静默不可用 ✗）。
	ContentLocator
	// OrphanAuditor（只读孤儿审计）：同属透明可转发能力 ⇒ 纳入聚合接口，漏转发编译期失败。
	OrphanAuditor
	// MetaAuditor（只读元数据审计）：同属透明可转发能力 ⇒ 纳入聚合接口。
	MetaAuditor

	// SourceStatter（返回底层事实的 Stat，不合成）：**正是历史漏网点**的同类——
	// trusted 的写后校验必须以它为准，漏转发会让校验重新读到 CachedFS 的合成值。
	SourceStatter

	// CacheInvalidator（缓存条目失效）：**卷层**据此在检测到解密/校验失败时让缓存失效并回源。
	// 必须转发：漏转发 ⇒ 上层 `AssertCacheInvalidator` 恒 false ⇒ 失效永不生效（静默降级）。
	CacheInvalidator

	// —— 跨包能力（`pkg/files/meta`）：**正是历史漏网点** ——
	meta.Provider
	meta.ChecksumProvider
}
