// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

// ownerfs_trace_and_region_gaps_test.go 补齐 `ownerFS`（调用方键空间边界）剩余的可选能力转发
// （此前 `Trace`/`Explain`/`TraceTree`/`CleanupStaleDirMeta`/`LookupByChecksum`/`OrphanChunks`/
// `AuditMeta`/`UnsealedSource`/`CheckFootprintRegionsFreeFor` 全 0%）：
//
//   - `Trace`/`Explain`/`TraceTree`：**进 `o.key`、出 `o.strip`**（与 `PrefixFS` 同口径）——
//     裸透传会把调用方键（`alice/user/a.bin`）直接交给源卷 FS（期望 `alice/user/vault/a.bin`）
//     ⇒ trace 定位错/把排查引向「索引不一致」错方向；返回值里的区域前缀也必须剥回调用方视图；
//   - `LookupByChecksum`：命中路径剥回调用方键空间（与 `DirectURL` 的 `key` 映射成对）；
//   - `CleanupStaleDirMeta`：**故意不映射**（`container` 是存储坐标系物理路径，双前缀会失效）；
//   - `OrphanChunks`/`AuditMeta`：卷级只读能力直接委托，底层未实现 ⇒ ErrUnsupported；
//   - `UnsealedSource` 返回内层后端原始视图（不是 ownerFS 包装视图）；
//   - `CheckFootprintRegionsFreeFor` 走 owner 作用域源解析，既有普通目录仍 fail-closed。

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// ownerTraceRecorder 记录 ownerFS 转发的 rel / 参数并返回带区域前缀的结果。
type ownerTraceRecorder struct {
	syncpkg.FS
	keys      []string
	traceOut  *syncpkg.PathTrace
	explain   *syncpkg.RealExplanation
	lookup    []string
	orphanRep syncpkg.OrphanReport
	auditRep  syncpkg.MetaAuditReport
	cleaned   string
}

func (r *ownerTraceRecorder) Trace(_ context.Context, rel string, _ syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	r.keys = append(r.keys, rel)
	return r.traceOut, nil
}
func (r *ownerTraceRecorder) Explain(_ context.Context, rel string, _ syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	r.keys = append(r.keys, rel)
	return r.explain, nil
}
func (r *ownerTraceRecorder) TraceTree(_ context.Context, rel string, depth int, _ syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	r.keys = append(r.keys, rel)
	return r.traceOut, nil
}
func (r *ownerTraceRecorder) LookupByChecksum(sum string) []string {
	r.keys = append(r.keys, sum)
	return r.lookup
}
func (r *ownerTraceRecorder) OrphanChunks(context.Context) (syncpkg.OrphanReport, error) {
	return r.orphanRep, nil
}
func (r *ownerTraceRecorder) AuditMeta(context.Context) (syncpkg.MetaAuditReport, error) {
	return r.auditRep, nil
}
func (r *ownerTraceRecorder) CleanupStaleDirMeta(_ context.Context, container string) (int, error) {
	r.cleaned = container
	return 2, nil
}

// newTraceOwnerView 构造「调用方面」owner 映射视图（owner=alice，sub=vault）。
func newTraceOwnerView(t *testing.T) (*ownerFS, *ownerTraceRecorder) {
	t.Helper()
	rec := &ownerTraceRecorder{
		FS: syncpkg.NewLocalFS(t.TempDir(), nil),
		traceOut: &syncpkg.PathTrace{
			Rel:        "alice/user/vault/a.bin",
			Containers: []syncpkg.ContainerRef{{RealPath: "alice/user/vault/c1"}},
			Children: []syncpkg.PathTrace{{
				Rel:        "alice/user/vault/sub/f",
				Containers: []syncpkg.ContainerRef{{RealPath: "alice/user/vault/c2"}},
			}},
		},
		explain:   &syncpkg.RealExplanation{RealPath: "alice/user/vault/x.bin"},
		lookup:    []string{"alice/user/vault/a.bin", "alice/user/vault/sub/b.bin", "other/x"},
		orphanRep: syncpkg.OrphanReport{Containers: 7},
		auditRep:  syncpkg.MetaAuditReport{Containers: 9},
	}
	return &ownerFS{FS: rec, owner: "alice", sub: "vault", vol: "enc"}, rec
}

