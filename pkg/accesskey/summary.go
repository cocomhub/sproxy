// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package accesskey

import "time"

// 本文件是 AK/SK **对外摘要的单一实现**：服务端（`pkg/server/credentials`、
// `pkg/server/register_handler.go`）产出、SDK（`pkg/client/accesskey.go`）解析。
//
// 归属决策（2026-12-09，用户口径「基础能力收敛到对应 pkg，只有 server/client 共用的
// 纯 wire 才放 `pkg/api`」）：这些结构直接读写 AK/SK 的模型（`Status` / `Kind` /
// `WrappedSecret`），属于**凭据能力本身**的对外形状，故放在 `pkg/accesskey`，而不是
// `pkg/api`（那会让零依赖契约包反向依赖本包）。

// AKSummary 是单个 AK 的摘要（凭据列表项）。
type AKSummary struct {
	AK      string `json:"ak"`
	Owner   string `json:"owner"`
	SKCount int    `json:"sk_count"`
	AliveSK int    `json:"alive_sk"`
}

// SKEntrySummary 是单个 SK 条目的摘要（不含明文密钥，只带包裹后的密文）。
type SKEntrySummary struct {
	SKID          string         `json:"sk_id"`
	Created       time.Time      `json:"created"`
	Expires       time.Time      `json:"expires"`
	Status        Status         `json:"status"`
	MetaType      string         `json:"meta_type"`
	WrappedSecret *WrappedSecret `json:"wrapped_secret"`
}

// RenewCredentialResponse 是凭据续期/轮换的响应（带新 SK 的包裹密文）。
type RenewCredentialResponse struct {
	AK            string         `json:"ak"`
	SKID          string         `json:"sk_id"`
	Kind          Kind           `json:"kind"`
	WrapKeyAK     string         `json:"wrap_key_ak"`
	ExpiresAt     time.Time      `json:"expires_at"`
	WrappedSecret *WrappedSecret `json:"wrapped_secret"`
}

// TOTPRegisterResponse 是 TOTP 注册结果（含 otpauth URI 与 base32 密钥，仅供一次性展示）。
type TOTPRegisterResponse struct {
	AK           string `json:"ak"`
	Owner        string `json:"owner"`
	Admin        bool   `json:"admin"`
	OTPAuthURI   string `json:"otpauth_uri"`
	Base32Secret string `json:"base32_secret"`
}
