// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

// ownerfs_invalid_key_test.go 补 `ownerFS` 的键校验失败面与能力列举分支：
//
//   - 所有取键方法（基础 + 可选能力）在**非法键**下必须 fail-closed（返回错误且
//     **不调用内层 FS**）——这些 `if err != nil { return ... }` 分支此前大多未覆盖；
//   - 双键方法（Rename/Move/Copy/Link）的「源非法」与「目标非法」两条都要拒绝；
//   - `ListDirNames`/`ListDirWithMD5` 的**内层实现能力**分支（映射键后委托 + 结果 Path 剥离 +
//     错误上抛）；内层未实现时回落 ListDir 已由既有用例覆盖；
//   - `InvalidateCachedObject` 映射键后委托、非法键拒绝；底层无缓存能力时 no-op；
//   - `Inner()` 暴露被包装 FS。

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// fullRecorder 在 ownerRecorder 基础上再实现 NameLister / MD5Lister / CacheInvalidator
// （用于覆盖 ownerFS 的「内层有该能力」分支）。
type fullRecorder struct {
	*ownerRecorder
	listErr   error
	invalidOf []string
}

func (f *fullRecorder) ListDirNames(_ context.Context, p string) ([]syncpkg.Entry, error) {
	f.keys = append(f.keys, p)
	if f.listErr != nil {
		return nil, f.listErr
	}
	return []syncpkg.Entry{{Name: "a.txt", Path: p + "/a.txt", Size: 3}}, nil
}

func (f *fullRecorder) ListDirWithMD5(_ context.Context, p string) ([]syncpkg.Entry, error) {
	f.keys = append(f.keys, p)
	if f.listErr != nil {
		return nil, f.listErr
	}
	return []syncpkg.Entry{{Name: "a.txt", Path: p + "/a.txt", Size: 3, Checksum: "d41d8cd98f00b204e9800998ecf8427e", ChecksumType: "md5"}}, nil
}

func (f *fullRecorder) InvalidateCachedObject(_ context.Context, rel string) error {
	f.keys = append(f.keys, rel)
	f.invalidOf = append(f.invalidOf, rel)
	return nil
}

// newFullOwnerFS 构造 ownerFS（alice + sub=vault）并返回内层记录器。
func newFullOwnerFS(t *testing.T) (*ownerFS, *fullRecorder) {
	t.Helper()
	rec := &fullRecorder{ownerRecorder: &ownerRecorder{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}}
	return &ownerFS{FS: rec, owner: "alice", sub: "vault", vol: "enc"}, rec
}

// badOwnerKeys 是 ownerFS 必须拒绝的键集合（各自触发不同的 key() 失败原因）。
var badOwnerKeys = []string{
	"",                     // 空
	"alice",                // 只有 owner 段（缺 bucket）
	"bob/user/a.txt",       // owner 不符
	"alice/notabucket/a",   // 非保留桶（不在封印足迹内）
	"alice/user/../escape", // 非法段
}

// TestOwnerFS_AllKeyedMethodsFailClosedOnBadKey：每个取键方法遇非法键都报错且**不调内层**。
func TestOwnerFS_AllKeyedMethodsFailClosedOnBadKey(t *testing.T) {
	t.Parallel()
	o, rec := newFullOwnerFS(t)
	ctx := context.Background()
	valid := "alice/user/a.txt"

	for _, bad := range badOwnerKeys {
		cases := []struct {
			name string
			call func() error
		}{
			{"ListDir", func() error { _, err := o.ListDir(ctx, bad); return err }},
			{"ListDirNames", func() error { _, err := o.ListDirNames(ctx, bad); return err }},
			{"ListDirWithMD5", func() error { _, err := o.ListDirWithMD5(ctx, bad); return err }},
			{"Stat", func() error { _, err := o.Stat(ctx, bad); return err }},
			{"SourceStat", func() error { _, err := o.SourceStat(ctx, bad); return err }},
			{"OpenRead", func() error { _, err := o.OpenRead(ctx, bad); return err }},
			{"WriteFile", func() error {
				return o.WriteFile(ctx, syncpkg.LogicalKey{}, bad, strings.NewReader("x"), 1, 0)
			}},
			{"MakeDir", func() error { return o.MakeDir(ctx, bad) }},
			{"Delete", func() error { return o.Delete(ctx, bad) }},
			{"Rename(源非法)", func() error { return o.Rename(ctx, bad, valid) }},
			{"Rename(目标非法)", func() error { return o.Rename(ctx, valid, bad) }},
			{"OpenRangeRead", func() error { _, err := o.OpenRangeRead(ctx, bad, 0, 1); return err }},
			{"FileMeta", func() error { _, err := o.FileMeta(ctx, bad); return err }},
			{"ChecksumAndSize", func() error { _, _, err := o.ChecksumAndSize(ctx, bad); return err }},
			{"WriteIfAbsent", func() error {
				_, err := o.WriteIfAbsent(ctx, bad, strings.NewReader("x"), 1, 0)
				return err
			}},
			{"Move(源非法)", func() error { return o.Move(ctx, bad, valid) }},
			{"Move(目标非法)", func() error { return o.Move(ctx, valid, bad) }},
			{"Copy(源非法)", func() error { return o.Copy(ctx, bad, valid) }},
			{"Copy(目标非法)", func() error { return o.Copy(ctx, valid, bad) }},
			{"Link(源非法)", func() error { return o.Link(ctx, bad, valid) }},
			{"Link(目标非法)", func() error { return o.Link(ctx, valid, bad) }},
			{"WriteFromStagedPath", func() error { return o.WriteFromStagedPath(ctx, bad, "/tmp/staged", 1, 0) }},
			{"ReserveSpace", func() error { return o.ReserveSpace(ctx, bad, 1) }},
			{"RegisterMeta", func() error {
				return o.RegisterMeta(ctx, bad, 1, strings.Repeat("a", 64), 0, nil)
			}},
			{"UpdateMetaExtra", func() error { return o.UpdateMetaExtra(ctx, bad, map[string]any{"k": "v"}) }},
			{"DirectURL", func() error { _, _, err := o.DirectURL(ctx, bad); return err }},
			{"InvalidateCachedObject", func() error { return o.InvalidateCachedObject(ctx, bad) }},
		}
		for _, c := range cases {
			if err := c.call(); err == nil {
				t.Errorf("键 %q 的 %s 必须报错（fail-closed）", bad, c.name)
			}
		}
		if len(rec.keys) != 0 || len(rec.invalidOf) != 0 {
			t.Fatalf("非法键不得触达内层 FS（键 %q 后记录到 %v / %v）", bad, rec.keys, rec.invalidOf)
		}
	}
}

