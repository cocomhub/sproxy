// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// manifest_scan.go：JSONL 清单的**唯一扫描实现**（`upload --meta-manifest` / `download --manifest` 共用）。
//
// 为什么收敛（2026-12-10 统一格式避免冗余）：两处各自 new Scanner / 设 buffer / 跳过空行与 `#`
// 注释 / 逐行 Unmarshal / 报错带行号 —— 同一套规则写两遍，规则一改必然漂移（例如注释前缀、
// 单行大小上限）。抽成一处后，两个清单的**行级语义完全一致**。
//
// 行级约定：空行与 `#` 开头行跳过；其它行必须是合法 JSON 对象；错误一律带 1-based 行号。
const manifestMaxLineBytes = 4 << 20 // 单行上限（4 MiB：足够容纳大批 extra）

// scanJSONLines 逐行读 JSONL 并回调 fn（lineNo 从 1 开始，raw 已 TrimSpace）。
func scanJSONLines(path, kind string, fn func(lineNo int, raw []byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("读%s %s: %w", kind, path, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), manifestMaxLineBytes)
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		if cerr := fn(line, []byte(raw)); cerr != nil {
			return cerr
		}
	}
	if serr := sc.Err(); serr != nil {
		return fmt.Errorf("读%s %s: %w", kind, path, serr)
	}
	return nil
}

// jsonlLineError 拼「第 N 行」错误（统一文案）。
func jsonlLineError(kind string, line int, msg string) error {
	return fmt.Errorf("%s第 %d 行%s", kind, line, msg)
}
