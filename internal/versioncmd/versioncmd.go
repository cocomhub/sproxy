// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package versioncmd 构造 `version` 子命令（`sproxy` 与 `sclient` 共用）。
//
// 为什么需要（2026-12-09 收敛）：两个二进制各自有一段**逐字相同**的装配——
// `buildinfo.Default()` 填 Version/BuiltAt/DirtyInfo、`buildinfo.NewVersionCmd`、
// 再挂一个 `dirty-info` 子命令。差别只有「是否 silence」与「输出走哪个 writer」。
//
// 版本元信息由 `-ldflags -X main.Version/-X main.BuildAt` 注入，两个二进制各自的
// 包级变量通过参数传入（本包不持有全局）。
package versioncmd

import (
	"io"

	"github.com/cocomhub/buildinfo"
	"github.com/cocomhub/sproxy/internal/buildmeta"
	"github.com/spf13/cobra"
)

// New 构造 version 子命令（含 `dirty-info` 子命令）。
//
//   - version/buildAt 是各二进制 `main` 包里的注入变量；
//   - out 是 `dirty-info` 的输出目标（调用方传自己的 IOStreams.Out）；
//   - silence=true ⇒ 不打印用法、错误交由入口统一处理（sclient 侧约定）。
func New(version, buildAt string, out io.Writer, silence bool) *cobra.Command {
	info := buildinfo.Default()
	// Version/BuiltAt 走 main 变量（Makefile -X main.Version/main.BuildAt 注入）；
	// Branch/CommitID/ReleaseURL 走 buildinfo 包级变量（-X buildinfo.* 注入）。
	info.Version = version
	info.BuiltAt = buildAt
	info.DirtyInfo = buildmeta.DirtyInfo()
	cmd := buildinfo.NewVersionCmd(info)
	if silence {
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "dirty-info",
		Short: "显示自上次提交以来的未提交变更",
		Run: func(_ *cobra.Command, _ []string) {
			_, _ = io.WriteString(out, buildmeta.DirtyInfo())
		},
	})
	return cmd
}
