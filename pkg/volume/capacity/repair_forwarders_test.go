// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity_test

// repair_forwarders_test.go 钉住 `capacity.Backend` 对**修复/回收/GC/审查**能力的转发
// （此前 `RunGC` / `ReclaimOrphanChunks` / `ReclaimStrayMetas` / `RepairChunksFrom*`
// / `Trace` 等全为 0 覆盖）。
//
// 为什么是**生产不可达级**缺陷（源码注释原话）：
//
//	装配层只拿得到容量包装器 ⇒ 漏转发会让 `/api/volumes/{name}/repair-chunks` **恒 501**
//	（能力生产不可达）。
//
// 也就是说：这些方法少一个 `if x, ok := b.ExternalBackend.(interface)` 分支，
// 对应 HTTP 端点就永远返回「不支持」，而**所有其它测试仍然全绿**（装配层、后端各自都没问题）。

import (
	"context"
	"errors"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// repairBackend 实现全部修复/回收/GC/审查能力，并记录调用。
type repairBackend struct {
	regFakeBackend
	calls []string
}

func (b *repairBackend) RunGC(context.Context) (int, error) {
	b.calls = append(b.calls, "RunGC")
	return 7, nil
}

func (b *repairBackend) ReclaimOrphanChunks(_ context.Context, backupDir string, dryRun bool) (registry.OrphanReclaimReport, error) {
	b.calls = append(b.calls, "ReclaimOrphanChunks:"+backupDir)
	return registry.OrphanReclaimReport{Candidates: 3, DryRun: dryRun}, nil
}

func (b *repairBackend) ReclaimStrayMetas(_ context.Context, backupDir string, dryRun bool) (registry.StrayReclaimReport, error) {
	b.calls = append(b.calls, "ReclaimStrayMetas:"+backupDir)
	return registry.StrayReclaimReport{Candidates: 4, DryRun: dryRun}, nil
}

func (b *repairBackend) RepairChunksFromParity(_ context.Context, rel, backupDir string, dryRun bool) (registry.ChunkRepairReport, error) {
	b.calls = append(b.calls, "RepairChunksFromParity:"+rel)
	return registry.ChunkRepairReport{Rel: rel, DryRun: dryRun}, nil
}

func (b *repairBackend) RepairChunksFromVolumeCopy(_ context.Context, rel, backupDir string, dryRun bool) (registry.ChunkRepairReport, error) {
	b.calls = append(b.calls, "RepairChunksFromVolumeCopy:"+rel)
	return registry.ChunkRepairReport{Rel: rel, DryRun: dryRun}, nil
}

func (b *repairBackend) RepairChunksFromURL(_ context.Context, rel, rawURL string, allowHosts []string, backupDir string, dryRun bool) (registry.ChunkRepairReport, error) {
	b.calls = append(b.calls, "RepairChunksFromURL:"+rel)
	return registry.ChunkRepairReport{Rel: rel, DryRun: dryRun}, nil
}

func (b *repairBackend) RepairChunksFromLocalSource(_ context.Context, rel, sourcePath, backupDir string, dryRun bool) (registry.ChunkRepairReport, error) {
	b.calls = append(b.calls, "RepairChunksFromLocalSource:"+rel)
	return registry.ChunkRepairReport{Rel: rel, SourcePath: sourcePath, DryRun: dryRun}, nil
}

// repairCounter 是本文件自有的最小 Counter 替身（不依赖同包其它测试文件的私有类型）。
type repairCounter struct{ used int64 }

func (c *repairCounter) TryAdd(n int64) error { c.used += n; return nil }
func (c *repairCounter) Release(n int64)      { c.used -= n }
func (c *repairCounter) Used() int64          { return c.used }
func (c *repairCounter) Capacity() int64      { return 0 }
func (c *repairCounter) Flush() error         { return nil }

// regFakeBackend 是最小 ExternalBackend 替身（FS + Close）。
type regFakeBackend struct{ fs syncpkg.FS }

func (b regFakeBackend) FS() syncpkg.FS { return b.fs }
func (b regFakeBackend) Close() error   { return nil }

// TestBackend_ForwardsRepairCapabilities 逐个断言修复/回收/GC 能力被**转发到后端**
// （而不是被包装器吞掉变成「不支持」）。
func TestBackend_ForwardsRepairCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fb := &repairBackend{fs: syncpkg.NewLocalFS(t.TempDir(), nil)}
	b := capacity.WrapBackend(fb, &repairCounter{})

	if n, err := b.RunGC(ctx); err != nil || n != 7 {
		t.Fatalf("RunGC = (%d,%v)，want (7,nil)", n, err)
	}
	if rep, err := b.ReclaimOrphanChunks(ctx, "/backup", true); err != nil || rep.Candidates != 3 || !rep.DryRun {
		t.Fatalf("ReclaimOrphanChunks = (%+v,%v)", rep, err)
	}
	if rep, err := b.ReclaimStrayMetas(ctx, "/backup", false); err != nil || rep.Candidates != 4 {
		t.Fatalf("ReclaimStrayMetas = (%+v,%v)", rep, err)
	}
	if rep, err := b.RepairChunksFromParity(ctx, "user/a", "/backup", true); err != nil || rep.Rel != "user/a" {
		t.Fatalf("RepairChunksFromParity = (%+v,%v)", rep, err)
	}
	if rep, err := b.RepairChunksFromVolumeCopy(ctx, "user/b", "/backup", true); err != nil || rep.Rel != "user/b" {
		t.Fatalf("RepairChunksFromVolumeCopy = (%+v,%v)", rep, err)
	}
	if rep, err := b.RepairChunksFromURL(ctx, "user/c", "https://example.com/c", nil, "/backup", true); err != nil || rep.Rel != "user/c" {
		t.Fatalf("RepairChunksFromURL = (%+v,%v)", rep, err)
	}
	if rep, err := b.RepairChunksFromLocalSource(ctx, "user/d", "/local/d", "/backup", true); err != nil || rep.Rel != "user/d" {
		t.Fatalf("RepairChunksFromLocalSource = (%+v,%v)", rep, err)
	}

	want := []string{"RunGC", "ReclaimOrphanChunks:/backup", "ReclaimStrayMetas:/backup",
		"RepairChunksFromParity:user/a", "RepairChunksFromVolumeCopy:user/b",
		"RepairChunksFromURL:user/c", "RepairChunksFromLocalSource:user/d"}
	if len(fb.calls) != len(want) {
		t.Fatalf("调用次数 = %d，want %d（%v）", len(fb.calls), len(want), fb.calls)
	}
	for i := range want {
		if fb.calls[i] != want[i] {
			t.Fatalf("第 %d 次调用 = %q，want %q", i, fb.calls[i], want[i])
		}
	}
}

