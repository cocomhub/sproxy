// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestValidateUploadFlagCombos_ChunkOnlyFlags 锁定「分块专属参数必须配 `--chunked`」：
// 不加 `--chunked` 时普通上传根本不读 `--chunk-size`/`--concurrency`（静默无效）。
//
// 判据用 **flag.Changed**（显式设置），而非值 ≠ 默认：`--concurrency 0` 也算显式意图。
func TestValidateUploadFlagCombos_ChunkOnlyFlags(t *testing.T) {
	t.Parallel()
	newCmd := func(setup func(c *cobra.Command)) *cobra.Command {
		c := &cobra.Command{}
		c.Flags().Bool("chunked", false, "")
		c.Flags().Int64("chunk-size", 0, "")
		c.Flags().Int("concurrency", 0, "")
		c.Flags().Bool("resume", false, "")
		c.Flags().Bool("encrypt", false, "")
		c.Flags().String("e2ee-key", "", "")
		if setup != nil {
			setup(c)
		}
		return c
	}

	// 未设置分块参数 ⇒ 通过（默认值不算意图）。
	if err := validateUploadFlagCombos(newCmd(nil)); err != nil {
		t.Fatalf("默认不应报错：%v", err)
	}
	// 显式 --chunk-size 但没 --chunked ⇒ 报错并指路。
	c1 := newCmd(func(c *cobra.Command) { _ = c.Flags().Set("chunk-size", "1048576") })
	if err := validateUploadFlagCombos(c1); err == nil || !strings.Contains(err.Error(), "--chunked") {
		t.Fatalf("--chunk-size 无 --chunked 应报错并指路：%v", err)
	}
	// 显式 `--concurrency 0`（等于默认值）也算意图 ⇒ 仍须报错。
	c0 := newCmd(func(c *cobra.Command) { _ = c.Flags().Set("concurrency", "0") })
	if err := validateUploadFlagCombos(c0); err == nil {
		t.Fatal("显式 --concurrency 0（等于默认值）也应报错：判据必须是 flag.Changed")
	}
	// 显式 --concurrency 同上。
	c2 := newCmd(func(c *cobra.Command) { _ = c.Flags().Set("concurrency", "8") })
	if err := validateUploadFlagCombos(c2); err == nil {
		t.Fatal("--concurrency 无 --chunked 应报错")
	}
	// 有 --chunked ⇒ 都通过。
	c3 := newCmd(func(c *cobra.Command) {
		_ = c.Flags().Set("chunked", "true")
		_ = c.Flags().Set("chunk-size", "1048576")
		_ = c.Flags().Set("concurrency", "8")
	})
	if err := validateUploadFlagCombos(c3); err != nil {
		t.Fatalf("--chunked 下应通过：%v", err)
	}
	// `--resume` 单独使用**允许**（它也驱动 E2EE 加密缓存复用）。
	c4 := newCmd(func(c *cobra.Command) { _ = c.Flags().Set("resume", "true") })
	if err := validateUploadFlagCombos(c4); err != nil {
		t.Fatalf("--resume 应允许单独使用：%v", err)
	}
}