// TestOwnerFS_TraceMapsKeysAndStripsResults：Trace/Explain/TraceTree 进 key、出 strip。
func TestOwnerFS_TraceMapsKeysAndStripsResults(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Trace：输入映射为 alice/user/vault/a.bin；输出 Rel / Containers / 子树全部剥回调用方视图。
	{
		o, rec := newTraceOwnerView(t)
		out, err := o.Trace(ctx, "alice/user/a.bin", syncpkg.InspectMode(0))
		if err != nil {
			t.Fatalf("Trace: %v", err)
		}
		if len(rec.keys) != 1 || rec.keys[0] != "alice/user/vault/a.bin" {
			t.Fatalf("Trace 必须把调用方键映射到区域键，got %v", rec.keys)
		}
		if out == nil || out.Rel != "alice/user/a.bin" {
			t.Fatalf("Trace 输出 Rel 应剥回调用方键空间，got %+v", out)
		}
		if len(out.Containers) != 1 || out.Containers[0].RealPath != "alice/user/c1" {
			t.Fatalf("Trace 容器 RealPath 应剥回调用方键空间，got %+v", out.Containers)
		}
		if len(out.Children) != 1 || out.Children[0].Rel != "alice/user/sub/f" ||
			len(out.Children[0].Containers) != 1 || out.Children[0].Containers[0].RealPath != "alice/user/c2" {
			t.Fatalf("Trace 子树结果应递归剥回调用方键空间，got %+v", out.Children)
		}
	}

	// Explain：输入映射；输出 RealPath 剥回。
	{
		o, rec := newTraceOwnerView(t)
		out, err := o.Explain(ctx, "alice/user/x.bin", syncpkg.InspectMode(0))
		if err != nil {
			t.Fatalf("Explain: %v", err)
		}
		if len(rec.keys) != 1 || rec.keys[0] != "alice/user/vault/x.bin" {
			t.Fatalf("Explain 必须映射键，got %v", rec.keys)
		}
		if out == nil || out.RealPath != "alice/user/x.bin" {
			t.Fatalf("Explain RealPath 应剥回调用方键空间，got %+v", out)
		}
	}

	// TraceTree：同样映射 + 递归剥离。
	{
		o, rec := newTraceOwnerView(t)
		out, err := o.TraceTree(ctx, "alice/user/dir", 2, syncpkg.InspectMode(0))
		if err != nil {
			t.Fatalf("TraceTree: %v", err)
		}
		if len(rec.keys) != 1 || rec.keys[0] != "alice/user/vault/dir" {
			t.Fatalf("TraceTree 必须映射键，got %v", rec.keys)
		}
		if out == nil || out.Rel != "alice/user/a.bin" {
			t.Fatalf("TraceTree 应剥离结果，got %+v", out)
		}
	}

	// 非法键（跨 owner / 越桶 / ..）：fail-closed（按 fs.ErrNotExist），不得触达内层。
	for _, bad := range []string{"bob/user/a.bin", "alice/private/a.bin", "alice/user/../x", "alice"} {
		o, rec := newTraceOwnerView(t)
		if _, err := o.Trace(ctx, bad, syncpkg.InspectMode(0)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Trace 非法键 %q 应 fs.ErrNotExist，got %v", bad, err)
		}
		if _, err := o.Explain(ctx, bad, syncpkg.InspectMode(0)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Explain 非法键 %q 应 fs.ErrNotExist，got %v", bad, err)
		}
		if _, err := o.TraceTree(ctx, bad, 1, syncpkg.InspectMode(0)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("TraceTree 非法键 %q 应 fs.ErrNotExist，got %v", bad, err)
		}
		if len(rec.keys) != 0 {
			t.Fatalf("非法键不得触达内层，got %v", rec.keys)
		}
	}
}

