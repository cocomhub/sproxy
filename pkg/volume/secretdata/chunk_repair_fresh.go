// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair_fresh.go：**v1 随机档**的单块修复（2026-12-07，用户指出可由 meta 支撑）。
//
// 为什么 v1 也能修：`ChunkInfo` 记录了 `FileName/Offset/OrigSize/OrigSHA256/EncSize/EncSHA256/
// EncMD5/EncCRC32` 与每个 blocklet 的 `EncOffset/EncSize`，而解密所需的 nonce/gap 都在 blob 内。
// 因此**不需要逐字节复现**：重新加密（随机 nonce）→ 按新密文派生新名字 → 上传 → 把新名字与
// 摘要/定位**回写 meta**。旧 blob 本来就是缺失的，所以不存在「覆盖旧数据」的风险。
//
// 安全顺序（关键）：
//  1. 上传新 blob（新名字，不碰旧名字）；
//  2. **解密自校验**（用新 blob 逐 blocklet 解回明文，失败即中止并删新 blob）；
//  3. 原子换入新 meta（CAS 防并发覆盖）；meta 写失败 ⇒ 删新 blob（文件保持"缺块"而非"损坏"）。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// repairOneChunkFresh 重新加密 v1 分块并回写 meta（只用于非收敛档）。
func (s *SecretdataFS) repairOneChunkFresh(ctx context.Context, rel, container string, mtime int64,
	v shardseal.AlgoVersion, cid, salt []byte, ci shardseal.ChunkInfo, plain []byte,
	blocklets []shardseal.Blocklet) error {
	enc, rerr := shardseal.ReencryptChunk(s.mustSecret(), v, cid, salt, int64(ci.Index), plain, blocklets)
	if rerr != nil {
		return fmt.Errorf("secretdata: 修复分块 %d 重算失败（%s）: %w", ci.Index, rel, rerr)
	}
	name, nerr := shardseal.ChunkNameFor(enc.Blob, s.mustSecret(), cid, v)
	if nerr != nil {
		return fmt.Errorf("secretdata: 修复分块 %d 命名失败（%s）: %w", ci.Index, rel, nerr)
	}
	if verr := s.verifyFreshChunk(v, salt, plain, blocklets, enc); verr != nil {
		return fmt.Errorf("secretdata: 修复分块 %d 自校验失败（%s）: %w", ci.Index, rel, verr)
	}
	if werr := s.uploadBlob(ctx, path.Join(container, name), enc.Blob, s.blobMTime(mtime)); werr != nil {
		return fmt.Errorf("secretdata: 修复分块 %d 上传失败（%s）: %w", ci.Index, rel, werr)
	}
	if merr := s.replaceChunkInMeta(ctx, rel, ci.Index, name, enc); merr != nil {
		// meta 未更新 ⇒ 新 blob 无引用，删掉；文件仍是"缺块"（不会变成"损坏"）。
		s.deleteBlobOrReport(ctx, path.Join(container, name))
		return fmt.Errorf("secretdata: 修复分块 %d 回写 meta 失败（%s）: %w", ci.Index, rel, merr)
	}
	return nil
}

// verifyFreshChunk 用新 blob 逐 blocklet 解回明文（失败 ⇒ 绝不写 meta）。
func (s *SecretdataFS) verifyFreshChunk(v shardseal.AlgoVersion, salt, plain []byte,
	blocklets []shardseal.Blocklet, enc *shardseal.ReencryptedChunk) error {
	key, kerr := shardseal.DeriveKey(s.mustSecret(), salt, v)
	if kerr != nil {
		return fmt.Errorf("派生 key 失败: %w", kerr)
	}
	if len(enc.Blocklets) != len(blocklets) {
		return fmt.Errorf("blocklet 数量不符：got %d want %d", len(enc.Blocklets), len(blocklets))
	}
	if len(blocklets) == 0 {
		return errors.New("blocklet 计划为空")
	}
	blockOffset := blocklets[0].Offset
	var got bytes.Buffer
	for _, bi := range enc.Blocklets {
		seg := enc.Blob[bi.EncOffset : bi.EncOffset+bi.EncSize]
		part, derr := shardseal.DecryptBlockletSegmentStandalone(key, seg, bi, blockOffset)
		if derr != nil {
			return fmt.Errorf("解密新 blocklet 失败: %w", derr)
		}
		got.Write(part)
	}
	if !bytes.Equal(got.Bytes(), plain) {
		return fmt.Errorf("解回明文与源不一致（got %d want %d）", got.Len(), len(plain))
	}
	return nil
}

// replaceChunkInMeta 克隆 meta → 替换该分块的名字/摘要/定位 → 原子换入（CAS）。
//
// 与 `UpdateMetaExtra` 同一模式（上一代 meta blob 在提交成功后 best-effort 删除）：
// meta blob 名字会变，因此必须 `invalidateIndexSnapshot()`（否则重启后从旧快照读到旧 metaName）。
func (s *SecretdataFS) replaceChunkInMeta(ctx context.Context, rel string, idx int, newName string,
	enc *shardseal.ReencryptedChunk) error {
	key := rel
	s.mu.RLock()
	e, ok := s.index[key]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("secretdata: 回写 meta 失败（文件不存在）: %s", rel)
	}
	if merr := s.ensureEntryMeta(ctx, e); merr != nil {
		return fmt.Errorf("secretdata: 回写 meta 失败（元信息不可读）: %s: %w", rel, merr)
	}
	s.mu.RLock()
	m := e.meta
	s.mu.RUnlock()
	if m == nil {
		return fmt.Errorf("secretdata: 回写 meta 失败（元信息缺失）: %s", rel)
	}
	if idx < 0 || idx >= len(m.Chunks) {
		return fmt.Errorf("secretdata: 回写 meta 失败（分块序号越界 %d/%d）: %s", idx, len(m.Chunks), rel)
	}
	nm := cloneMeta(m)
	ci := nm.Chunks[idx]
	ci.FileName = newName
	ci.EncSize = enc.EncSize
	ci.EncSHA256 = enc.EncSHA256
	ci.EncMD5 = enc.EncMD5
	ci.EncCRC32 = enc.EncCRC32
	ci.Blocklets = enc.Blocklets
	ci.Windows = enc.Windows
	nm.Chunks[idx] = ci

	dirSeg, oldName, mt := e.dirSeg, e.metaName, e.mtime
	newMetaName, blob, cerr := s.encryptMetaBlob(nm)
	if cerr != nil {
		return fmt.Errorf("secretdata: 回写 meta 加密失败: %w", cerr)
	}
	if werr := s.uploadBlobStagedDeferred(ctx, rel, dirSeg, newMetaName, blob, s.blobMTime(mt)); werr != nil {
		s.deleteBlobOrReport(ctx, path.Join(dirSeg, newMetaName))
		return fmt.Errorf("secretdata: 回写 meta 上传失败: %w", werr)
	}
	s.mu.Lock()
	cur, ok := s.index[key]
	if !ok || cur.metaName != oldName || cur.meta != e.meta {
		s.mu.Unlock()
		s.deleteBlobOrReport(ctx, path.Join(dirSeg, newMetaName))
		return fmt.Errorf("%w: %s", ErrMetaUpdateConflict, rel)
	}
	next := *cur
	next.metaName = newMetaName
	next.meta = nm
	s.index[key] = &next
	s.mu.Unlock()
	s.invalidateIndexSnapshot()
	s.deleteBlobOrReport(context.Background(), path.Join(dirSeg, oldName))
	return nil
}
