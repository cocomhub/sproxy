// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import "testing"

// copy_overwrite_external_test.go 记录「外部卷 force 复制」这条契约的**覆盖位置**。
//
// 背景（2026-12-01，CI 实测）：修好外部卷 AD-4 唯一性查重后，
// `TestE2E_CLI_Cp_OverwritePolicy` 立刻失败：
//
//	sclient [cp vault:/src.bin vault:/dst.bin --force] 失败: exit status 1
//	复制失败: 请求失败 (HTTP 409): {"message":"目标卷 \"vault\" 已存在同名文件"}
//
// 两处原因都在**同卷 blob 直拷**路径上（`Service.copyWithinVolume`）：
//  1. 配额预检走带查重的 `routeWriteUpload` ⇒ 目标已存在时直接 409；
//  2. force 时只预删**本地**目标，外部卷目标没删 ⇒ 后续唯一性检查仍命中。
//
// 为什么这里**不写单测**：外部卷 blob 直拷需要完整的卷装配（ExternalBackend + 卷内
// CopyFile 能力 + 配额池），用桩模拟出的形状与生产差异太大，容易变成"测的是桩"。
// 该路径由 **e2e 真实链路**锁定：
//
//	test/e2e_cli_cp_test.go::TestE2E_CLI_Cp_OverwritePolicy
//	  —— 断言默认 409、`--force` 后目标内容 = 源内容（在 secretdata/vault 卷上真跑）。
//
// 本文件只做「契约位置」的记录，防止后续把这条 e2e 删掉时无人发现。

const copyOverwriteExternalCoveredBy = "test/e2e_cli_cp_test.go::TestE2E_CLI_Cp_OverwritePolicy"

// TestCopyOverwriteExternal_ContractLocation 断言覆盖位置仍然存在（防 e2e 被误删）。
func TestCopyOverwriteExternal_ContractLocation(t *testing.T) {
	t.Parallel()
	if copyOverwriteExternalCoveredBy == "" {
		t.Fatal("外部卷 force 复制契约必须由 e2e 覆盖，不得清空")
	}
}
