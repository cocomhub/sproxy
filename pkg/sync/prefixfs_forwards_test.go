// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// prefixfs_forwards_test.go 钉住 PrefixFS 的**键映射 + 能力转发**（能力矩阵 R21/R24 的运行时对侧）：
// 枚举/转发时漏加前缀或漏剥前缀 ⇒ 调用方看到的键空间与源不一致（越权/幽灵目录/找不到）。
// 这些转发此前多数 0 覆盖（只在别的包被间接用到或在真机上才走到）。

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

// recBaseFS 只实现 FS 基础面，并把每次调用的「映射后键」记进 calls。
type recBaseFS struct {
	FS
	calls []string
	err   error // 非 nil 时要求所有调用返回它（用于验证错误不被吞）
}

func (r *recBaseFS) record(op, key string) {
	r.calls = append(r.calls, op+":"+key)
}

func (r *recBaseFS) ListDir(_ context.Context, path string) ([]Entry, error) {
	r.record("ListDir", path)
	if r.err != nil {
		return nil, r.err
	}
	return []Entry{{Path: path + "/a.txt", Name: "a.txt"}}, nil
}

func (r *recBaseFS) Stat(_ context.Context, path string) (*Entry, error) {
	r.record("Stat", path)
	if r.err != nil {
		return nil, r.err
	}
	return &Entry{Path: path, Name: "x"}, nil
}

func (r *recBaseFS) OpenRead(_ context.Context, path string) (io.ReadCloser, error) {
	r.record("OpenRead", path)
	if r.err != nil {
		return nil, r.err
	}
	return io.NopCloser(strings.NewReader("data")), nil
}

func (r *recBaseFS) WriteFile(_ context.Context, _ LogicalKey, path string, _ io.Reader, _, _ int64) error {
	r.record("WriteFile", path)
	return r.err
}

func (r *recBaseFS) Rename(_ context.Context, from, to string) error {
	r.record("Rename", from+"->"+to)
	return r.err
}

func (r *recBaseFS) Delete(_ context.Context, path string) error {
	r.record("Delete", path)
	return r.err
}

func (r *recBaseFS) MakeDir(_ context.Context, path string) error {
	r.record("MakeDir", path)
	return r.err
}

// recCapFS 在基础面之上实现可选能力（MD5 列举 / SourceStat / 旁路 Extra / presign 登记 /
// staging 路径复用），用来验证 PrefixFS 的转发确实**走内层能力而不是回落**。
type recCapFS struct {
	recBaseFS
	md5     []Entry
	srcStat *Entry
	srcErr  error
}

func (r *recCapFS) ListDirWithMD5(_ context.Context, path string) ([]Entry, error) {
	r.record("ListDirWithMD5", path)
	return r.md5, r.err
}

func (r *recCapFS) SourceStat(_ context.Context, path string) (*Entry, error) {
	r.record("SourceStat", path)
	return r.srcStat, r.srcErr
}

func (r *recCapFS) UpdateMetaExtra(_ context.Context, rel string, _ map[string]any) error {
	r.record("UpdateMetaExtra", rel)
	return r.err
}

func (r *recCapFS) RegisterMeta(_ context.Context, rel string, _ int64, _ string, _ int64, _ map[string]any) error {
	r.record("RegisterMeta", rel)
	return r.err
}

func (r *recCapFS) WriteFromStagedPath(_ context.Context, relPath, stagedPath string, _, _ int64) error {
	r.record("WriteFromStagedPath", relPath+"|"+stagedPath)
	return r.err
}

