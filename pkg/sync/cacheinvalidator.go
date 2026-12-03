// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// cacheinvalidator.go 定义「缓存条目失效」可选能力（2026-12-03）。
//
// 为什么需要：缓存是**加速层**，其数据损坏应表现为 **miss**（回源重取），而不是让读失败。
// 但缓存层（`pkg/volume/cache`）只看**密文窗口**，不知道密文边界 ⇒ **无法自行判定内容是否损坏**。
// 判定权在**卷层**（secretdata 的 AES-GCM tag、trusted 的 meta 校验）。
//
// ⇒ 提供一个极小的可选能力：卷层检测到「缓存返回的数据解不开/校验失败」时，调用它让缓存
// 失效该对象，然后**重试一次**（此时必然 miss ⇒ 回源拿到正确数据）。
//
// 实现方：`pkg/volume/cache.CachedFS`（装饰器层，见 `InvalidateObject`）。
// 消费方：卷层（secretdata 等）——只在「解密/校验失败」这一确定性的损坏信号上调用，
// 不对网络错误等瞬时故障失效缓存（否则会无谓丢缓存）。

import "context"

// CacheInvalidator 是「让指定对象的缓存失效」的可选能力（装饰器应透明转发）。
//
// 语义：
//   - 返回 nil = 失效完成（或本层无缓存，属 no-op）；
//   - 错误不阻断业务（调用方通常记 Warn 后继续按原错误返回）。
//
// `rel` 是**视图相对键**（调用方键空间），实现方按自身键空间映射。
type CacheInvalidator interface {
	InvalidateCachedObject(ctx context.Context, rel string) error
}

// AssertCacheInvalidator 探测 FS 是否提供缓存失效能力（不可用 ⇒ nil）。
func AssertCacheInvalidator(fs FS) CacheInvalidator {
	if fs == nil {
		return nil
	}
	ci, ok := fs.(CacheInvalidator)
	if !ok {
		return nil
	}
	return ci
}