// TestBackend_RepairUnsupportedWhenInnerLacksCapability 锁定：后端不支持 ⇒ `ErrUnsupported`
// （调用方据此回 501，而不是「成功但什么都没做」）。
func TestBackend_RepairUnsupportedWhenInnerLacksCapability(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := capacity.WrapBackend(regFakeBackend{fs: syncpkg.NewLocalFS(t.TempDir(), nil)}, &repairCounter{})

	if _, err := b.RunGC(ctx); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("RunGC 不支持应 ErrUnsupported，got %v", err)
	}
	if _, err := b.ReclaimOrphanChunks(ctx, "", true); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("ReclaimOrphanChunks 不支持应 ErrUnsupported，got %v", err)
	}
	if _, err := b.ReclaimStrayMetas(ctx, "", true); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("ReclaimStrayMetas 不支持应 ErrUnsupported，got %v", err)
	}
	if _, err := b.RepairChunksFromParity(ctx, "r", "", true); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("RepairChunksFromParity 不支持应 ErrUnsupported，got %v", err)
	}
	if _, err := b.RepairChunksFromVolumeCopy(ctx, "r", "", true); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("RepairChunksFromVolumeCopy 不支持应 ErrUnsupported，got %v", err)
	}
	if _, err := b.RepairChunksFromURL(ctx, "r", "https://example.com/x", nil, "", true); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("RepairChunksFromURL 不支持应 ErrUnsupported，got %v", err)
	}
	if _, err := b.RepairChunksFromLocalSource(ctx, "r", "/src", "", true); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("RepairChunksFromLocalSource 不支持应 ErrUnsupported，got %v", err)
	}
}