// TestOwnerFS_ListDirNamesAndMD5UseInnerCapability：内层实现能力时映射键后委托、
// 结果 Path 剥离回调用方键空间、错误原样上抛。
func TestOwnerFS_ListDirNamesAndMD5UseInnerCapability(t *testing.T) {
	t.Parallel()
	o, rec := newFullOwnerFS(t)
	ctx := context.Background()
	const valid = "alice/user"

	// NameLister 命中：内层收到映射后的键，结果 Path 被 strip 回调用方视图。
	entries, err := o.ListDirNames(ctx, valid)
	if err != nil {
		t.Fatalf("ListDirNames: %v", err)
	}
	if rec.last() != "alice/user/vault" {
		t.Fatalf("ListDirNames 应传映射后的键 alice/user/vault，got %q", rec.last())
	}
	if len(entries) != 1 || entries[0].Path != "alice/user/a.txt" {
		t.Fatalf("ListDirNames 结果 Path 应剥离回调用方键空间，got %+v", entries)
	}

	// MD5Lister 命中：同上，且 MD5 透传。
	entries, err = o.ListDirWithMD5(ctx, valid)
	if err != nil {
		t.Fatalf("ListDirWithMD5: %v", err)
	}
	if rec.last() != "alice/user/vault" {
		t.Fatalf("ListDirWithMD5 应传映射后的键，got %q", rec.last())
	}
	if len(entries) != 1 || entries[0].Path != "alice/user/a.txt" || entries[0].Checksum == "" {
		t.Fatalf("ListDirWithMD5 结果不符: %+v", entries)
	}

	// 内层错误原样上抛（不被吞成空列表）。
	rec.listErr = errors.New("列举失败")
	if _, err := o.ListDirNames(ctx, valid); !errors.Is(err, rec.listErr) {
		t.Fatalf("ListDirNames 应上抛内层错误，got %v", err)
	}
	if _, err := o.ListDirWithMD5(ctx, valid); !errors.Is(err, rec.listErr) {
		t.Fatalf("ListDirWithMD5 应上抛内层错误，got %v", err)
	}
}

// TestOwnerFS_InvalidateCachedObjectForwarding：映射键后委托；底层无能力 ⇒ no-op。
func TestOwnerFS_InvalidateCachedObjectForwarding(t *testing.T) {
	t.Parallel()
	o, rec := newFullOwnerFS(t)
	ctx := context.Background()
	if err := o.InvalidateCachedObject(ctx, "alice/user/a.txt"); err != nil {
		t.Fatalf("InvalidateCachedObject: %v", err)
	}
	if len(rec.invalidOf) != 1 || rec.invalidOf[0] != "alice/user/vault/a.txt" {
		t.Fatalf("应映射键后委托，got %v", rec.invalidOf)
	}

	// 底层无 CacheInvalidator ⇒ no-op（nil 错误，不阻断读路径）。
	plain := &ownerFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), owner: "alice", vol: "v", sub: "s"}
	if err := plain.InvalidateCachedObject(ctx, "alice/user/a.txt"); err != nil {
		t.Fatalf("底层无缓存能力应 no-op，got %v", err)
	}
}

// TestOwnerFS_InnerAndStripEdge：Inner 暴露被包装 FS；strip 对不在足迹/短于子目录的键原样返回。
func TestOwnerFS_InnerAndStripEdge(t *testing.T) {
	t.Parallel()
	o, rec := newFullOwnerFS(t)
	if o.Inner() != rec {
		t.Fatal("Inner 应返回被包装的 FS")
	}
	// 不在足迹的键（他不 owner / 非保留桶）⇒ 原样返回（不误剥离）。
	for _, k := range []string{"bob/user/a.txt", "alice/notabucket/a", "/x"} {
		if got := o.strip(k); got != k {
			t.Errorf("strip(%q) 应原样返回，got %q", k, got)
		}
	}
	// 路径段数不足以匹配 sub（sub=vault）⇒ 原样返回。
	if got := o.strip("alice/user"); got != "alice/user" {
		t.Errorf("strip 短路径应原样返回，got %q", got)
	}
	// sub 不匹配 ⇒ 原样返回。
	if got := o.strip("alice/user/other/a.txt"); got != "alice/user/other/a.txt" {
		t.Errorf("strip 子目录不匹配应原样返回，got %q", got)
	}
	// 正常剥离。
	if got := o.strip("/alice/user/vault/dir/a.txt"); got != "alice/user/dir/a.txt" {
		t.Errorf("strip 正常剥离不符: %q", got)
	}
	// entry(nil) 安全。
	if o.entry(nil) != nil {
		t.Error("entry(nil) 应返回 nil")
	}
	var _ io.Reader = strings.NewReader("")
}
