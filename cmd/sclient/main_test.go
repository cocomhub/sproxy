// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal/mockkdf"
)

// TestMain 注册 mock KDF 档（HKDF 轻量派生 + **真实 AES-GCM**）。
//
// 为什么（2026-12-03 实测）：本包的封包（sealfile）用例会真实装配 secretdata 卷，但断言的是
// 「路径解析 / 算法解析 / 读写往返」而非 KDF 强度。用生产默认档（convergent scrypt，~26ms/次）
// 时 `TestResolveSealfileReadName` 单例 **4.75s（并发下 17.2s）**，整包 CPU 工作量 138s；
// 换 mock 档后同一用例 **0.11s（43×）**、整包 **118s（−19.8s）**。
//
// 真实 KDF 档位的覆盖由 `pkg/cryptox/shardseal`（档位/跨档 fail-closed）与
// `pkg/volume/secretdata`（确定性/golden 用例）负责；R66 门禁守「测试不得无理由用生产档」。
func TestMain(m *testing.M) {
	mockkdf.RegisterMockAlgorithm()
	m.Run()
}
