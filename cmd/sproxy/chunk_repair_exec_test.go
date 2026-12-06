// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// chunk_repair_exec_test.go：执行器装配的最小契约（决策逻辑的单测在 pkg/server/chunkrepair）。

import (
	"context"
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server"
	"github.com/cocomhub/sproxy/pkg/server/issues"
)

// TestChunkRepairExecutor_NoConfigIsNotApplicable 未配置备份目录 ⇒ ErrNotApplicable（立即转人工）。
func TestChunkRepairExecutor_NoConfigIsNotApplicable(t *testing.T) {
	t.Parallel()
	h := &server.Handlers{}
	exec := chunkRepairExecutor(h, func() *server.Config { return &server.Config{} })
	if err := exec(context.Background(), "v1", "a/x.bin"); err == nil || !isNotApplicable(err) {
		t.Fatalf("未配置 backup_dir 应返回 ErrNotApplicable，实际 %v", err)
	}
}

func isNotApplicable(err error) bool { return errors.Is(err, issues.ErrNotApplicable) }
