// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sourcepath

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

type fakeProvider struct{ p string }

func (f fakeProvider) SourcePath() string { return f.p }

func TestPathFrom(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = f.Close() }()

	if got := PathFrom(f); got != path {
		t.Fatalf("普通文件 = %q, want %q", got, path)
	}
	// 结构化约定优先（装饰器透传的最权威结论）。
	if got := PathFrom(fakeProvider{p: "/tmp/from-provider"}); got != "/tmp/from-provider" {
		t.Fatalf("provider = %q", got)
	}
	// 空 provider ⇒ 回落到自身类型判定；非 *os.File ⇒ ""。
	if got := PathFrom(fakeProvider{}); got != "" {
		t.Fatalf("空 provider 且非文件应为空, got %q", got)
	}
	if got := PathFrom(bytes.NewReader([]byte("x"))); got != "" {
		t.Fatalf("内存 reader 应为空, got %q", got)
	}
	if got := PathFrom(nil); got != "" {
		t.Fatalf("nil 应为空, got %q", got)
	}
}

// TestPathFrom_PipeNotReplayable 锁「非普通文件 ⇒ 不可重读」：按路径重开管道拿不到同一
// 内容，返回假路径会让上层「重试」变成读空（fail-closed）。
func TestPathFrom_PipeNotReplayable(t *testing.T) {
	t.Parallel()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Skipf("os.Pipe 不可用: %v", err)
	}
	defer func() { _ = pr.Close() }()
	defer func() { _ = pw.Close() }()
	if got := PathFrom(pr); got != "" {
		t.Fatalf("管道必须不可重读, got %q", got)
	}
}
