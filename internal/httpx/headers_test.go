// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestHeaderValues_ProtocolContract 锁定**协议头名的值**：这些是客户端与服务端的线上契约，
// 值一旦变化就是破坏性变更（老客户端/老服务端互不识别）。
//
// 为什么必须锁：头名是**字符串**，拼写/大小写错误不会编译报错，只会让请求头静默失效
// （服务端读不到 → 校验跳过或 404），且只在联调时暴露。
func TestHeaderValues_ProtocolContract(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"HeaderFileChecksum": "X-File-Checksum",
		"HeaderFilePath":     "X-File-Path",
		"HeaderFileMTime":    "X-File-MTime",
		"HeaderFileSize":     "X-File-Size",
		"HeaderFileIsDir":    "X-File-IsDir",
		"HeaderVolume":       "X-Volume",
		"HeaderAutoChunk":    "X-Auto-Chunked",
		"HeaderContentType":  "Content-Type",
	}
	got := map[string]string{
		"HeaderFileChecksum": HeaderFileChecksum,
		"HeaderFilePath":     HeaderFilePath,
		"HeaderFileMTime":    HeaderFileMTime,
		"HeaderFileSize":     HeaderFileSize,
		"HeaderFileIsDir":    HeaderFileIsDir,
		"HeaderVolume":       HeaderVolume,
		"HeaderAutoChunk":    HeaderAutoChunk,
		"HeaderContentType":  HeaderContentType,
	}
	for name, w := range want {
		if g := got[name]; g != w {
			t.Errorf("%s = %q, want %q（协议头名变更属破坏性变更）", name, g, w)
		}
	}
}

// TestHeaderValues_Unique 不同常量不得同值（复制粘贴残留会让两个语义共用一个头名）。
func TestHeaderValues_Unique(t *testing.T) {
	t.Parallel()
	vals := map[string]string{
		HeaderFileChecksum: "HeaderFileChecksum",
		HeaderFilePath:     "HeaderFilePath",
		HeaderFileMTime:    "HeaderFileMTime",
		HeaderFileSize:     "HeaderFileSize",
		HeaderFileIsDir:    "HeaderFileIsDir",
		HeaderVolume:       "HeaderVolume",
		HeaderAutoChunk:    "HeaderAutoChunk",
		HeaderContentType:  "HeaderContentType",
	}
	if len(vals) != 8 {
		t.Fatalf("协议头名出现重复值（8 个常量只剩 %d 个唯一值）: %v", len(vals), vals)
	}
}

// TestNoDuplicatedHeaderConsts 门禁：**不得**再在别处定义「HTTP 头名字面量常量」。
//
// 收敛背景（2026-12-05）：`headerContentType = "Content-Type"` 曾在 7 个包各定义一次，
// `Content-Disposition` 另有一份，`contentTypeJSON` 5 份、`contentTypeOctetStream` 3 份 ——
// 同一协议字面量多处独立定义，拼写漂移只会在联调/抓包时才暴露。现在唯一来源是本文件；
// 其余包用 `const headerX = httpx.HeaderX` / `const contentTypeX = httpx.ContentTypeX` 别名。
//
// 允许：本文件（唯一来源）与测试文件；`internal/httpjson` 的同名常量也必须走 alias
// （它有自己的一份历史副本，已改为 alias）。
func TestNoDuplicatedHeaderConsts(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)

	// 覆盖常见请求/响应头名。
	// 覆盖两类：`headerXxx = "<HTTP 头名>"` 与 `contentTypeXxx = "<媒体类型>"`。
	// 排除 `frameContentType`（隧道帧的**私有**协议类型，不是 HTTP 媒体类型）。
	pat := regexp.MustCompile(`^\s*(?:header[A-Za-z]*|contentType[A-Za-z]*)\s*=\s*"`)

	var bad []string
	scanned := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			for _, skip := range []string{".git", "build", "node_modules", "testdata", "web", ".worktrees", "docs", "tools"} {
				if d.Name() == skip || rel == skip {
					return fs.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		if rel == "internal/httpx/headers.go" { // 唯一来源
			return nil
		}
		scanned++
		data, rerr2 := os.ReadFile(path)
		if rerr2 != nil {
			return nil
		}
		for i, line := range strings.Split(string(data), "\n") {
			if pat.MatchString(line) {
				bad = append(bad, fmt.Sprintf("%s:%d  %s", rel, i+1, strings.TrimSpace(line)))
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
		t.Fatalf("以下位置重新定义了 HTTP 头名字面量（必须用 `httpx.HeaderX` 或 `const headerX = httpx.HeaderX`）：\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// repoRootForTest 返回模块根（本包位于 <root>/internal/httpx）。
func repoRootForTest(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	return filepath.Dir(filepath.Dir(wd))
}
