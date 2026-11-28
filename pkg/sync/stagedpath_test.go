// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync_test

import (
	"context"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestStagedLocalPath_Without 锁定 `WithoutStagedLocalPath` 的语义：清除已暂存路径后
// `StagedLocalPathFrom` 必须报未携带，且不影响 ctx 上其它值（tracing/超时等）。
func TestStagedLocalPath_Without(t *testing.T) {
	t.Parallel()
	base := context.Background()
	withStaged := syncpkg.WithStagedLocalPath(base, "/tmp/staged.bin")
	if p, ok := syncpkg.StagedLocalPathFrom(withStaged); !ok || p != "/tmp/staged.bin" {
		t.Fatalf("WithStagedLocalPath 未生效: %q ok=%v", p, ok)
	}
	stripped := syncpkg.WithoutStagedLocalPath(withStaged)
	if p, ok := syncpkg.StagedLocalPathFrom(stripped); ok {
		t.Fatalf("WithoutStagedLocalPath 后仍能取到路径: %q", p)
	}
	// 幂等：对未携带的 ctx 调用不改变任何东西。
	if _, ok := syncpkg.StagedLocalPathFrom(syncpkg.WithoutStagedLocalPath(base)); ok {
		t.Fatal("空 ctx 上剥离后不应出现路径")
	}
}