// compressListless 校验 PrefixFS 的最基本键映射：读/写/删/改名/建目录两端都加前缀。
func TestPrefixFSForwards_KeyMapping(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := &recBaseFS{}
	pf := NewPrefixFS(base, "alice/user/")

	if _, err := pf.OpenRead(ctx, "docs/a.txt"); err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	if err := pf.Rename(ctx, "a.txt", "b.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if err := pf.Delete(ctx, "a.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := pf.MakeDir(ctx, "sub"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	want := []string{
		"OpenRead:alice/user/docs/a.txt",
		"Rename:alice/user/a.txt->alice/user/b.txt",
		"Delete:alice/user/a.txt",
		"MakeDir:alice/user/sub",
	}
	if strings.Join(base.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("键映射不符:\n got  %v\n want %v", base.calls, want)
	}
}

// TestPrefixFSForwards_ListDirWithMD5 锁定 MD5 列举转发：
// 底层支持 ⇒ 走能力并**剥回前缀**；不支持 ⇒ 回落到 ListDir（同样剥回前缀）。
func TestPrefixFSForwards_ListDirWithMD5(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cap1 := &recCapFS{md5: []Entry{{Path: "alice/user/real.txt", Name: "real.txt", Checksum: "abc", ChecksumType: "md5", ChecksumUnreliable: true}}}
	es, err := NewPrefixFS(cap1, "alice/user/").ListDirWithMD5(ctx, "")
	if err != nil {
		t.Fatalf("ListDirWithMD5: %v", err)
	}
	if len(es) != 1 || es[0].Path != "real.txt" || es[0].Checksum != "abc" || !es[0].ChecksumUnreliable {
		t.Fatalf("应转发内层 MD5 列举并剥回前缀: %+v", es)
	}
	if got := cap1.calls[0]; got != "ListDirWithMD5:alice/user" {
		t.Fatalf("根目录应映射为去尾斜杠前缀，got %q", got)
	}

	// 底层无 MD5 能力 ⇒ 回落 ListDir（不得返回 ErrUnsupported：清单仍需给出）。
	base := &recBaseFS{}
	es2, err2 := NewPrefixFS(base, "alice/user/").ListDirWithMD5(ctx, "docs")
	if err2 != nil {
		t.Fatalf("回落 ListDir 失败: %v", err2)
	}
	if len(es2) != 1 || es2[0].Path != "docs/a.txt" {
		t.Fatalf("回落结果应剥回前缀: %+v", es2)
	}
	if got := base.calls[0]; got != "ListDir:alice/user/docs" {
		t.Fatalf("回落应加前缀调用 ListDir，got %q", got)
	}
}

// TestPrefixFSForwards_SourceStat 锁定 SourceStat 转发：
// 底层支持 ⇒ 调内层 SourceStat（键加前缀）；不支持 ⇒ 回落 Stat；视图根空路径在
// 「缺失」时合成目录（与 Stat 同口径，首次 pull 需要）。
func TestPrefixFSForwards_SourceStat(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cap1 := &recCapFS{srcStat: &Entry{Path: "alice/user/real", Name: "real", Size: 3}}
	e, err := NewPrefixFS(cap1, "alice/user/").SourceStat(ctx, "real")
	if err != nil || e == nil || e.Path != "real" || e.Size != 3 {
		t.Fatalf("应转发内层 SourceStat 并剥回前缀: %+v / %v", e, err)
	}
	if cap1.calls[0] != "SourceStat:alice/user/real" {
		t.Fatalf("SourceStat 键映射不符: %q", cap1.calls[0])
	}

	// 内层 SourceStat 回报缺失 + 视图根 ⇒ 合成空目录（不报「源路径不存在」）。
	missing := &recCapFS{srcErr: os.ErrNotExist}
	rootE, rerr := NewPrefixFS(missing, "alice/user/").SourceStat(ctx, "")
	if rerr != nil || rootE == nil || !rootE.IsDir || rootE.Path != "" {
		t.Fatalf("视图根缺失应合成空目录: %+v / %v", rootE, rerr)
	}

	// 底层无能力 ⇒ 回落 Stat（键加前缀）。
	base := &recBaseFS{}
	e2, err2 := NewPrefixFS(base, "alice/user/").SourceStat(ctx, "docs/a")
	if err2 != nil || e2 == nil || e2.Path != "docs/a" {
		t.Fatalf("回落 Stat 失败: %+v / %v", e2, err2)
	}
	if base.calls[0] != "Stat:alice/user/docs/a" {
		t.Fatalf("回落 Stat 应加前缀: %q", base.calls[0])
	}
}

// TestPrefixFSForwards_MetaAndStaging 锁定旁路能力转发：
// UpdateMetaExtra / RegisterMeta / WriteFromStagedPath 键加前缀委托内层；
// 内层不支持 ⇒ **ErrUnsupported**（不得伪装成功，否则 meta 标记静默丢失）。
func TestPrefixFSForwards_MetaAndStaging(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cap1 := &recCapFS{}
	pf := NewPrefixFS(cap1, "alice/user/")
	if err := pf.UpdateMetaExtra(ctx, "a.txt", map[string]any{"k": "v"}); err != nil {
		t.Fatalf("UpdateMetaExtra: %v", err)
	}
	if err := pf.RegisterMeta(ctx, "a.txt", 3, strings.Repeat("a", 64), 0, nil); err != nil {
		t.Fatalf("RegisterMeta: %v", err)
	}
	if err := pf.WriteFromStagedPath(ctx, "a.txt", "/tmp/staged", 3, 0); err != nil {
		t.Fatalf("WriteFromStagedPath: %v", err)
	}
	want := []string{
		"UpdateMetaExtra:alice/user/a.txt",
		"RegisterMeta:alice/user/a.txt",
		"WriteFromStagedPath:alice/user/a.txt|/tmp/staged",
	}
	if strings.Join(cap1.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("转发键映射不符:\n got  %v\n want %v", cap1.calls, want)
	}

	plain := NewPrefixFS(&recBaseFS{}, "alice/user/")
	if err := plain.UpdateMetaExtra(ctx, "a.txt", nil); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("底层无能力时 UpdateMetaExtra 应 ErrUnsupported，got %v", err)
	}
	if err := plain.RegisterMeta(ctx, "a.txt", 1, "x", 0, nil); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("底层无能力时 RegisterMeta 应 ErrUnsupported，got %v", err)
	}
	if err := plain.WriteFromStagedPath(ctx, "a.txt", "/tmp/s", 1, 0); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("底层无能力时 WriteFromStagedPath 应 ErrUnsupported，got %v", err)
	}
}
