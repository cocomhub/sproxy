// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal/mockkdf"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestMain 在所有测试结束后清理临时目录（Windows 上测试内 RemoveAll 常因句柄未释放失败）。
func TestMain(m *testing.M) {
	// 注册 mock KDF 档（HKDF 轻量派生 + 真实 AES-GCM）：本包大量用例装配 secretdata **卷**，
	// 但断言的是装配/路由/配额/密文落盘，**不含** KDF 档位语义。用生产档会让每次卷装配都付
	// scrypt 派生（实测 TestSetupSecretBackends_ConfigSecretdata_Assembled 单例 51s 里 scrypt
	// 占 17% CPU 采样；整包 94s → 75s）。卷的 `extra.algorithm` 在夹具里显式指向 mock 档，
	// 真实档覆盖由 pkg/cryptox/shardseal 与 pkg/volume/secretdata 负责（R66 门禁管此约定）。
	mockkdf.RegisterMockAlgorithm()
	code := m.Run()
	testutil.CleanupAllTempDirs()
	os.Exit(code)
}
