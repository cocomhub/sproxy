// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

import (
	"errors"
	"os"
	"testing"
)

// TestService_NilHandlerGuards 验证 meta policy 在**未注入任何依赖**时（warn* 分支）
// 不 panic：可观测性辅助必须容忍 nil logger（判据 16）。
func TestService_NilHandlerGuards(t *testing.T) {
	t.Parallel()
	p := Service{}
	p.warnStaleMeta("user/a.bin", 1, 2)
	p.warnDegrade("读取失败", "user/a.bin", os.ErrClosed)
	p.warnDegradeDebug("sidecar 缺失", "user/a.bin", os.ErrNotExist)
	_ = errors.Is
}
