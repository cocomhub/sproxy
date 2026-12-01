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
	dir := path.Dir(p)
	base := path.Base(p)
	candidates, tooMany := s.blobCandidates(dir)
	if tooMany {
		return syncpkg.BlobMapping{}, &syncpkg.BlobResolveError{Reason: "too_many_candidates"}
	}
	if len(candidates) == 0 {
		return syncpkg.BlobMapping{}, &syncpkg.BlobResolveError{Reason: "not_found"}
	}
	metaMissing := false
	for _, e := range candidates {
		mapping, found, err := s.resolveCandidateChunk(ctx, e, base)
		if err != nil {
			metaMissing = true
			continue
		}
		if found {
			return mapping, nil
		}
	}
	if metaMissing {
		return syncpkg.BlobMapping{}, &syncpkg.BlobResolveError{Reason: "meta_missing"}
	}
	return syncpkg.BlobMapping{}, &syncpkg.BlobResolveError{Reason: "not_found"}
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
