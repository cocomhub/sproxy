// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dav

// meta_forward_caps_gaps_test.go 补齐 davMetaFS 尚未被调用的可选能力转发：
//   - 内层未实现（noOptFS）时各能力的哨兵/回落语义（ErrUnsupported / nil / 回落 Stat/ListDir）；
//   - 内层实现（capForwardFS）时逐个方法把调用转发到内层（不只是编译期断言存在）。

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// capForwardFS 同时实现全部被转发的能力，返回非零哨兵值以证明委托命中。
type capForwardFS struct{ *syncpkg.LocalFS }

func (capForwardFS) SourceStat(context.Context, string) (*syncpkg.Entry, error) {
	return &syncpkg.Entry{Name: "from-source-stat"}, nil
}

func (capForwardFS) ChecksumAndSize(context.Context, string) (string, int64, error) {
	return "sum-value", 77, nil
}

func (capForwardFS) VerifyMany(context.Context, []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	return []syncpkg.VerifyResult{{}}
}

func (capForwardFS) RapidRefresh(context.Context, syncpkg.VerifyItem) (bool, error) {
	return true, nil
}

func (capForwardFS) Trace(context.Context, string, syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	return &syncpkg.PathTrace{Rel: "trace-rel"}, nil
}

func (capForwardFS) Explain(context.Context, string, syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	return &syncpkg.RealExplanation{}, nil
}

func (capForwardFS) TraceTree(context.Context, string, int, syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	return &syncpkg.PathTrace{Rel: "trace-tree"}, nil
}

func (capForwardFS) CleanupStaleDirMeta(context.Context, string) (int, error) {
	return 5, nil
}

func (capForwardFS) InvalidateCachedObject(context.Context, string) error { return nil }

func (capForwardFS) LookupByChecksum(string) []string { return []string{"found/path"} }

func (capForwardFS) OrphanChunks(context.Context) (syncpkg.OrphanReport, error) {
	return syncpkg.OrphanReport{}, nil
}

func (capForwardFS) AuditMeta(context.Context) (syncpkg.MetaAuditReport, error) {
	return syncpkg.MetaAuditReport{}, nil
}

func (capForwardFS) ListDirWithMD5(context.Context, string) ([]syncpkg.Entry, error) {
	return []syncpkg.Entry{{Name: "md5-entry"}}, nil
}

// TestDavMetaFS_ForwardCapabilities_Unsupported 锁定内层无能力时的哨兵/回落语义：
// 不支持的能力一律返回显式 ErrUnsupported / nil（绝不伪装成空结果或 panic）。
func TestDavMetaFS_ForwardCapabilities_Unsupported(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha"), 0o600); err != nil {
		t.Fatal(err)
	}
	inner := noOptFS{FS: syncpkg.NewLocalFS(filepath.ToSlash(dir), testLogger())}
	d := &davMetaFS{FS: inner}
	ctx := context.Background()

	// 回落 Stat（SourceStat 未实现时保留本层 Stat）。LocalFS 的 Stat 需要条目存在。
	e, err := d.SourceStat(ctx, "a.txt")
	if err != nil || e == nil || e.Name != "a.txt" {
		t.Fatalf("SourceStat 回落 Stat 失败: entry=%+v err=%v", e, err)
	}

	if _, _, cerr := d.ChecksumAndSize(ctx, "a.txt"); !errors.Is(cerr, syncpkg.ErrUnsupported) {
		t.Fatalf("ChecksumAndSize 未实现应 ErrUnsupported，got %v", cerr)
	}
	if got := d.VerifyMany(ctx, []syncpkg.VerifyItem{{Key: "a.txt"}}); got != nil {
		t.Fatalf("VerifyMany 未实现应返回 nil（无法判定，不得当 mismatch），got %+v", got)
	}
	if ok, rerr := d.RapidRefresh(ctx, syncpkg.VerifyItem{Key: "a.txt"}); ok || !errors.Is(rerr, syncpkg.ErrUnsupported) {
		t.Fatalf("RapidRefresh 未实现应 false+ErrUnsupported，got %v/%v", ok, rerr)
	}
	if tr, terr := d.Trace(ctx, "a.txt", syncpkg.InspectIndex); tr != nil || !errors.Is(terr, syncpkg.ErrUnsupported) {
		t.Fatalf("Trace 未实现应 nil+ErrUnsupported，got %v/%v", tr, terr)
	}
	if ex, eerr := d.Explain(ctx, "a.txt", syncpkg.InspectIndex); ex != nil || !errors.Is(eerr, syncpkg.ErrUnsupported) {
		t.Fatalf("Explain 未实现应 nil+ErrUnsupported，got %v/%v", ex, eerr)
	}
	if tt, terr := d.TraceTree(ctx, "a.txt", 1, syncpkg.InspectIndex); tt != nil || !errors.Is(terr, syncpkg.ErrUnsupported) {
		t.Fatalf("TraceTree 未实现应 nil+ErrUnsupported，got %v/%v", tt, terr)
	}
	if n, cerr := d.CleanupStaleDirMeta(ctx, "container"); n != 0 || !errors.Is(cerr, syncpkg.ErrUnsupported) {
		t.Fatalf("CleanupStaleDirMeta 未实现应 0+ErrUnsupported，got %d/%v", n, cerr)
	}
	if ierr := d.InvalidateCachedObject(ctx, "a.txt"); ierr != nil {
		t.Fatalf("InvalidateCachedObject 未实现应 no-op nil，got %v", ierr)
	}
	if got := d.LookupByChecksum("sum"); got != nil {
		t.Fatalf("LookupByChecksum 未实现应 nil，got %v", got)
	}
	if _, oerr := d.OrphanChunks(ctx); !errors.Is(oerr, syncpkg.ErrUnsupported) {
		t.Fatalf("OrphanChunks 未实现应 ErrUnsupported，got %v", oerr)
	}
	if _, aerr := d.AuditMeta(ctx); !errors.Is(aerr, syncpkg.ErrUnsupported) {
		t.Fatalf("AuditMeta 未实现应 ErrUnsupported，got %v", aerr)
	}
	entries, lerr := d.ListDirWithMD5(ctx, "")
	if lerr != nil || len(entries) != 1 || entries[0].Name != "a.txt" {
		t.Fatalf("ListDirWithMD5 未实现应回落 ListDir，got %+v err=%v", entries, lerr)
	}
}

