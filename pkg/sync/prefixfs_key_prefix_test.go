// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// prefixfs_key_prefix_test.go —— `PrefixFS` 的**基础键空间映射**契约（迁移自装配根
// `pkg/server/backup_prefix_test.go`，2026-12-11）。
//
// 与同目录 `prefixfs_keyspace_test.go` 的分工：那份钉「携带 key 的**可选能力**必须映射」
// （VerifyMany/RapidRefresh/Trace…），本份钉**读写主路径**（WriteFile 加前缀、Stat 剥前缀）
// 与 `Key()` 的边界形态。归属依据（判据 27）：断言的是 `pkg/sync` 的实现。

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

// TestPrefixFS_KeySpaceMapping 写入加 `<prefix>`，读回（Stat.Path）剥前缀使引擎键空间与源一致。
func TestPrefixFS_KeySpaceMapping(t *testing.T) {
	t.Parallel()
	inner := &prefixKeyMemFS{files: map[string]string{}}
	p := NewPrefixFS(inner, "alice/user/")
	ctx := context.Background()
	if err := p.WriteFile(ctx, LogicalKey{}, "docs/a.txt", strings.NewReader("hi"), 2, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if inner.files["alice/user/docs/a.txt"] != "hi" {
		t.Fatalf("写入键应加前缀, got %v", inner.files)
	}
	e, err := p.Stat(ctx, "docs/a.txt")
	if err != nil || e == nil || e.Path != "docs/a.txt" || e.Size != 2 {
		t.Fatalf("Stat 应剥前缀返回调用方键: %+v err=%v", e, err)
	}
	// Inner 透传（供 Innermost 下探）。
	if p.Inner() == nil {
		t.Fatal("Inner 应返回被包装 FS")
	}
}

// TestPrefixFS_EmptyKeyAndUnsupported 根键不得产出尾斜杠（Guard 会判空段拒绝）；
// WriteIfAbsent 未实现须返回 ErrUnsupported（否则被读成「已存在」）。
func TestPrefixFS_EmptyKeyAndUnsupported(t *testing.T) {
	t.Parallel()
	p := NewPrefixFS(&prefixKeyMemFS{files: map[string]string{}}, "alice/user/")
	if got := p.Key(""); got != "alice/user" {
		t.Fatalf(`key("") = %q, want "alice/user"（无尾斜杠）`, got)
	}
	if got := p.Key("/a/b"); got != "alice/user/a/b" {
		t.Fatalf(`key("/a/b") = %q`, got)
	}
	if _, err := p.WriteIfAbsent(context.Background(), "", strings.NewReader("x"), 1, 0); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("未实现 WriteIfAbsent 应 ErrUnsupported, got %v", err)
	}
}

// prefixKeyMemFS 是最小内存 FS 替身（不复用装配根的 `extFS`：能力包测试必须自足）。
type prefixKeyMemFS struct{ files map[string]string }

func (f *prefixKeyMemFS) ListDir(context.Context, string) ([]Entry, error) { return nil, nil }

func (f *prefixKeyMemFS) Stat(_ context.Context, p string) (*Entry, error) {
	v, ok := f.files[p]
	if !ok {
		return nil, nil // sync.FS 契约：不存在 ⇒ (nil, nil)
	}
	return &Entry{Name: p, Path: p, Size: int64(len(v))}, nil
}

func (f *prefixKeyMemFS) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	v, ok := f.files[p]
	if !ok {
		return nil, os.ErrNotExist // R21：不存在必须 os.ErrNotExist
	}
	return io.NopCloser(strings.NewReader(v)), nil
}

func (f *prefixKeyMemFS) WriteFile(_ context.Context, _ LogicalKey, p string, r io.Reader, _ int64, _ int64) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.files[p] = string(b)
	return nil
}

func (f *prefixKeyMemFS) Rename(_ context.Context, from, to string) error {
	f.files[to] = f.files[from]
	delete(f.files, from)
	return nil
}

func (f *prefixKeyMemFS) Delete(_ context.Context, p string) error {
	if _, ok := f.files[p]; !ok {
		return os.ErrNotExist
	}
	delete(f.files, p)
	return nil
}

func (f *prefixKeyMemFS) MakeDir(context.Context, string) error { return nil }
