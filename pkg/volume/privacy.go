// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume

// TypePrivate 判定「卷内容是否私有（必须服务端读取/转发）」——按**卷类型 + 直链声明**。
//
// 唯一实现：装配根（`volumePrivate` 的字段级投影）与缓存域（决定条目能否进共享缓存）
// 共用同一判据；此前两处各写一份，任一处改动都会让「缓存私密性」与「下载转发」
// 得出相反结论（安全方向相反）。
//
//   - `secretdata`（密文卷）恒 true：内容在存储层是密文，必须服务端解密后输出；
//   - 其它类型：`!directLink`（默认私密；显式 `direct_link: true` 才允许直链）。
func TypePrivate(typ string, directLink bool) bool {
	if typ == TypeSecretdata {
		return true
	}
	return !directLink
}
