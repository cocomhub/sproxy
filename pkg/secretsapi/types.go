// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package secretsapi 承载密钥创建接口的**线上契约类型**（`POST /api/secrets` 响应）。
//
// 为什么单独成包（2026-12-09 收敛）：同一形状原先在 SDK（`client.SecretCreateResult`）
// 与服务端（`secretsview.SecretCreateResponse`）各定义一份，且**没有漂移守卫** ——
// `Value` 是「仅 random 模式返回」的敏感回显字段，两侧 tag 一旦不一致，客户端会静默
// 拿不到密钥值（而这正是用户唯一一次能看到它的机会）。
package secretsapi

// SecretCreateResponse 是密钥创建成功的响应。
type SecretCreateResponse struct {
	Name    string `json:"name"`
	Value   string `json:"value,omitempty"` // 仅 random 模式返回（供立即备份）
	Origin  string `json:"origin"`
	Message string `json:"message,omitempty"`
}