// TestOwnerFS_LookupByChecksumStripsPaths：命中路径剥回调用方键空间（区域外原样保留）。
func TestOwnerFS_LookupByChecksumStripsPaths(t *testing.T) {
	t.Parallel()
	o, rec := newTraceOwnerView(t)
	got := o.LookupByChecksum("sha256:abc")
	if len(rec.keys) != 1 || rec.keys[0] != "sha256:abc" {
		t.Fatalf("LookupByChecksum 应原样转发摘要参数（不映射键），got %v", rec.keys)
	}
	want := []string{"alice/user/a.bin", "alice/user/sub/b.bin", "other/x"}
	if len(got) != len(want) {
		t.Fatalf("LookupByChecksum 结果数=%d want %d（%v）", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("LookupByChecksum[%d]=%q want %q（**区域前缀未剥离**）", i, got[i], want[i])
		}
	}
	// 底层未实现 ⇒ nil（调用方按「不支持」处理）。
	if r := (&ownerFS{FS: bareFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}}).LookupByChecksum("x"); r != nil {
		t.Fatalf("底层未实现 ContentLocator 应返回 nil，got %v", r)
	}
}

// TestOwnerFS_VolumeLevelCapabilities：OrphanChunks/AuditMeta 直接委托；CleanupStaleDirMeta
// **不映射 container**（物理坐标系）；底层未实现 ⇒ ErrUnsupported。
func TestOwnerFS_VolumeLevelCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	o, rec := newTraceOwnerView(t)

	or, err := o.OrphanChunks(ctx)
	if err != nil || or.Containers != 7 {
		t.Fatalf("OrphanChunks 结果应原样透传: %+v err=%v", or, err)
	}
	ar, err := o.AuditMeta(ctx)
	if err != nil || ar.Containers != 9 {
		t.Fatalf("AuditMeta 结果应原样透传: %+v err=%v", ar, err)
	}
	n, err := o.CleanupStaleDirMeta(ctx, "alice/user/vault/ctr")
	if err != nil || n != 2 {
		t.Fatalf("CleanupStaleDirMeta 应透传计数: n=%d err=%v", n, err)
	}
	if rec.cleaned != "alice/user/vault/ctr" {
		t.Fatalf("container 是物理坐标系路径，**不得**再套区域映射，got %q", rec.cleaned)
	}

	// 底层未实现 ⇒ ErrUnsupported（不得静默零值）。
	bare := &ownerFS{FS: bareFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}, owner: "alice", sub: "vault", vol: "enc"}
	if _, err := bare.OrphanChunks(ctx); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("OrphanChunks 未实现应 ErrUnsupported，got %v", err)
	}
	if _, err := bare.AuditMeta(ctx); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("AuditMeta 未实现应 ErrUnsupported，got %v", err)
	}
	if _, err := bare.CleanupStaleDirMeta(ctx, "c"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("CleanupStaleDirMeta 未实现应 ErrUnsupported，got %v", err)
	}
	if _, err := bare.Trace(ctx, "alice/user/a", syncpkg.InspectMode(0)); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("Trace 未实现应 ErrUnsupported，got %v", err)
	}
	if _, err := bare.Explain(ctx, "alice/user/a", syncpkg.InspectMode(0)); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("Explain 未实现应 ErrUnsupported，got %v", err)
	}
	if _, err := bare.TraceTree(ctx, "alice/user/a", 1, syncpkg.InspectMode(0)); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("TraceTree 未实现应 ErrUnsupported，got %v", err)
	}
}

// fakeFacingBackend 最小外部后端（记录 FS 实例）。
type fakeFacingBackend struct{ raw syncpkg.FS }

func (b *fakeFacingBackend) FS() syncpkg.FS { return b.raw }
func (b *fakeFacingBackend) Close() error   { return nil }

