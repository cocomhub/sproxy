// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package shardseal

// reencrypt_block.go：**单块重加密**（只修复缺失分块，2026-12-04）。
//
// 为什么需要：某卷若干文件各缺 1 个数据分块。修复必须"只重新下载/上传问题块"——
// 全量重传 1.6 GB 才能补 144 MB 是不可接受的。收敛档（AlgoV2GCM）下整条派生链是确定性的：
//
//	CID   = SHA-256(整文件明文)          —— 已存于 meta.Original.SHA256
//	ss    = convSealSource{secret, CID}  —— 确定性随机源
//	salt  = ss.Bytes("file-salt")        —— 已存于 meta.Salt（base64）
//	key   = DeriveKey(secret, salt, v)
//	chunk = encryptBlocklets(ss, key, salt, blocklets, plain, v, blockIdx)
//	name  = ChunkNameConv(chunk, GroupSig(secret, CID))
//
// 因此只要拿到**该块明文**（源文件的对应区间）与 meta 里的 CID/Salt/blocklet 计划，
// 就能重算出**逐字节相同**的密文与同名 blob ⇒ 只上传这一块即可修复，meta 无需改动。
//
// 限制（fail-closed，不猜）：**仅收敛档可复现**；v1（crypto/rand）无法复现同一密文 ⇒
// 返回 ErrUnsupported，调用方必须整文件重传。

import (
	"errors"
	"fmt"
)

// ErrUnsupported 表示该算法版本不支持「单块重加密」（v1 随机档）。
var ErrReencryptUnsupported = errors.New("shardseal: 单块重加密仅支持收敛档（AlgoV2GCM）")

// ReencryptBlock 用与整文件加密**完全相同**的派生重新加密单个分块，返回 (blobName, blob)。
//
// 参数：
//   - secret：卷密钥；
//   - algoVer：该文件 meta 记录的算法版本（v1 ⇒ 返回 ErrReencryptUnsupported）；
//   - fileSHA256：整文件明文的 SHA-256 原始字节（CID；= meta.Original.SHA256 的 hex 解码）；
//   - salt：该文件 meta 记录的 salt（base64 解码后的原始字节）；
//   - blockIdx：分块序号（meta.Chunks[i].Index）；
//   - plain：该块的**明文**（长度必须等于该块的原始大小）；
//   - blocklets：该块的 blocklet 计划（由 meta.Chunks[i].Blocklets 还原）。
//
// 结果可用调用方手里的 `meta.Chunks[i].EncSHA256/EncMD5` 做**逐字节校验**；不一致说明
// 派生假设不成立（例如算法/文件被改），调用方必须放弃写入（fail-closed）。
func ReencryptBlock(secret []byte, algoVer AlgoVersion, fileSHA256, salt []byte, blockIdx int64, plain []byte, blocklets []Blocklet) (string, []byte, error) {
	if len(secret) == 0 || len(fileSHA256) != 32 || len(salt) == 0 {
		return "", nil, fmt.Errorf("shardseal: 单块重加密参数不完整（secret/cid/salt）")
	}
	ss, conv := sealSourceFor(algoVer, secret, fileSHA256)
	if !conv {
		return "", nil, ErrReencryptUnsupported
	}
	key, kerr := DeriveKey(secret, salt, algoVer)
	if kerr != nil {
		return "", nil, fmt.Errorf("shardseal: 单块重加密派生 key 失败: %w", kerr)
	}
	blob, _, eerr := encryptBlocklets(ss, key, salt, blocklets, plain, algoVer, blockIdx)
	if eerr != nil {
		return "", nil, fmt.Errorf("shardseal: 单块重加密失败: %w", eerr)
	}
	name, nerr := ChunkNameConv(blob, GroupSig(secret, fileSHA256))
	if nerr != nil {
		return "", nil, fmt.Errorf("shardseal: 单块重加密命名失败: %w", nerr)
	}
	return name, blob, nil
}
