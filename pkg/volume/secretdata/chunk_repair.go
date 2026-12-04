// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair.go：「只修复缺失分块」（2026-12-04）。
//
// 场景：某文件某个**数据分块 blob** 在远端丢失（读取到该区间会失败），其余分块完好。
// 全量重传要传整个文件（GB 级），而修复其实只需要**该块的明文**：
//
//	读该块区间明文（本地源 / 远端 range）
//	→ 校验 meta.Chunks[i].OrigSHA256（防取错字节）
//	→ shardseal.ReencryptBlock（收敛档派生 → 同名同字节密文）
//	→ 校验 EncSHA256 / EncMD5（防派生假设漂移）
//	→ 上传同名 blob（其余分块零传输）
//
// 安全性（逐条有测试）：
//   - **仅收敛档**（AlgoV2GCM）：v1 随机档无法复现同一密文 ⇒ 返回 ErrReencryptUnsupported；
//   - 明文摘要不符 / 重算密文与 meta 摘要不符 ⇒ **拒绝写入**（fail-closed，绝不写错块）；
//   - 只写「缺失的那几个块」，不触碰既有分块与 meta；
//   - 完成后**再列一次**容器复核，返回仍未修复的块（真丢/上传失败可见）。

import (
	"context"
	"crypto/md5" //nolint:gosec // 密文 md5 与远端 ETag 同算法（非安全用途），与 upload_interleave 既有用法一致
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// RepairMissingChunks 只修复缺失的数据分块。
//
// readPlain 由调用方提供（本地源按区间读，或远端 range 下载）：offset/size 为该块在
// **原始文件**中的位置。返回 (已修复的分块序号, 复核后仍缺失的序号, error)。
func (s *SecretdataFS) RepairMissingChunks(ctx context.Context, rel string,
	readPlain func(offset, size int64) ([]byte, error)) (repaired, stillMissing []int, err error) {
	rel = strings.TrimPrefix(rel, "/")
	m, container, mtime, cid, salt, merr := s.repairContext(ctx, rel)
	if merr != nil {
		return nil, nil, merr
	}
	missing, merr := s.missingChunkIdx(ctx, container, m)
	if merr != nil {
		return nil, nil, merr
	}
	if len(missing) == 0 {
		return nil, nil, nil
	}
	for _, idx := range missing {
		if err := ctx.Err(); err != nil {
			return repaired, nil, err
		}
		ci := m.Chunks[idx]
		if rerr := s.repairOneChunk(ctx, rel, container, mtime, m.AlgoVersion, cid, salt, ci, readPlain); rerr != nil {
			return repaired, nil, rerr
		}
		repaired = append(repaired, ci.Index)
	}
	// 复核：再列一次容器，返回仍缺失（上传静默失败/远端可见性异常都可见）。
	remaining, rerr := s.missingChunkIdx(ctx, container, m)
	if rerr != nil {
		return repaired, nil, rerr
	}
	for _, i := range remaining {
		stillMissing = append(stillMissing, m.Chunks[i].Index)
	}
	return repaired, stillMissing, nil
}

// repairContext 取出修复所需的全部上下文（元信息/容器/CID/salt），并做可行性校验。
//
// 拆出以控认知复杂度（RepairMissingChunks ≤15）：这里是「能不能修」的全部判据。
func (s *SecretdataFS) repairContext(ctx context.Context, rel string) (*shardseal.Meta, string, int64, []byte, []byte, error) {
	s.mu.RLock()
	e, ok := s.index[rel]
	s.mu.RUnlock()
	if !ok {
		return nil, "", 0, nil, nil, fmt.Errorf("secretdata: 修复分块失败（文件不在索引）: %s: %w", rel, fs.ErrNotExist)
	}
	if merr := s.ensureEntryMeta(ctx, e); merr != nil {
		return nil, "", 0, nil, nil, fmt.Errorf("secretdata: 修复分块失败（元信息不可读）: %s: %w", rel, merr)
	}
	s.mu.RLock()
	m, container, mtime := e.meta, e.dirSeg, e.mtime
	s.mu.RUnlock()
	if m == nil || len(m.Chunks) == 0 {
		return nil, "", 0, nil, nil, fmt.Errorf("secretdata: 修复分块失败（meta 无分块信息）: %s", rel)
	}
	if !s.convergent {
		return nil, "", 0, nil, nil, fmt.Errorf("secretdata: 修复分块失败（%s）: %w", rel, shardseal.ErrReencryptUnsupported)
	}
	cid, derr := hex.DecodeString(m.Original.SHA256)
	if derr != nil || len(cid) != 32 {
		return nil, "", 0, nil, nil, fmt.Errorf("secretdata: 修复分块失败（meta CID 非法）: %s", rel)
	}
	salt, serr := base64.StdEncoding.DecodeString(m.Salt)
	if serr != nil || len(salt) == 0 {
		return nil, "", 0, nil, nil, fmt.Errorf("secretdata: 修复分块失败（meta salt 非法）: %s", rel)
	}
	return m, container, mtime, cid, salt, nil
}

// missingChunkIdx 一次列举容器，返回缺失分块的**下标**（meta.Chunks 索引）。
func (s *SecretdataFS) missingChunkIdx(ctx context.Context, container string, m *shardseal.Meta) ([]int, error) {
	entries, err := s.listInner(ctx, container)
	if err != nil {
		return nil, fmt.Errorf("secretdata: 修复分块失败（列容器 %s）: %w", container, err)
	}
	have := make(map[string]struct{}, len(entries))
	for _, en := range entries {
		if !en.IsDir {
			have[en.Name] = struct{}{}
		}
	}
	var missing []int
	for i, ci := range m.Chunks {
		if ci.FileName == "" {
			continue
		}
		if _, ok := have[ci.FileName]; !ok {
			missing = append(missing, i)
		}
	}
	return missing, nil
}

// repairOneChunk 读明文 → 双摘要校验 → 重算密文 → 校验 → 上传同名 blob。
func (s *SecretdataFS) repairOneChunk(ctx context.Context, rel, container string, mtime int64,
	v shardseal.AlgoVersion, cid, salt []byte, ci shardseal.ChunkInfo,
	readPlain func(offset, size int64) ([]byte, error)) error {
	plain, rerr := readPlain(ci.Offset, ci.OrigSize)
	if rerr != nil {
		return fmt.Errorf("secretdata: 修复分块 %d 读取明文失败（%s）: %w", ci.Index, rel, rerr)
	}
	if int64(len(plain)) != ci.OrigSize {
		return fmt.Errorf("secretdata: 修复分块 %d 明文长度不符（%s）：got %d want %d",
			ci.Index, rel, len(plain), ci.OrigSize)
	}
	if ci.OrigSHA256 != "" {
		sum := sha256.Sum256(plain)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), ci.OrigSHA256) {
			return fmt.Errorf("secretdata: 修复分块 %d 明文摘要不符（%s）：源内容不是该文件的这一块",
				ci.Index, rel)
		}
	}
	blocklets := make([]shardseal.Blocklet, 0, len(ci.Blocklets))
	for _, b := range ci.Blocklets {
		blocklets = append(blocklets, shardseal.Blocklet{Offset: b.Offset, Size: b.Size})
	}
	name, blob, nerr := shardseal.ReencryptBlock(s.mustSecret(), v, cid, salt, int64(ci.Index), plain, blocklets)
	if nerr != nil {
		return fmt.Errorf("secretdata: 修复分块 %d 重算失败（%s）: %w", ci.Index, rel, nerr)
	}
	if ci.FileName != "" && name != ci.FileName {
		return fmt.Errorf("secretdata: 修复分块 %d 重算名字不一致（%s）：got %s want %s（派生假设不成立，拒绝写入）",
			ci.Index, rel, name, ci.FileName)
	}
	if verr := verifyChunkDigests(ci, blob); verr != nil {
		return fmt.Errorf("secretdata: 修复分块 %d 校验失败（%s）: %w", ci.Index, rel, verr)
	}
	if werr := s.uploadBlob(ctx, path.Join(container, name), blob, s.blobMTime(mtime)); werr != nil {
		return fmt.Errorf("secretdata: 修复分块 %d 上传失败（%s）: %w", ci.Index, rel, werr)
	}
	return nil
}

// verifyChunkDigests 用 meta 里记录的密文摘要校验重算结果（不一致 ⇒ 拒绝写入）。
func verifyChunkDigests(ci shardseal.ChunkInfo, blob []byte) error {
	if ci.EncSize > 0 && int64(len(blob)) != ci.EncSize {
		return fmt.Errorf("密文长度不符：got %d want %d", len(blob), ci.EncSize)
	}
	if ci.EncSHA256 != "" {
		sum := sha256.Sum256(blob)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), ci.EncSHA256) {
			return fmt.Errorf("密文 sha256 不符（got %s）", hex.EncodeToString(sum[:]))
		}
	}
	if ci.EncMD5 != "" {
		sum := md5.Sum(blob) //nolint:gosec // 同上：ETag 比对，非安全用途
		if !strings.EqualFold(hex.EncodeToString(sum[:]), ci.EncMD5) {
			return fmt.Errorf("密文 md5 不符（got %s）", hex.EncodeToString(sum[:]))
		}
	}
	return nil
}

// mustSecret 返回卷密钥（NewFS 已校验非空）。
func (s *SecretdataFS) mustSecret() []byte { return s.secret }
