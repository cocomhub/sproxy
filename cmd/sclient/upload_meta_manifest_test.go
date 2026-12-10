// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// writeManifest 写临时清单文件。
func writeManifest(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "m.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("写清单: %v", err)
	}
	return p
}

// TestLoadMetaManifest_ParseAndMatch 锁定清单的匹配语义：
// 优先相对路径，其次 basename；键做归一化（`./` 前缀、`\` 分隔符）。
func TestLoadMetaManifest_ParseAndMatch(t *testing.T) {
	t.Parallel()
	p := writeManifest(t,
		`# 注释行跳过`,
		`{"path":"sub/a.txt","extra":{"code":"EXAMPLE-001"}}`,
		`{"path":"./b.bin","extra":{"x_tag":"b"}}`,
		`{"path":"sub/win.txt","extra":{"x_tag":"win"}}`,
	)
	m, err := loadMetaManifest(p)
	if err != nil {
		t.Fatalf("loadMetaManifest: %v", err)
	}
	// 相对路径命中（目录递归给出的 remote）。
	if got := m.extraFor(uploadItem{local: "/tmp/aaa.txt", remote: "sub/a.txt"}); got == nil || got["code"] != "EXAMPLE-001" {
		t.Fatalf("相对路径未命中：%v", got)
	}
	// basename 命中（`./` 归一化）。
	if got := m.extraFor(uploadItem{local: "/tmp/x/b.bin"}); got == nil || got["x_tag"] != "b" {
		t.Fatalf("basename 未命中：%v", got)
	}
	// 冗余分隔符归一（远端路径一律 `/`；Windows 本地 `\` 不进清单键）。
	if got := m.extraFor(uploadItem{local: "/tmp/x/win.txt", remote: "sub//win.txt"}); got == nil || got["x_tag"] != "win" {
		t.Fatalf("冗余分隔符未归一：%v", got)
	}
	// 未覆盖的文件 ⇒ nil（不报错，使用全局 --meta-extra 或不带）。
	if got := m.extraFor(uploadItem{local: "/tmp/unknown.txt"}); got != nil {
		t.Fatalf("未覆盖文件不应命中：%v", got)
	}
	// 全部用到 ⇒ 无未匹配。
	if unused := m.unusedKeys(); len(unused) != 0 {
		t.Fatalf("不应有未匹配条目：%v", unused)
	}
}

// TestMetaManifest_UnusedAndInvalid 锁定失败语义：未匹配到必须报出（防路径写错静默漏 meta）；
// 非法 JSON / 缺 path / path 重复 / 空清单都必须报错。
func TestMetaManifest_UnusedAndInvalid(t *testing.T) {
	t.Parallel()
	m, err := loadMetaManifest(writeManifest(t, `{"path":"a.txt","extra":{"x":1}}`, `{"path":"b.txt"}`))
	if err != nil {
		t.Fatalf("loadMetaManifest: %v", err)
	}
	_ = m.extraFor(uploadItem{local: "/tmp/a.txt"})
	if unused := m.unusedKeys(); len(unused) != 1 || unused[0] != "b.txt" {
		t.Fatalf("未匹配条目不符：%v", unused)
	}

	bad := []struct{ name, line, want string }{
		{"非法JSON", `{"path":`, "JSON 无效"},
		{"缺path", `{"extra":{}}`, "缺少 path"},
		{"空清单", ``, "没有任何条目"},
	}
	for _, b := range bad {
		_, lerr := loadMetaManifest(writeManifest(t, b.line))
		if lerr == nil || !strings.Contains(lerr.Error(), b.want) {
			t.Fatalf("%s：err=%v，期望包含 %q", b.name, lerr, b.want)
		}
	}
	// path 重复。
	if _, lerr := loadMetaManifest(writeManifest(t, `{"path":"a.txt"}`, `{"path":"./a.txt"}`)); lerr == nil || !strings.Contains(lerr.Error(), "重复") {
		t.Fatalf("重复 path 未报错：%v", lerr)
	}
}

// TestMetaManifest_ConcurrentExtraFor 锁定并发安全（真机潜在缺陷 2026-12-10）：
// `upload --jobs N` 会对每个文件并发调用 `extraFor`，而它写共享 `used` map
// ⇒ 无锁必然 data race / `concurrent map writes`。本用例在 -race 下必须通过。
func TestMetaManifest_ConcurrentExtraFor(t *testing.T) {
	t.Parallel()
	p := writeManifest(t,
		`{"path":"a","extra":{"x":"a"}}`,
		`{"path":"b","extra":{"x":"b"}}`,
		`{"path":"c","extra":{"x":"c"}}`,
		`{"path":"d","extra":{"x":"d"}}`,
	)
	m, err := loadMetaManifest(p)
	if err != nil {
		t.Fatalf("loadMetaManifest: %v", err)
	}
	var wg sync.WaitGroup
	for _, name := range []string{"a", "b", "c", "d", "a", "b", "c", "d"} {
		wg.Add(1)
		go func(n string) {
			defer wg.Done()
			_ = m.extraFor(uploadItem{local: "/tmp/" + n})
		}(name)
	}
	wg.Wait()
	if unused := m.unusedKeys(); len(unused) != 0 {
		t.Fatalf("全部命中后不应有未匹配：%v", unused)
	}
}
