// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import syncpkg "github.com/cocomhub/sproxy/pkg/sync"

// 块级明文缓存的容量：按**字节预算** LRU 淘汰（默认 64MiB，见 `defaultBlockletCacheBytes`）
// —— 单块最大 4MiB ⇒ 默认约 16 块。
//
// 实现说明（2026-11-27）：淘汰语义已上移到能力包 `pkg/sync.BudgetLRU`（全仓唯一实现，
// 缓存池与 secretdata 共用）。本类型现为**薄嵌入**，对外 API（`Get`/`Put`/`InvalidatePrefix`/
// `Clear`/`Budget`）与行为**逐条保持不变** ⇒ 既有调用点只做方法名大小写调整。

// defaultBlockletCacheBytes 是块级明文缓存的默认字节预算（64MiB）。
//
// 为什么取 64MiB：偏离线随机读（截图/抽帧）会反复命中同一批块；预算再大收益递减而内存
// 压力上升；再小则跨窗口重读明显。可用 `Options.BlockletCacheBytes` 覆盖（<=0 用默认，
// <0 关闭缓存）。
const defaultBlockletCacheBytes = 64 << 20

// blockletCache 是块级明文的按字节预算 LRU（嵌入通用实现，方法直接提升）。
type blockletCache struct {
	*syncpkg.BudgetLRU[[]byte]
}

// newBlockletCache 构造缓存；budget<0 关闭（返回 nil，各方法对 nil 接收者安全）。
func newBlockletCache(budget int64) *blockletCache {
	inner := syncpkg.NewBudgetLRU[[]byte](budget, defaultBlockletCacheBytes,
		func(b []byte) int64 { return int64(len(b)) })
	if inner == nil {
		return nil
	}
	return &blockletCache{BudgetLRU: inner}
}
