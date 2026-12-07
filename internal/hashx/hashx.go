// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package hashx 承载**文件/流的内容摘要**（唯一实现）。
//
// 为什么需要（2026-12-05 收敛）：`fileSHA256(path)` 这段「打开 → io.Copy 到 sha256 → hex」
// 此前在 `cmd/sclient`、`pkg/migrate`、`pkg/volume/ext/pikpak` **各写一份**（三份逐字相同），
// 且都以不同名字存在（`fileSHA256` / `sha256File`）。
//
// 定位：零依赖纯函数（仅标准库）⇒ 主仓与各子 module 都可导入（路径前缀同一 repo）。
package hashx

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// SHA256File 计算磁盘文件的 SHA-256（小写 hex）。
//
// 语义：打开失败/读失败**上抛**（不返回半份摘要）；读取采用 io.Copy 流式（内存恒定，
// 与文件大小无关）。
func SHA256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }() // 只读句柄：Close 失败不影响已算出的摘要
	return SHA256Reader(f)
}

// SHA256Reader 计算流内容的 SHA-256（小写 hex）。
func SHA256Reader(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
