// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeinspect

import (
	"os"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal/mockkdf"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestMain 注册测试用 KDF 算法（夹具不应付生产 KDF，见 secretdata §20）。
func TestMain(m *testing.M) {
	mockkdf.RegisterMockAlgorithm()
	code := m.Run()
	testutil.CleanupAllTempDirs()
	os.Exit(code)
}