// TestCapacityFS_ForwardsInspectAndCacheCapabilities 锁定 FS 层的审查/缓存能力转发
// （漏转发 ⇒ `volume trace` 显示「不支持」、缓存损坏无法自愈）。
func TestCapacityFS_ForwardsInspectAndCacheCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := &inspectRecorder{LocalFS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	f := capacity.Wrap(inner, &repairCounter{})

	if _, err := f.Trace(ctx, "user/a", syncpkg.InspectMode(0)); err != nil {
		t.Fatalf("Trace: %v", err)
	}
	if _, err := f.Explain(ctx, "user/a", syncpkg.InspectMode(0)); err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if _, err := f.TraceTree(ctx, "user", 2, syncpkg.InspectMode(0)); err != nil {
		t.Fatalf("TraceTree: %v", err)
	}
	if _, err := f.CleanupStaleDirMeta(ctx, "ctr"); err != nil {
		t.Fatalf("CleanupStaleDirMeta: %v", err)
	}
	if err := f.InvalidateCachedObject(ctx, "user/a"); err != nil {
		t.Fatalf("InvalidateCachedObject: %v", err)
	}
	if got := f.LookupByChecksum("sum"); len(got) != 1 {
		t.Fatalf("LookupByChecksum = %v", got)
	}
	if rep, err := f.OrphanChunks(ctx); err != nil || rep.Containers != 2 {
		t.Fatalf("OrphanChunks = (%+v,%v)", rep, err)
	}
	if rep, err := f.AuditMeta(ctx); err != nil || rep.Containers != 3 {
		t.Fatalf("AuditMeta = (%+v,%v)", rep, err)
	}

	want := []string{"Trace:user/a", "Explain:user/a", "TraceTree:user", "CleanupStaleDirMeta:ctr",
		"InvalidateCachedObject:user/a", "LookupByChecksum:sum", "OrphanChunks", "AuditMeta"}
	if len(inner.calls) != len(want) {
		t.Fatalf("调用次数 = %d，want %d（%v）", len(inner.calls), len(want), inner.calls)
	}
	for i := range want {
		if inner.calls[i] != want[i] {
			t.Fatalf("第 %d 次调用 = %q，want %q", i, inner.calls[i], want[i])
		}
	}
}

// inspectRecorder 实现审查/缓存能力并记录调用。
type inspectRecorder struct {
	*syncpkg.LocalFS
	calls []string
}

func (r *inspectRecorder) Trace(_ context.Context, rel string, _ syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	r.calls = append(r.calls, "Trace:"+rel)
	return &syncpkg.PathTrace{}, nil
}

func (r *inspectRecorder) Explain(_ context.Context, rel string, _ syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	r.calls = append(r.calls, "Explain:"+rel)
	return &syncpkg.RealExplanation{}, nil
}

func (r *inspectRecorder) TraceTree(_ context.Context, rel string, _ int, _ syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	r.calls = append(r.calls, "TraceTree:"+rel)
	return &syncpkg.PathTrace{}, nil
}

func (r *inspectRecorder) CleanupStaleDirMeta(_ context.Context, container string) (int, error) {
	r.calls = append(r.calls, "CleanupStaleDirMeta:"+container)
	return 1, nil
}

func (r *inspectRecorder) InvalidateCachedObject(_ context.Context, rel string) error {
	r.calls = append(r.calls, "InvalidateCachedObject:"+rel)
	return nil
}

func (r *inspectRecorder) LookupByChecksum(sum string) []string {
	r.calls = append(r.calls, "LookupByChecksum:"+sum)
	return []string{sum}
}

func (r *inspectRecorder) OrphanChunks(context.Context) (syncpkg.OrphanReport, error) {
	r.calls = append(r.calls, "OrphanChunks")
	return syncpkg.OrphanReport{Containers: 2}, nil
}

func (r *inspectRecorder) AuditMeta(context.Context) (syncpkg.MetaAuditReport, error) {
	r.calls = append(r.calls, "AuditMeta")
	return syncpkg.MetaAuditReport{Containers: 3}, nil
}
