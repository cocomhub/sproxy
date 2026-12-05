// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// httpx_header_gate_test.go（R77）防止**协议头名再次分叉**。
//
// 背景（2026-12-05 收敛）：`X-File-Checksum` / `X-File-MTime` / `X-Auto-Chunked` 等头名
// 此前在 `pkg/client`（SDK）与 `pkg/files`（服务端）**各定义一次**，`pkg/files/read.go`
// 的注释甚至声称「本包是唯一定义」（**文档漂移**）；`headerAutoChunk` 注释自承
// 「跨层值契约：服务端 files 包同值」——**已知重复但未收敛**。
//
// 风险：改一处漏一处 ⇒ 客户端发的头名服务端不认识，只在联调时暴露。
//
// 判据：这些头名的**字面量**只允许出现在 `internal/httpx`（单一来源）；其它生产代码
// 必须引用 `httpx.HeaderXxx`。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// protocolHeaderLiterals 是必须收敛到 `internal/httpx` 的协议头名字面量。
var protocolHeaderLiterals = []string{
	`"X-File-Checksum"`,
	`"X-File-Path"`,
	`"X-File-MTime"`,
	`"X-File-Size"`,
	`"X-File-IsDir"`,
	`"X-Volume"`,
	`"X-Auto-Chunked"`,
}

// TestProtocolHeaderLiterals_SingleSource 协议头名字面量只能出现在 internal/httpx。
func TestProtocolHeaderLiterals_SingleSource(t *testing.T) {
	t.Parallel()
	root := repoRootFor(t)
	scanned := 0
	var hits []string
	for _, dir := range []string{"pkg", "cmd", "internal"} {
		walkErr := filepath.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, rerr := filepath.Rel(root, path)
			if rerr != nil {
				return rerr
			}
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, "internal/httpx/") {
				return nil // 单一来源本身
			}
			scanned++
			for i, ln := range readSourceLines(t, path) {
				if strings.HasPrefix(strings.TrimSpace(ln), "//") {
					continue
				}
				for _, lit := range protocolHeaderLiterals {
					if strings.Contains(ln, lit) {
						hits = append(hits, rel+":"+strconvItoa(i+1)+"  "+strings.TrimSpace(ln))
					}
				}
			}
			return nil
		})
		if walkErr != nil {
			t.Fatalf("walk %s: %v", dir, walkErr)
		}
	}
	// 覆盖探针：扫描面被改窄 ⇒ 红。
	if scanned < 500 {
		t.Fatalf("扫描面异常：只扫到 %d 个源文件（应 >= 500）", scanned)
	}
	if len(hits) > 0 {
		t.Fatalf("协议头名字面量必须收敛到 internal/httpx（改用 httpx.HeaderXxx）——\n%s",
			strings.Join(hits, "\n"))
	}
}

// strconvItoa 避免再引入 import（本文件只需简单的整数转字符串）。
func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
