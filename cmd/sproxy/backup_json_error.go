// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"io"
)

// emitCLIJSONError 在 --json 模式下把命令失败原因写到 stdout（结构化字段与 restore recover 成功体同口径）。
func emitCLIJSONError(out io.Writer, err error) {
	if err == nil || out == nil {
		return
	}
	_ = json.NewEncoder(out).Encode(map[string]any{"success": false, "error": err.Error()})
}

func emitCLIJSONErrorIf(enabled bool, out io.Writer, err error) {
	if !enabled || err == nil {
		return
	}
	emitCLIJSONError(out, err)
}
