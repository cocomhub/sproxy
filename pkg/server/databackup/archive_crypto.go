// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"bufio"
	"bytes"
	"fmt"
	"io"

	"github.com/cocomhub/sproxy/pkg/cipherstream"
)

// ArchiveEncryptedMagic 是加密归档外层流格式的域分隔魔数（内层仍为 sproxy-backup/v1 tar.gz）。
const ArchiveEncryptedMagic = "SPBK1\x00"

// NewArchiveEncryptWriter 返回加密归档写端（Close 必调以写出认证末块）。
func NewArchiveEncryptWriter(key []byte, w io.Writer) (io.WriteCloser, error) {
	return cipherstream.NewAEADWriter(key, w, cipherstream.AEADConfig{
		Magic: []byte(ArchiveEncryptedMagic), Label: "backup-cipher",
	})
}

// OpenArchiveReader 识别明文/加密归档并返回可读的 tar.gz 流。
// 加密归档必须提供 32B key；明文归档若传入 key 则拒绝（避免 flag 与格式错配）。
func OpenArchiveReader(r io.Reader, key []byte) (io.Reader, error) {
	br := bufio.NewReader(r)
	head, _ := br.Peek(len(ArchiveEncryptedMagic))
	if bytes.HasPrefix(head, []byte(ArchiveEncryptedMagic)) {
		if len(key) == 0 {
			return nil, fmt.Errorf("databackup: 归档已加密，需要 --encrypt-key-file（或等价 32B key）")
		}
		return cipherstream.NewAEADReader(key, br, cipherstream.AEADConfig{
			Magic: []byte(ArchiveEncryptedMagic), Label: "backup-cipher",
		})
	}
	if len(key) > 0 {
		return nil, fmt.Errorf("databackup: 已提供加密密钥但归档不是加密格式")
	}
	return br, nil
}
