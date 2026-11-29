// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// window_blob_cache.go —— **窗口密文内存 LRU 缓存**（2026-10-25 实测性能修复）。
//
// 背景（真机实测 2.1GB 下载）：RangeSeeker 读窗口 4MiB ⇒ 8MiB chunk = 2 个读窗口；
// 每个读窗口 offset 与写侧窗口边界不对齐 ⇒ need=2 ⇒ **每窗口读 2 个 4MiB 窗口文件 +
// 2 次 sha256 校验**。实测 40s 内 readWindows 被调用 6083 次 ⇒ 读 48GB + sha256 48GB
// ⇒ 每 chunk 稳定 2.1s（全热下载仅 21MB/s，远低于磁盘/CPU 上限）。
//
// 本缓存：窗口密文首次从磁盘读入时校验 checksum（fail-closed），之后同窗口的重复读
// 全内存命中（零磁盘、零 sha256）。预算按字节 LRU 淘汰（默认 256MiB，可容纳 ~64 个
// 4MiB 窗口 ≈ 256MiB 文件顺序读的工作集）。
//
// 实现说明（2026-11-27）：淘汰语义复用能力包 `pkg/sync.BudgetLRU`（全仓唯一实现）；
// 本类型退化为**薄嵌入**，缓存行为不变。

import syncpkg "github.com/cocomhub/sproxy/pkg/sync"

// defaultWindowBlobCacheBytes 是窗口密文内存缓存默认预算（256MiB）。
const defaultWindowBlobCacheBytes = 256 << 20

// windowBlobCache 是窗口密文的字节预算 LRU 缓存（并发安全）。
//
// nil 语义：本类型是 `syncpkg.BudgetLRU` 的纯嵌入，没有额外包装方法，而
// `newWindowBlobCache` 在预算为负时返回 nil（缓存关闭）⇒ **调用方须先判 nil** 再调用任何
// 提升方法（与 blockletCache/metaEntryCache 一致；生产调用点均已判空）。
type windowBlobCache struct {
	*syncpkg.BudgetLRU[[]byte]
}

// newWindowBlobCache 构造缓存；budget<0 关闭（返回 nil）。budget == 0 视为默认。
func newWindowBlobCache(budget int64) *windowBlobCache {
	inner := syncpkg.NewBudgetLRU[[]byte](budget, defaultWindowBlobCacheBytes,
		func(b []byte) int64 { return int64(len(b)) })
	if inner == nil {
		return nil
	}
	return &windowBlobCache{BudgetLRU: inner}
}
