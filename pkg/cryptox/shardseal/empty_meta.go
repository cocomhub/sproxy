// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package shardseal

import (
	"crypto/sha256"
	"fmt"
)

// NewEmptyMeta 构造零字节文件的合法 Meta（仅 meta 落盘，无数据分块/blocklet）。
//
// 设计（2026-12-19）：普通文件系统应支持 0 字节文件；加密卷不再要求「至少一个分块」，
// 而是使用合法 Meta（Original.Size=0、Chunks 为空、Original.SHA256=SHA-256(empty)），
// 只加密上传 meta blob。调用方负责补齐 MTime/CTime/BaseVersion/Extra 等可变字段。
func NewEmptyMeta(secret []byte, origName string, policy BlockPolicy, v AlgoVersion) (*Meta, error) {
	if _, ok := AlgoByVersion(v); !ok {
		return nil, fmt.Errorf("%w: 版本 %d", ErrUnknownAlgorithm, v)
	}
	emptySum := sha256.Sum256(nil)
	ss, _ := sealSourceFor(v, secret, emptySum[:])
	salt, err := fileSalt(ss)
	if err != nil {
		return nil, err
	}
	m := &Meta{
		Version:     metaVersion,
		Algorithm:   algorithmName(v),
		AlgoVersion: v,
		KDF:         "scrypt",
		Salt:        toBase64(salt),
		Original: OriginalInfo{
			Name:      origName,
			Size:      0,
			SHA256:    Hash256(nil),
			MediaType: mediaType(origName),
		},
		Block: policy,
	}
	if err := validateMeta(m); err != nil {
		return nil, err
	}
	return m, nil
}
