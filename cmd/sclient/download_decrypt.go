// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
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

// apply 对落盘文件解密（未启用 ⇒ no-op）。
//
// 前置探测（2026-12-11 易用性）：目标不是 E2EE 密文（无 `SPROXY-CIPHER-` 头）时给出
// **可诊断**错误，而不是底层解密失败（用户会以为是密钥错/文件损坏）。
// 典型场景：重复 `--decrypt`（已解密）、或该文件本来就不是 `--encrypt` 上传的。
func (d downloadDecryptor) apply(path string) error {
	if !d.enabled {
		return nil
	}
	if err := requireCipherFile(path); err != nil {
		return err
	}
	if err := decryptFileInPlace(path, d.key); err != nil {
		return fmt.Errorf("解密 %s: %w", path, err)
	}
	return nil
}

// cipherMagic 是 E2EE 密文头（与 cmd/sclient/internal/e2ee 一致）。
const cipherMagic = "SPROXY-CIPHER-"

// requireCipherFile 校验目标是 E2EE 密文（读头部；宏与版本号一并容忍）。
func requireCipherFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("解密失败（无法打开 %s）: %w", path, err)
	}
	defer f.Close()
	buf := make([]byte, len(cipherMagic))
	n, rerr := io.ReadFull(f, buf)
	if rerr != nil || string(buf[:n]) != cipherMagic {
		return fmt.Errorf("无法解密 %s：目标不是 E2EE 密文（可能已解密，或该文件不是 `--encrypt` 上传的）；如需原样保留请去掉 --decrypt", path)
	}
	return nil
}
