// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// decorator_forward.go 是**透明装饰器转发可选能力**的唯一实现集合。
//
// 为什么需要（2026-12-05 收敛）：R21/R24 要求每个透明装饰器都转发同一组可选能力，
// 于是 ~10 个装饰器各写了一份「断言 inner 实现某能力 → 委托 → 否则返回哨兵/零值」。
// 这些副本的共同风险是**漏转发即静默降级**（上层 `fs.(能力)` 断言恒 false，功能悄悄
// 不可用），而漏转发通常发生在「新增能力时只改了一部分装饰器」。
//
// 收敛后：每个装饰器的方法退化成一行委托，**不支持时的返回语义集中在这一个文件**——
// 新增能力只需在此加一个函数，所有装饰器同时获得正确行为（仍需各自声明方法以满足编译期
// 聚合断言，故不能用嵌入统一提供）。
//
// 键空间装饰器（`PrefixFS` / `ownerFS`）**例外**：它们必须先做 key 映射再委托
// （门禁 R66），故保留自己的实现，不使用这里的 helper。

import (
	"context"
	"errors"
	"fmt"
)

// ErrUnsupported 用于表达「底层未实现该可选能力」。

// VerifyManyVia 转发批量校验；底层未实现 ⇒ **nil**。
//
// 返回 nil（而非「全部 mismatch」）是硬约定：调用方会把 mismatch 读成「需要重传」，
// 而 nil 表示「无法判定 ⇒ 跳过批量校验」（见 BatchVerifier 的文档）。
func VerifyManyVia(ctx context.Context, inner FS, items []VerifyItem) []VerifyResult {
	if bv, ok := inner.(BatchVerifier); ok {
		return bv.VerifyMany(ctx, items)
	}
	return nil
}

// RapidRefreshVia 转发秒传刷新；底层未实现 ⇒ `false, ErrUnsupported`。
func RapidRefreshVia(ctx context.Context, inner FS, item VerifyItem) (bool, error) {
	if rr, ok := inner.(RapidRefresher); ok {
		return rr.RapidRefresh(ctx, item)
	}
	return false, fmt.Errorf("底层未实现 RapidRefresh: %w", ErrUnsupported)
}

// TraceVia 转发存储审查（单路径）；底层未实现 ⇒ `nil, ErrUnsupported`。
func TraceVia(ctx context.Context, inner FS, rel string, mode InspectMode) (*PathTrace, error) {
	if in, ok := inner.(StorageInspector); ok {
		return in.Trace(ctx, rel, mode)
	}
	return nil, ErrUnsupported
}

// ExplainVia 转发存储审查（逻辑→物理解释）；底层未实现 ⇒ `nil, ErrUnsupported`。
func ExplainVia(ctx context.Context, inner FS, realRel string, mode InspectMode) (*RealExplanation, error) {
	if in, ok := inner.(StorageInspector); ok {
		return in.Explain(ctx, realRel, mode)
	}
	return nil, ErrUnsupported
}

// TraceTreeVia 转发存储审查（递归树）；底层未实现 ⇒ `nil, ErrUnsupported`。
func TraceTreeVia(ctx context.Context, inner FS, rel string, depth int, mode InspectMode) (*PathTrace, error) {
	if tr, ok := inner.(TreeInspector); ok {
		return tr.TraceTree(ctx, rel, depth, mode)
	}
	return nil, ErrUnsupported
}

// CleanupStaleDirMetaVia 转发目录 meta 陈旧清理；底层未实现 ⇒ `0, ErrUnsupported`。
func CleanupStaleDirMetaVia(ctx context.Context, inner FS, container string) (int, error) {
	if c, ok := inner.(DirMetaCleaner); ok {
		return c.CleanupStaleDirMeta(ctx, container)
	}
	return 0, ErrUnsupported
}

// InvalidateCachedObjectVia 转发缓存条目失效；底层未实现 ⇒ **nil（no-op）**。
//
// no-op 而非报错：没有缓存层就没有可失效的条目，卷层调用它属于「顺手通知」，
// 不该因此让读取路径失败。
func InvalidateCachedObjectVia(ctx context.Context, inner FS, rel string) error {
	if ci, ok := inner.(CacheInvalidator); ok {
		return ci.InvalidateCachedObject(ctx, rel)
	}
	return nil
}

// LookupByChecksumVia 转发「按内容反查路径」；底层未实现 ⇒ **nil**（= 不支持反查）。
func LookupByChecksumVia(inner FS, checksum string) []string {
	if cl, ok := inner.(ContentLocator); ok {
		return cl.LookupByChecksum(checksum)
	}
	return nil
}

// OrphanChunksVia 转发孤儿块审计；底层未实现 ⇒ `零报告, ErrUnsupported`。
func OrphanChunksVia(ctx context.Context, inner FS) (OrphanReport, error) {
	if a, ok := inner.(OrphanAuditor); ok {
		return a.OrphanChunks(ctx)
	}
	return OrphanReport{}, fmt.Errorf("底层未实现孤儿审计: %w", ErrUnsupported)
}

// AuditMetaVia 转发元数据只读审计；底层未实现 ⇒ `零报告, ErrUnsupported`。
func AuditMetaVia(ctx context.Context, inner FS) (MetaAuditReport, error) {
	if a, ok := inner.(MetaAuditor); ok {
		return a.AuditMeta(ctx)
	}
	return MetaAuditReport{}, fmt.Errorf("底层未实现元数据审计: %w", ErrUnsupported)
}

// IsUnsupported 报告错误是否表示「底层未实现该可选能力」。
//
// 供调用方区分「不支持」与「执行失败」（两者都可能是错误返回值，处置完全不同）。
func IsUnsupported(err error) bool { return errors.Is(err, ErrUnsupported) }
