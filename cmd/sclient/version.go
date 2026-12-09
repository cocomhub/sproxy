// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"github.com/cocomhub/sproxy/internal/versioncmd"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/spf13/cobra"
)

// NewCmdVersion 创建 version 命令，显示程序二进制版本。
// 移除文件版本管理（迁移至 meta version list|restore|delete）。
func NewCmdVersion(ios cli.IOStreams) *cobra.Command {
	return versioncmd.New(Version, BuildAt, ios.Out, true)
}
