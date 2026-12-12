// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"

	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/spf13/cobra"
)

// progress_stream.go：**人读进度行**的输出流选择（唯一实现）。
//
// 约定（2026-12-11）：`--json` 时 **stdout 只放机器可解析的那个 JSON 文档**，
// 逐文件进度行/提示一律走 stderr。此前并发路径的 `[i/n] 上传/下载: …` 与 `--json` 统计
// 都写 stdout ⇒ 真机 `json.load` 直接报 `Expecting ',' delimiter: line 1 column 3`
// （stdout 是 `[1/2] 下载: …` 而不是 JSON）。
//
// 非 `--json` 时行为不变（仍写 stdout）。
func progressIOStreams(cmd *cobra.Command, ios cli.IOStreams) cli.IOStreams {
	// cmd 可为 nil（部分内部调用/单测不传命令）⇒ 视为非 --json（保持原行为）。
	if cmd != nil && useJSONOutput(cmd) {
		ios.Out = ios.ErrOut
	}
	return ios
}

// progressWriter 返回**人读输出**的 writer（`--json` 时为 stderr）。
func progressWriter(cmd *cobra.Command, ios cli.IOStreams) io.Writer {
	if cmd != nil && useJSONOutput(cmd) {
		return ios.ErrOut
	}
	return ios.Out
}

// newProgressPrinterFor 构造字节进度渲染器（**唯一实现**）：`--json` 时写 stderr，
// 保证 stdout 只有最终 JSON 文档（2026-12-11 真机：单文件下载的 `下载 100.0% …` 混进 stdout）。
func newProgressPrinterFor(cmd *cobra.Command, ios cli.IOStreams) *progressPrinter {
	return newProgressPrinter(progressWriter(cmd, ios))
}