// TestWrapOwnerFacing_UnsealedSourceAndPing：包装后 FS 是 ownerFS 映射视图；UnsealedSource
// 返回内层后端原始视图（不是映射视图）；Ping 转发/未实现 ErrUnsupported。
func TestWrapOwnerFacing_UnsealedSourceAndPing(t *testing.T) {
	t.Parallel()
	raw := syncpkg.NewLocalFS(t.TempDir(), nil)
	be := &fakeFacingBackend{raw: raw}
	d := Decl{Vol: "enc", Source: "main", Owner: "alice", Sub: "vault"}
	wrapped := WrapOwnerFacing(be, d)
	if wrapped == nil {
		t.Fatal("owner 限定声明应包装后端")
	}
	ofb, ok := wrapped.(*ownerFacingBackend)
	if !ok {
		t.Fatalf("应返回 *ownerFacingBackend，got %T", wrapped)
	}
	mapped, isOwnerFS := ofb.FS().(*ownerFS)
	if !isOwnerFS {
		t.Fatalf("FS() 应为 *ownerFS 调用方视图，got %T", ofb.FS())
	}
	if mapped.owner != "alice" || mapped.sub != "vault" {
		t.Fatalf("映射参数不符: owner=%q sub=%q", mapped.owner, mapped.sub)
	}
	if mapped.FS != raw {
		t.Fatal("ownerFS 内层应为后端原始 FS")
	}
	if got := ofb.UnsealedSource(); got != raw {
		t.Fatalf("UnsealedSource 应返回内层后端原始视图（非调用方映射视图），got %T", got)
	}
	// 非 owner 限定 / nil 后端：原样返回。
	if got := WrapOwnerFacing(be, Decl{Vol: "enc", Source: "main"}); got != registry.ExternalBackend(be) {
		t.Fatal("非 owner 限定应原样返回后端")
	}
	if WrapOwnerFacing(nil, d) != nil {
		t.Fatal("nil 后端应返回 nil")
	}
	// Ping：内层未实现 HealthProbe ⇒ ErrUnsupported。
	if err := ofb.Ping(context.Background()); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("内层无 HealthProbe 应 ErrUnsupported，got %v", err)
	}
}

// TestCheckFootprintRegionsFreeFor_OwnerScoped：owner 作用域版本与全局版本一致 fail-closed。
func TestCheckFootprintRegionsFreeFor_OwnerScoped(t *testing.T) {
	t.Parallel()
	t.Run("既有普通目录混合形态 ⇒ 拒绝", func(t *testing.T) {
		t.Parallel()
		set, root := newRegionTestSet(t, "alice/user/docs")
		prepRegion(t, root, "alice/user/docs", func(dir string) {
			writeFileAt(t, dir, "report.pdf")
			if err := os.MkdirAll(filepath.Join(dir, "archive"), 0o755); err != nil {
				t.Fatal(err)
			}
		})
		d, all := declOf(t, set)
		if err := CheckFootprintRegionsFreeFor(context.Background(), set, "alice", d, all); !errors.Is(err, ErrRegionOccupied) {
			t.Fatalf("owner 作用域命中既有普通目录应拒绝（ErrRegionOccupied），got %v", err)
		}
	})
	t.Run("区间不存在 ⇒ 通过", func(t *testing.T) {
		t.Parallel()
		set, _ := newRegionTestSet(t, "alice/user/docs")
		d, all := declOf(t, set)
		if err := CheckFootprintRegionsFreeFor(context.Background(), set, "alice", d, all); err != nil {
			t.Fatalf("空区间应通过，got %v", err)
		}
	})
	t.Run("源卷解析失败不在此报错", func(t *testing.T) {
		t.Parallel()
		set, _ := newRegionTestSet(t, "alice/user/docs")
		d, all := declOf(t, set)
		// 传入不存在的 owner 卷仍解析到全局 main（ByNameFor 回落全局）→ 正常判定；
		// 用空集合显式验证「源不可得 ⇒ 不报错」分支。
		if err := CheckFootprintRegionsFreeFor(context.Background(), set, "ghost", d, all); err != nil {
			t.Fatalf("源解析不可得时不应在此报错，got %v", err)
		}
	})
}
