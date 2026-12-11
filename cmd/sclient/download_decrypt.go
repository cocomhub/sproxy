// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
)

// download_decrypt.go：`download --decrypt` 的**唯一实现**（所有下载路径共用）。
//
// 为什么收敛（2026-12-11）：此前只有 `runPlainDownload` 处理 `--decrypt`，
// `--chunked` 与并发路径（`-r` / `--manifest`）**静默忽略**该 flag ⇒ 用户拿到密文却以为已解密
// （数据正确性问题）。
type downloadDecryptor struct {
	enabled bool
	key     []byte
}

// newDownloadDecryptor 解析 `--decrypt` / `--e2ee-key`。
//
// **fail-fast**：`--decrypt` 但 key 非法 ⇒ 立即报错（而不是等整批下载完才失败）。
func newDownloadDecryptor(decrypt bool, keyHex string) (downloadDecryptor, error) {
	if !decrypt {
		return downloadDecryptor{}, nil
	}
	key, err := e2eeKeyFromHex(keyHex)
	if err != nil {
		return downloadDecryptor{}, err
	}
	return downloadDecryptor{enabled: true, key: key}, nil
}

// apply 对落盘文件解密（未启用 ⇒ no-op；文件不存在 ⇒ 报错，不静默成功）。
func (d downloadDecryptor) apply(path string) error {
	if !d.enabled {
		return nil
	}
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("解密失败（文件不存在 %s）: %w", path, err)
	}
	if err := decryptFileInPlace(path, d.key); err != nil {
		return fmt.Errorf("解密 %s: %w", path, err)
	}
	return nil
}
