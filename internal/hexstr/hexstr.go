// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package hexstr 收敛**十六进制字符串校验**（唯一实现）。
//
// 为什么需要（2026-12-08 收敛）：仓里至少有 6 份「逐字符判 hex」的实现，且**大小写口径不同**：
//   - `pkg/files.IsSHA256Hex`、`pkg/volume/ext/baidupcs#isHex32Str`、`pkg/tunnel/hub#isHexSuffix`：
//     大小写都接受；
//   - `pkg/volume/secrets#isSecretHex`、`cmd/sclient#isSecretHexLocal`、分块上传临时名：
//     只接受**小写**（密文/摘要的线上形态）。
//
// 口径不一致本身不是 bug，但**每处自己写一遍循环**才是：放宽一处就会让「大写 hex 秘密值」
// 在某条链路被接受、在另一条被拒绝。
package hexstr

// IsLowerHexN 报告 s 是否为**恰好 n 个字符**的小写十六进制字符串。
//
// 只接受 `0-9a-f`（大写一律 false）——密文/摘要的线上形态约定为小写。
func IsLowerHexN(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// IsHexN 报告 s 是否为**恰好 n 个字符**的十六进制字符串（大小写均接受）。
//
// 用于「校验外部输入形态」的场景（sha256 摘要、块 md5、节点 id 后缀等）。
func IsHexN(s string, n int) bool {
	if len(s) != n {
		return false
	}
	return isHexBytes(s)
}

// IsHexRange 报告 s 是否为 `[minLen, maxLen]` 长度区间内的十六进制字符串（大小写均接受）。
//
// 用于「长度只是上界约束」的场景（如路由表里 8..64 位的节点 id 后缀）。
func IsHexRange(s string, minLen, maxLen int) bool {
	if len(s) < minLen || len(s) > maxLen {
		return false
	}
	return isHexBytes(s)
}

// IsHexByte 报告单个字节是否为十六进制字符（大小写均接受）。
func IsHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// isHexBytes 是 IsHexN / IsHexRange 的共同实现。
func isHexBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		if !IsHexByte(s[i]) {
			return false
		}
	}
	return true
}
