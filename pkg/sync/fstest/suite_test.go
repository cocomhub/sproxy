// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package fstest_test

import (
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/sync/fstest"
)

// TestCoreSuite_LocalFS 自测套件本身：LocalFS 是 `sync.FS` 的**参考实现**，
// 核心契约套件在它上面必须全绿（否则套件本身写错了期望）。
func TestCoreSuite_LocalFS(t *testing.T) {
	t.Parallel()
	fstest.CoreSuite(t, func(t *testing.T) (syncpkg.FS, func()) {
		t.Helper()
		dir := t.TempDir()
		return syncpkg.NewLocalFS(dir, nil), nil
	})
}
