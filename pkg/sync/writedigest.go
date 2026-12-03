// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// writedigest.go 提供「一次流过同时算 整文件 sha256 + 整对象 md5 + 逐块 md5」的摘要器
// （2026-12-03，用户要求「校验是 baidupcs 的 md5 一致性」）。
//
// 为什么需要三份摘要：
//   - **sha256**：本仓的整文件权威摘要（元数据、sidecar、`X-File-Checksum`）；
//   - **md5**：baidupcs 的远端 ETag 就是 md5 ⇒ 「远端 ETag == 期望 md5」是**小对象**
//     唯一可用的内容判据（只给 Size 会退化成只比大小）；
//   - **BlockMD5s**：大对象（≥ `BlockMD5Size`=4 MiB）的远端整文件 md5 **不可靠**
//     （百度分片上传语义）⇒ 必须以远端 `block_list`（按 4 MiB 的逐块 md5）对账。
//
// 成本：三者都在这**一次** `io.Writer` 写入里算（`io.MultiWriter`），不额外读一遍；
// md5 吞吐远高于网络/磁盘带宽 ⇒ 实测可忽略。

import (
	"crypto/md5" //nolint:gosec // 非安全用途：与远端 ETag（md5）对账
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
)

// WriteDigest 在写入过程中累积整文件 sha256、整对象 md5 与逐块（`BlockMD5Size`）md5。
type WriteDigest struct {
	sha hash.Hash
	md5 hash.Hash
	blk hash.Hash
	w   io.Writer

	blockLen int
	blocks   []string
	size     int64
}

// NewWriteDigest 构造摘要器。
func NewWriteDigest() *WriteDigest {
	//nolint:gosec // G401：md5 仅用于与远端 ETag(md5) 对账（baidupcs 语义），非安全用途
	d := &WriteDigest{sha: sha256.New(), md5: md5.New(), blk: md5.New()}
	d.w = io.MultiWriter(d.sha, d.md5, d.BlockWriter())
	return d
}

// Writer 返回应交给写入路径的 `io.Writer`（`io.MultiWriter(目标, d.Writer())`）。
func (d *WriteDigest) Writer() io.Writer { return d.w }

// BlockWriter 返回只喂「逐块 md5」的 writer（供 `io.MultiWriter` 组合）。
func (d *WriteDigest) BlockWriter() io.Writer { return blockWriter{d} }

// blockWriter 是逐块 md5 的写入适配：满 `BlockMD5Size` 即封一块并复位。
type blockWriter struct{ d *WriteDigest }

func (b blockWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		room := BlockMD5Size - b.d.blockLen
		n := min(len(p), room)
		if _, err := b.d.blk.Write(p[:n]); err != nil {
			return written, err
		}
		b.d.blockLen += n
		b.d.size += int64(n)
		written += n
		p = p[n:]
		if b.d.blockLen == BlockMD5Size {
			b.d.flushBlock()
		}
	}
	return written, nil
}

// flushBlock 封存当前块并复位。
func (d *WriteDigest) flushBlock() {
	if d.blockLen == 0 {
		return
	}
	d.blocks = append(d.blocks, hex.EncodeToString(d.blk.Sum(nil)))
	d.blk.Reset()
	d.blockLen = 0
}

// Result 返回 (sha256 hex, md5 hex, 逐块 md5 列表, 总字节数)。
//
// 逐块列表在调用时封尾（末块不足 4 MiB 也计入）。**重复调用安全**（封尾幂等）。
func (d *WriteDigest) Result() (sha256Hex, md5Hex string, blocks []string, size int64) {
	d.flushBlock()
	return hex.EncodeToString(d.sha.Sum(nil)),
		hex.EncodeToString(d.md5.Sum(nil)),
		append([]string(nil), d.blocks...),
		d.size
}
