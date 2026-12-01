// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import (
	"context"
	"errors"
)

// ErrBlobUnresolved 表示「物理 blob 无法映射回原始文件」（元数据缺失/候选超限/歧义）。
//
// 调用方（缓存运维面）据此把对应条目降级为 `unknown` 并给出原因，**不得**静默隐藏。
var ErrBlobUnresolved = errors.New("sync: 物理 blob 无法映射到原始文件")

// BlobResolveError 携带**固定类别**的原因（供 UI/审计展示，不含路径与原始错误文本）。
type BlobResolveError struct {
	// Reason ∈ {meta_missing, too_many_candidates, ambiguous, not_found}
	Reason string
}

func (e *BlobResolveError) Error() string {
	if e == nil || e.Reason == "" {
		return ErrBlobUnresolved.Error()
	}
	return ErrBlobUnresolved.Error() + ": " + e.Reason
}

// Unwrap 让 errors.Is(err, ErrBlobUnresolved) 成立。
func (e *BlobResolveError) Unwrap() error { return ErrBlobUnresolved }

// BlobRange 是「密文区间 ↔ 原始明文区间」的映射（纯算术，来自 blocklet 元数据）。
type BlobRange struct {
	EncOffset  int64 `json:"enc_offset"`  // blob 内密文起点
	EncSize    int64 `json:"enc_size"`    // 密文段长度
	OrigOffset int64 `json:"orig_offset"` // 原文件明文起点
	OrigSize   int64 `json:"orig_size"`   // 明文段长度
}

// BlobMapping 是物理 blob → 原始文件与区间的映射结果。
type BlobMapping struct {
	LogicalVolume string      `json:"logical_volume"` // wrapper 卷名（如 baidu）
	LogicalPath   string      `json:"logical_path"`   // 原始逻辑路径（用户可见）
	FileSize      int64       `json:"file_size"`
	ChunkIndex    int         `json:"chunk_index"`
	ChunkOffset   int64       `json:"chunk_offset"` // 该 chunk 在原文件中的起始偏移
	ChunkOrigSize int64       `json:"chunk_orig_size"`
	Ranges        []BlobRange `json:"ranges,omitempty"`
}

// BlobToLogicalResolver 是可选能力接口：把「物理（密文）blob 路径」映射回原始文件与区间。
//
// 实现者：**内容处理层**（如 secretdata wrapper）。它依赖密文↔明文布局（chunks/blocklets），
// 因此：
//   - **透明装饰器不得转发**（转发会让上层误以为物理卷具备该能力，且语义不成立）；
//   - 装配层在构造 wrapper 时把 resolver 按**目标物理卷**登记，供缓存运维面查询
//     （R24 排除表已登记理由）。
type BlobToLogicalResolver interface {
	// ResolveBlob 解析 physicalPath（目标卷内相对路径，如 `s/ab/cd/<chunkFileName>`）。
	//
	// 未命中/元数据缺失/候选超限 ⇒ 返回 `*BlobResolveError`（errors.Is ErrBlobUnresolved）。
	ResolveBlob(ctx context.Context, physicalPath string) (BlobMapping, error)
}

// AssertBlobToLogical 断言 FS 实现 BlobToLogicalResolver；未实现返回 nil。
func AssertBlobToLogical(fs FS) BlobToLogicalResolver {
	if r, ok := fs.(BlobToLogicalResolver); ok {
		return r
	}
	return nil
}
