// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package shardseal

// reencrypt_chunk.go：**任意算法版本**的单块重新加密（2026-12-07）。
//
// 与 `ReencryptBlock`（要求逐字节复现，仅收敛档）的分工：
//   - 收敛档（AlgoV2GCM）用 `ReencryptBlock`：密文/名字/摘要都不变 ⇒ meta 无需改写，最省事；
//   - **v1 随机档**用本文件的 `ReencryptChunk`：nonce/gap 由 crypto/rand 生成 ⇒ 无法复现同一
//     密文，但 **blob 名与明文区间都记录在 meta 里**，且解密所需的 nonce/gap 都在 blob 内
//     ⇒ 重新加密后**沿用派生出的新名字**、把新的密文摘要与 blocklet 定位写回 meta 即可。
//
// 关键约束（必须由调用方保证）：写回 meta 时更新的字段是
// `Chunks[i].{FileName,EncSize,EncSHA256,EncMD5,EncCRC32,Blocklets,Windows}`；
// `Original`/`Salt`/`AlgoVersion`/`OrigSHA256` 一律不变（它们决定解密与校验）。

import (
	"crypto/md5" //nolint:gosec // 密文 md5 用于秒传/ETag 比对，非安全用途
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
)

// ErrReencryptChunkArgs 表示单块重新加密的参数不完整。
var ErrReencryptChunkArgs = errors.New("shardseal: 单块重新加密参数不完整（secret/cid/salt）")

// ChunkNameFor 按**写路径同一派生**给出分块 blob 名（收敛档 = 内容派生；v1 = 随机谱系派生）。
//
// 修复 v1 分块后名字必然变（密文变了），必须用本函数取新名并写回 meta，**不要**沿用旧名。
func ChunkNameFor(blob, secret, fileSHA256 []byte, algoVer AlgoVersion) (string, error) {
	if len(secret) == 0 || len(fileSHA256) != 32 {
		return "", ErrReencryptChunkArgs
	}
	if _, conv := sealSourceFor(algoVer, secret, fileSHA256); conv {
		return ChunkNameConv(blob, GroupSig(secret, fileSHA256))
	}
	encA, encB := Hash48Pair(blob, 0, 16)
	return ChunkName(encA, GroupSig(secret, fileSHA256), encB)
}

// ReencryptedChunk 是一次「重新加密单块」的产物（供调用方写 blob 并回写 meta）。
type ReencryptedChunk struct {
	Blob      []byte
	Blocklets []BlockletInfo
	Windows   []WindowInfo
	EncSize   int64
	EncSHA256 string
	EncMD5    string
	EncCRC32  string
}

// ReencryptChunk 用该文件自己的算法版本重新加密单个分块。
//
// 行为差异（对调用方是关键）：
//   - v2（收敛档）：结果与原始密文**逐字节相同**（可用于校验派生假设）；
//   - v1（随机档）：结果与原始密文不同 ⇒ 调用方必须**用返回的 Blob 与 Blocklets/Windows
//     改写 meta 的对应字段**（按新内容派生名字即可；不要沿用旧名，避免与旧 blob 墓碑冲突）。
func ReencryptChunk(secret []byte, algoVer AlgoVersion, fileSHA256, salt []byte, blockIdx int64,
	plain []byte, blocklets []Blocklet) (*ReencryptedChunk, error) {
	if len(secret) == 0 || len(fileSHA256) != 32 || len(salt) == 0 {
		return nil, ErrReencryptChunkArgs
	}
	ss, _ := sealSourceFor(algoVer, secret, fileSHA256)
	if ss == nil {
		return nil, fmt.Errorf("shardseal: 算法版本 %d 无随机源（未注册？）", algoVer)
	}
	key, kerr := DeriveKey(secret, salt, algoVer)
	if kerr != nil {
		return nil, fmt.Errorf("shardseal: 单块重新加密派生 key 失败: %w", kerr)
	}
	blob, entries, eerr := encryptBlocklets(ss, key, salt, blocklets, plain, algoVer, blockIdx)
	if eerr != nil {
		return nil, fmt.Errorf("shardseal: 单块重新加密失败: %w", eerr)
	}
	blockOffset := blockFirstUsed(blocklets)
	infos := blockletInfosOf(blocklets, entries, plain, blockOffset)
	win, werr := windowPlanFor(blob, infos)
	if werr != nil {
		return nil, fmt.Errorf("shardseal: 单块重新加密窗口规划失败: %w", werr)
	}
	sum := sha256.Sum256(blob)
	m := md5.Sum(blob) //nolint:gosec // 同上：密文 md5 仅用于秒传/ETag 比对
	return &ReencryptedChunk{
		Blob: blob, Blocklets: infos, Windows: win,
		EncSize:   int64(len(blob)),
		EncSHA256: hex.EncodeToString(sum[:]),
		EncMD5:    hex.EncodeToString(m[:]),
		EncCRC32:  HashCRC32IEEE(blob),
	}, nil
}
