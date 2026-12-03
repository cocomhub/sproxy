// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import "context"

// SourceStatter 是 FS 的可选能力：**返回底层（远端）事实的 Stat，不合成、不改写**。
//
// # 为什么需要它（机制）
//
// `FS.Stat` 在装饰链上是「可被中间层改写的视图」：`pkg/volume/cache` 的 `CachedFS` 会对
// `awaiting_upload` 与 `unverified && Rebuilt` 条目**合成**本地元信息（size/mtime 来自缓存
// 条目而非远端），因为那两类状态下「远端不存在但本地有数据」是正常形态，而 `Stat` 被
// 存在性门消费（presign complete / 配额 prev-size / 备份预检）。
//
// 但这使 `Stat` **不能**用作「远端内容事实」的判据。`pkg/volume/trusted` 的写后交叉校验
// （`metaContentMatches`）与 `UpdateMetaExtra` 的前置校验正是这类用法：它们要回答「远端
// 主文件此刻是否仍与我刚落的 sidecar 一致」。读到合成值会得出**错误结论**——典型后果是
// 把刚写好的正确 sidecar 判成「陈旧」而删除，该对象此后读路径无校验（实测复现，回归见
// `pkg/volume/trusted/cache_meta_verify_test.go`）。
//
// 语义：`SourceStat` 恒返回「若不经过本层缓存/视图改写，内层会返回什么」。对**不改写**
// `Stat` 的装饰器，它就是转发内层（因此全部透明装饰器都必须转发，见 R21/R24 的聚合接口
// `DecoratorCapabilities`）；对会改写的层（目前只有 `CachedFS`），它跳过改写。
//
// 消费方式：`AssertSourceStatter(fs)` 取装饰链**最外层**的能力（不是 `Innermost`——后者会
// 穿过封印与键映射，见 `pkg/volume/enclosure` 的 `SealFS`/`ownerFS`）。不可用时调用方回落
// 普通 `Stat`（fail-open，行为与引入本能力前一致）。
type SourceStatter interface { // NOSONAR: S8196 — 能力接口，表达能力语义，设计保留
	// SourceStat 返回 path 的**底层事实**元信息；语义与 FS.Stat 一致（不存在返回
	// (nil, nil)，目录返回 IsDir=true），但**不做**本层的合成/改写。
	SourceStat(ctx context.Context, path string) (*Entry, error)
}

// AssertSourceStatter 取装饰器链**最外层**的「非合成 Stat」能力。
//
// 不能用 Innermost：`Inner()` 下探会剥掉封印（`enclosure.SealFS` 的读判定）、配额与键映射
// （`PrefixFS`/`ownerFS`），那会让校验读到本不该可见的路径。外层实现即已正确穿透本层语义。
func AssertSourceStatter(fs FS) (SourceStatter, bool) {
	if fs == nil {
		return nil, false
	}
	s, ok := fs.(SourceStatter)
	return s, ok
}
