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
	return nil
}
