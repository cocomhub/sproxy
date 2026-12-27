// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

// upload_flags.go：`upload` 的参数组合校验（唯一实现，fail-fast）。
//
// 2026-12-11：`--e2ee-key` 单独给了却没 `--encrypt` 时会被**静默忽略**（用户以为加密了但传的是明文）
// —— 与 download 侧 `--e2ee-key` 必须配 `--decrypt` 同一判据。
func validateUploadFlagCombos(cmd *cobra.Command) error {
	if !flagBool(cmd, "encrypt") && flagString(cmd, "e2ee-key") != "" {
		return fmt.Errorf("--e2ee-key 只在 --encrypt 时生效；请补 --encrypt（否则该参数会被忽略）")
	}
	// 分块专属参数：不加 `--chunked` 时普通上传完全不读它们（真机会静默无效）。
	// `--resume` 例外：它同时驱动 E2EE 加密缓存复用，单独使用有意义。
	if !flagBool(cmd, "chunked") {
		for _, name := range []string{"chunk-size", "concurrency"} {
			if flagChanged(cmd, name) {
				return fmt.Errorf("--%s 只在 --chunked 下生效；请补 --chunked（否则该参数会被忽略）", name)
			}
		}
	}
	return validateCommonNumericFlags(cmd)
}

// rejectNegativeChunkFlags 拒绝分块参数的负数取值。
//
// 0 是它们的「用默认」哨兵值（`--chunk-size` 0 = 自动、`--concurrency` 0 = 默认 4），
// 但负数没有意义——此前 `> 0` 判断会静默回落到默认（用户以为设了值）。
func rejectNegativeChunkFlags(cmd *cobra.Command) error {
	if flagChanged(cmd, "chunk-size") && flagInt64(cmd, "chunk-size") < 0 {
		return fmt.Errorf("--chunk-size 不能为负数（当前 %d）", flagInt64(cmd, "chunk-size"))
	}
	if flagChanged(cmd, "concurrency") {
		if v, _ := cmd.Flags().GetInt("concurrency"); v < 0 {
			return fmt.Errorf("--concurrency 不能为负数（当前 %d）", v)
		}
	}
	return nil
}

// flagChanged 判断用户是否**显式**设置了某个 flag（区分「未指定」与「指定为默认值」）。
func flagChanged(cmd *cobra.Command, name string) bool {
	f := cmd.Flags().Lookup(name)
	return f != nil && f.Changed
}

// validateCommonNumericFlags 是上传/下载共用的数值 flag 校验入口：
// `--jobs` 显式取值 >= 1；分块参数（chunk-size/concurrency）不得为负。
func validateCommonNumericFlags(cmd *cobra.Command) error {
	if jerr := validateJobsFlag(cmd); jerr != nil {
		return jerr
	}
	return rejectNegativeChunkFlags(cmd)
}

// validateJobsFlag 校验 `--jobs` 取值（显式设置时必须 >= 1）。
//
// `--jobs 0` / `-1` 此前静默按串行跑（还触发「可用 --jobs 4」的提示，自相矛盾）。
func validateJobsFlag(cmd *cobra.Command) error {
	if !flagChanged(cmd, "jobs") {
		return nil
	}
	v, _ := cmd.Flags().GetInt("jobs")
	if v < 1 {
		return fmt.Errorf("--jobs 必须 >= 1（当前 %d）", v)
	}
	return nil
}
