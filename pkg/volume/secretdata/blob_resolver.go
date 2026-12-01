// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// blobResolveMaxCandidates 是单次解析允许加载 meta 的候选文件数上限。
//
// 为什么需要上限：同一容器目录可能容纳上百个文件，逐个加载 meta（大文件 meta 可达数十 MB）
// 会把一次运维查询变成内存尖峰。超限 ⇒ 返回 `too_many_candidates`，由 UI 标注（不猜测）。
const blobResolveMaxCandidates = 64

// ResolveBlob 实现 syncpkg.BlobToLogicalResolver（设计 §4.2）。
//
// 解析步骤：按 blob 的容器前缀（`path.Dir`）在索引里找候选文件 → 惰性加载候选 meta
// （复用 L1b metaCache + metaLoadGate）→ 用 `Chunks[].FileName` 命中目标 chunk →
// 由 `Blocklets[].{EncOffset,EncSize,Offset,Size}` 生成密文↔明文区间表（纯算术，无需解密）。
func (s *SecretdataFS) ResolveBlob(ctx context.Context, physicalPath string) (syncpkg.BlobMapping, error) {
	p := strings.Trim(strings.TrimPrefix(physicalPath, "/"), "/")
	if p == "" || p == "." {
		return syncpkg.BlobMapping{}, &syncpkg.BlobResolveError{Reason: "not_found"}
	}
	mapping, reason := s.resolveBlobUpward(ctx, p, path.Base(p))
	if reason != "" {
		return syncpkg.BlobMapping{}, &syncpkg.BlobResolveError{Reason: reason}
	}
	return mapping, nil
}

// resolveBlobUpward 自底向上逐级尝试容器前缀；返回 (映射, 失败原因)。
//
// 容器的物理路径是多级嵌套（`pEvN…/W17W…/ttHM…/…`，每级一个隐藏目录），chunk 落在
// **最内层容器**里。只按 `path.Dir(blob)` 精确匹配会让深层容器全部 unmatched（生产实测：
// 6 条里 5 条 not_found）。命中即停；任一级候选过多/元数据缺失只记录，继续尝试更外层。
//
// 原因优先级：候选超限 > 元数据缺失 > 未找到（前者更能指导排查：加前缀/清理容器）。
func (s *SecretdataFS) resolveBlobUpward(ctx context.Context, p, base string) (syncpkg.BlobMapping, string) {
	var metaMissing, tooManySeen bool
	for dir := path.Dir(p); dir != "" && dir != "."; dir = path.Dir(dir) {
		mapping, dirTooMany, dirMetaMissing, found := s.tryCandidatesAt(ctx, dir, base)
		if found {
			return mapping, ""
		}
		tooManySeen = tooManySeen || dirTooMany
		metaMissing = metaMissing || dirMetaMissing
	}
	switch {
	case tooManySeen:
		return syncpkg.BlobMapping{}, "too_many_candidates"
	case metaMissing:
		return syncpkg.BlobMapping{}, "meta_missing"
	default:
		return syncpkg.BlobMapping{}, "not_found"
	}
}

// tryCandidatesAt 在单个容器前缀层尝试解析（返回 tooMany/metaMissing 供上层聚合原因）。
func (s *SecretdataFS) tryCandidatesAt(ctx context.Context, dir, base string) (mapping syncpkg.BlobMapping, tooMany, metaMissing, found bool) {
	candidates, tooMany := s.blobCandidates(dir)
	if tooMany {
		return syncpkg.BlobMapping{}, true, false, false
	}
	for _, e := range candidates {
		m, hit, err := s.resolveCandidateChunk(ctx, e, base)
		if err != nil {
			metaMissing = true
			continue
		}
		if hit {
			return m, false, false, true
		}
	}
	return syncpkg.BlobMapping{}, false, metaMissing, false
}

// resolveCandidateChunk 在单个候选文件里查找目标 chunk；返回 (映射, 是否命中, meta 加载错误)。
func (s *SecretdataFS) resolveCandidateChunk(ctx context.Context, e *metaEntry, blobName string) (syncpkg.BlobMapping, bool, error) {
	if err := s.ensureEntryMeta(ctx, e); err != nil {
		return syncpkg.BlobMapping{}, false, err
	}
	m, rel, size, ok := s.entryMetaSnapshot(e)
	if !ok || m == nil {
		return syncpkg.BlobMapping{}, false, errors.New("meta missing")
	}
	for i := range m.Chunks {
		ci := &m.Chunks[i]
		if ci.FileName != blobName {
			continue
		}
		return syncpkg.BlobMapping{
			LogicalVolume: s.opts.VolumeName,
			LogicalPath:   rel,
			FileSize:      size,
			ChunkIndex:    ci.Index,
			ChunkOffset:   ci.Offset,
			ChunkOrigSize: ci.OrigSize,
			Ranges:        blobRanges(ci.Blocklets),
		}, true, nil
	}
	return syncpkg.BlobMapping{}, false, nil
}

// blobCandidates 返回容器前缀匹配的候选条目（复制指针切片，避免持锁调用 ensureEntryMeta）。
//
// 同一 dataSeg 可能被多个文件共享（同目录容器）⇒ 必须逐个用 Chunks[].FileName 判定；
// 候选数超上限直接返回 tooMany（不加载任何 meta）。
func (s *SecretdataFS) blobCandidates(dir string) ([]*metaEntry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*metaEntry, 0, 8)
	for _, e := range s.index {
		if s.dataSeg(e) != dir {
			continue
		}
		out = append(out, e)
		if len(out) > blobResolveMaxCandidates {
			return nil, true
		}
	}
	return out, false
}

// entryMetaSnapshot 读取条目的 meta/rel/size（短持锁，避免与写路径竞态）。
func (s *SecretdataFS) entryMetaSnapshot(e *metaEntry) (*shardseal.Meta, string, int64, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if e == nil || e.meta == nil {
		return nil, "", 0, false
	}
	return e.meta, e.rel, e.size, true
}

// blobRanges 把 blocklet 列表投影为密文↔明文区间（跳过 padding/未使用段）。
func blobRanges(blocklets []shardseal.BlockletInfo) []syncpkg.BlobRange {
	out := make([]syncpkg.BlobRange, 0, len(blocklets))
	for i := range blocklets {
		bl := &blocklets[i]
		if !bl.Used || bl.EncSize <= 0 || bl.Size <= 0 {
			continue
		}
		out = append(out, syncpkg.BlobRange{
			EncOffset:  bl.EncOffset,
			EncSize:    bl.EncSize,
			OrigOffset: bl.Offset,
			OrigSize:   bl.Size,
		})
	}
	return out
}