// TestDavMetaFS_ForwardCapabilities_Delegates 锁定内层实现能力时各方法真的转发到内层。
func TestDavMetaFS_ForwardCapabilities_Delegates(t *testing.T) {
	t.Parallel()
	inner := capForwardFS{LocalFS: syncpkg.NewLocalFS(t.TempDir(), testLogger())}
	d := &davMetaFS{FS: inner}
	ctx := context.Background()

	e, err := d.SourceStat(ctx, "missing")
	if err != nil || e == nil || e.Name != "from-source-stat" {
		t.Fatalf("SourceStat 应转发内层，got %+v err=%v", e, err)
	}
	if sum, size, cerr := d.ChecksumAndSize(ctx, "r"); cerr != nil || sum != "sum-value" || size != 77 {
		t.Fatalf("ChecksumAndSize 应转发内层，got %q/%d/%v", sum, size, cerr)
	}
	if got := d.VerifyMany(ctx, []syncpkg.VerifyItem{{Key: "r"}}); len(got) != 1 {
		t.Fatalf("VerifyMany 应转发内层，got %+v", got)
	}
	if ok, rerr := d.RapidRefresh(ctx, syncpkg.VerifyItem{Key: "r"}); !ok || rerr != nil {
		t.Fatalf("RapidRefresh 应转发内层，got %v/%v", ok, rerr)
	}
	if tr, terr := d.Trace(ctx, "r", syncpkg.InspectIndex); terr != nil || tr == nil || tr.Rel != "trace-rel" {
		t.Fatalf("Trace 应转发内层，got %+v/%v", tr, terr)
	}
	if ex, eerr := d.Explain(ctx, "r", syncpkg.InspectIndex); eerr != nil || ex == nil {
		t.Fatalf("Explain 应转发内层，got %+v/%v", ex, eerr)
	}
	if tt, terr := d.TraceTree(ctx, "r", 2, syncpkg.InspectIndex); terr != nil || tt == nil || tt.Rel != "trace-tree" {
		t.Fatalf("TraceTree 应转发内层，got %+v/%v", tt, terr)
	}
	if n, cerr := d.CleanupStaleDirMeta(ctx, "c"); cerr != nil || n != 5 {
		t.Fatalf("CleanupStaleDirMeta 应转发内层，got %d/%v", n, cerr)
	}
	if ierr := d.InvalidateCachedObject(ctx, "r"); ierr != nil {
		t.Fatalf("InvalidateCachedObject 应转发内层，got %v", ierr)
	}
	if got := d.LookupByChecksum("sum"); len(got) != 1 || got[0] != "found/path" {
		t.Fatalf("LookupByChecksum 应转发内层，got %v", got)
	}
	if _, oerr := d.OrphanChunks(ctx); oerr != nil {
		t.Fatalf("OrphanChunks 应转发内层，got %v", oerr)
	}
	if _, aerr := d.AuditMeta(ctx); aerr != nil {
		t.Fatalf("AuditMeta 应转发内层，got %v", aerr)
	}
	entries, lerr := d.ListDirWithMD5(ctx, "dir")
	if lerr != nil || len(entries) != 1 || entries[0].Name != "md5-entry" {
		t.Fatalf("ListDirWithMD5 应转发内层，got %+v err=%v", entries, lerr)
	}
}
