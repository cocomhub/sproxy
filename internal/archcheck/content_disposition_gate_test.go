// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// content_disposition_gate_test.go 是 **Content-Disposition 头构造**的唯一实现门禁（R84）。
//
// 触发背景（2026-12-04）：三处各写一份——两处走 `formatContentDisposition`，另两处手写
// `attachment; filename="…"`。手写版本的缺陷：
//   - 名字含 `"` 时提前截断参数值（卷名可来自配置文件，未经 ValidSegmentName 校验）；
//   - 非 ASCII 名没有 `filename*` ⇒ 中文/日文下载名丢失。
//
// 2026-12-05 收敛后：实现唯一在 `internal/httpx.ContentDisposition`（此前 `pkg/server` 与
// `pkg/files` 各一份、靠「函数体逐字一致」门禁维持同步 —— 现已删除副本与一致性门禁）。
// 本门禁继续拦「又有人手写头值」。
//
// 判据：`pkg/` `internal/` `cmd/` 的非测试代码**不得**手写 `"attachment; filename"` 字面量
// （必须调用 `formatContentDisposition`）。扫描面下限防「零命中即通过」。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// manualDispositionRe 匹配手写 Content-Disposition 值的形态。
var manualDispositionRe = []string{`"attachment; filename`, "`attachment; filename"}

// TestContentDisposition_SingleImplementation 禁止手写 Content-Disposition 头值。
func TestContentDisposition_SingleImplementation(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)

	var bad []string
	scanned := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			for _, skip := range ignoredErrorSkipDirs {
				if d.Name() == skip || rel == skip {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		scanned++
		data, rerr2 := os.ReadFile(path)
		if rerr2 != nil {
			return nil
		}
		for i, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			// 允许注释里提到该形态（说明性文字），只查代码行。
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			for _, pat := range manualDispositionRe {
				if strings.Contains(line, pat) {
					bad = append(bad, rel+":"+itoaLocal(i+1)+"  "+trimmed)
					break
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	if scanned < 400 {
		t.Fatalf("扫描面过窄（只扫到 %d 个 .go 文件，下限 400）—— 门禁失效", scanned)
	}
	if len(bad) > 0 {
		t.Fatalf("以下位置手写 Content-Disposition 头值（必须走唯一实现 `formatContentDisposition`）：\n  %s\n"+
			"理由：手写 `filename=\"…\"` 遇名字里的 `\"` 会提前截断参数，且非 ASCII 名缺 `filename*`"+
			"（中文/日文下载名丢失）。", strings.Join(bad, "\n  "))
	}
}

// itoaLocal 是测试内的整数转字符串（避免为一行引入 strconv 噪音）。
func itoaLocal(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
