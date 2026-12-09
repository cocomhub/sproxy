// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"

	"github.com/cocomhub/sproxy/internal/versioncmd"
	"github.com/spf13/cobra"
)

// NewVersionSubcommand 创建 version 子命令，输出程序二进制版本与构建元信息。
func NewVersionSubcommand() *cobra.Command {
	return versioncmd.New(Version, BuildAt, os.Stdout, false)
}
