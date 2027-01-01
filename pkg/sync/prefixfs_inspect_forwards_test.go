// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// prefixfs_inspect_forwards_test.go 覆盖 PrefixFS 的**审查/清理/审计/失效**转发
// （Explain / TraceTree / OrphanChunks 此前 0 覆盖，Trace / stripTrace 覆盖不全）：
// 不转发 ⇒ 上层 `fs.(StorageInspector)` 等断言恒 false ⇒ 静默降级（把「底层支持」误判为「不支持」）。
// 键空间契约：`rel` 进 `Key()`，返回结构的 `Rel`/`RealPath` 出 `strip()`（递归子树）。

import (
	"context"
	"errors"
	"testing"
)

// inspectFS 实现 StorageInspector + TreeInspector + DirMetaCleaner + OrphanAuditor +
// MetaAuditor + CacheInvalidator，记录收到的键。
type inspectFS struct {
	bareCapsFS
	calls    []string
	trace    *PathTrace
	tree     *PathTrace
	explain  *RealExplanation
	orphan   OrphanReport
	metaRep  MetaAuditReport
	cleanErr error
	callErr  error
	invErr   error
}

func (f *inspectFS) Trace(_ context.Context, rel string, _ InspectMode) (*PathTrace, error) {
	f.calls = append(f.calls, "Trace:"+rel)
	if f.callErr != nil {
		return nil, f.callErr
	}
	return f.trace, nil
}

func (f *inspectFS) Explain(_ context.Context, realRel string, _ InspectMode) (*RealExplanation, error) {
	f.calls = append(f.calls, "Explain:"+realRel)
	if f.callErr != nil {
		return nil, f.callErr
	}
	return f.explain, nil
}

func (f *inspectFS) TraceTree(_ context.Context, rel string, _ int, _ InspectMode) (*PathTrace, error) {
	f.calls = append(f.calls, "TraceTree:"+rel)
	if f.callErr != nil {
		return nil, f.callErr
	}
	return f.tree, nil
}

func (f *inspectFS) CleanupStaleDirMeta(_ context.Context, container string) (int, error) {
	f.calls = append(f.calls, "Cleanup:"+container)
	return 2, f.cleanErr
}

func (f *inspectFS) OrphanChunks(context.Context) (OrphanReport, error) {
	f.calls = append(f.calls, "OrphanChunks")
	return f.orphan, nil
}

func (f *inspectFS) AuditMeta(context.Context) (MetaAuditReport, error) {
	f.calls = append(f.calls, "AuditMeta")
	return f.metaRep, nil
}

func (f *inspectFS) InvalidateCachedObject(_ context.Context, rel string) error {
	f.calls = append(f.calls, "Invalidate:"+rel)
	return f.invErr
}

// TestPrefixFSForwards_InspectCapabilities 锁定 Trace/Explain/TraceTree 的**键空间双向映射**：
// 入参 rel 加前缀，返回的 Rel / Containers[].RealPath / Children 递归**剥回视图键空间**。
func TestPrefixFSForwards_InspectCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := &inspectFS{
		trace: &PathTrace{Rel: "alice/user/docs/a.txt", Containers: []ContainerRef{
			{RealPath: "alice/user", LogicalDir: ""},
			{RealPath: "alice/user/k1", LogicalDir: "docs"},
		}},
		explain: &RealExplanation{RealPath: "alice/user/docs/a.txt"},
		tree: &PathTrace{Rel: "alice/user/docs", Children: []PathTrace{
			{Rel: "alice/user/docs/a.txt"},
			{Rel: "alice/user/docs/sub", Children: []PathTrace{{Rel: "alice/user/docs/sub/b.txt"}}},
		}},
	}
	pf := NewPrefixFS(inner, "alice/user/")

	tr, err := pf.Trace(ctx, "docs/a.txt", InspectIndex)
	if err != nil {
		t.Fatalf("Trace: %v", err)
	}
	if tr.Rel != "docs/a.txt" {
		t.Errorf("Trace.Rel 未剥前缀: %q", tr.Rel)
	}
	if tr.Containers[0].RealPath != "" || tr.Containers[1].RealPath != "k1" {
		t.Errorf("容器路径未剥前缀: %+v", tr.Containers)
	}

	ex, err := pf.Explain(ctx, "docs/a.txt", InspectDisk)
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if ex.RealPath != "docs/a.txt" {
		t.Errorf("Explain.RealPath 未剥前缀: %q", ex.RealPath)
	}

	tree, err := pf.TraceTree(ctx, "docs", 2, InspectIndex)
	if err != nil {
		t.Fatalf("TraceTree: %v", err)
	}
	if tree.Rel != "docs" {
		t.Errorf("TraceTree.Rel 未剥前缀: %q", tree.Rel)
	}
	if len(tree.Children) != 2 || tree.Children[1].Rel != "docs/sub" {
		t.Errorf("子节点未剥前缀: %+v", tree.Children)
	}
	// 子树必须递归处理（两层子节点）。
	if len(tree.Children[1].Children) != 1 || tree.Children[1].Children[0].Rel != "docs/sub/b.txt" {
		t.Errorf("嵌套子节点未剥前缀: %+v", tree.Children[1].Children)
	}

	want := []string{"Trace:alice/user/docs/a.txt", "Explain:alice/user/docs/a.txt", "TraceTree:alice/user/docs"}
	for i, w := range want {
		if inner.calls[i] != w {
			t.Errorf("第 %d 次底层调用 = %q，want %q", i, inner.calls[i], w)
		}
	}
}

// TestPrefixFSForwards_InspectUnsupported 锁定「底层无审查能力」⇒ **ErrUnsupported**
// （不得断言失败/静默降级）。同时：Explain 返回 nil 结果时不得 panic。
func TestPrefixFSForwards_InspectUnsupported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	plain := NewPrefixFS(&bareCapsFS{}, "alice/user/")

	if _, err := plain.Trace(ctx, "a", InspectIndex); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Trace 不支持应 ErrUnsupported，got %v", err)
	}
	if _, err := plain.Explain(ctx, "a", InspectIndex); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Explain 不支持应 ErrUnsupported，got %v", err)
	}
	if _, err := plain.TraceTree(ctx, "a", 2, InspectIndex); !errors.Is(err, ErrUnsupported) {
		t.Errorf("TraceTree 不支持应 ErrUnsupported，got %v", err)
	}
	// 底层返回 nil（无结果）⇒ Explain 不 panic 且返回 nil。
	nilInner := &inspectFS{explain: nil}
	if out, err := NewPrefixFS(nilInner, "p/").Explain(ctx, "a", InspectIndex); err != nil || out != nil {
		t.Errorf("严禁 nil Explain 透传为错误: %+v / %v", out, err)
	}
}

// TestPrefixFSForwards_AuditCleanupCapabilities 锁定审计/清理/缓存失效转发：
//   - OrphanChunks / AuditMeta：支持 ⇒ 委托；不支持 ⇒ ErrUnsupported；
//   - CleanupStaleDirMeta：**容器路径故意不映射**（物理容器路径已在底层坐标系，再套前缀 = 双前缀）；
//   - InvalidateCachedObject：**必须映射键空间**（缓存条目按桶键索引）；无缓存能力 ⇒ nil（no-op）。
func TestPrefixFSForwards_AuditCleanupCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := &inspectFS{orphan: OrphanReport{Containers: 3}, metaRep: MetaAuditReport{Containers: 4}}
	pf := NewPrefixFS(inner, "alice/user/")

	if rep, err := pf.OrphanChunks(ctx); err != nil || rep.Containers != 3 {
		t.Errorf("OrphanChunks 应委托: %+v / %v", rep, err)
	}
	if rep, err := pf.AuditMeta(ctx); err != nil || rep.Containers != 4 {
		t.Errorf("AuditMeta 应委托: %+v / %v", rep, err)
	}
	if n, err := pf.CleanupStaleDirMeta(ctx, "alice/user/container-1"); err != nil || n != 2 {
		t.Errorf("CleanupStaleDirMeta 应委托: %d / %v", n, err)
	}
	if err := pf.InvalidateCachedObject(ctx, "docs/a.txt"); err != nil {
		t.Errorf("InvalidateCachedObject 应委托: %v", err)
	}
	want := []string{"OrphanChunks", "AuditMeta", "Cleanup:alice/user/container-1", "Invalidate:alice/user/docs/a.txt"}
	for i, w := range want {
		if inner.calls[i] != w {
			t.Errorf("第 %d 次调用 = %q，want %q", i, inner.calls[i], w)
		}
	}

	// 底层不支持 ⇒ 审计/清理 ErrUnsupported；缓存失效 no-op（返回 nil）。
	bare := NewPrefixFS(&bareCapsFS{}, "alice/user/")
	if _, err := bare.OrphanChunks(ctx); !errors.Is(err, ErrUnsupported) {
		t.Errorf("OrphanChunks 不支持应 ErrUnsupported，got %v", err)
	}
	if _, err := bare.AuditMeta(ctx); !errors.Is(err, ErrUnsupported) {
		t.Errorf("AuditMeta 不支持应 ErrUnsupported，got %v", err)
	}
	if _, err := bare.CleanupStaleDirMeta(ctx, "c"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("CleanupStaleDirMeta 不支持应 ErrUnsupported，got %v", err)
	}
	if err := bare.InvalidateCachedObject(ctx, "a"); err != nil {
		t.Errorf("无缓存能力时 InvalidateCachedObject 应 no-op(nil)，got %v", err)
	}
}

// TestPrefixFS_StripTrace_Nil 锁定 stripTrace 的 nil 安全（nil 入参 ⇒ nil，不 panic）。
func TestPrefixFS_StripTrace_Nil(t *testing.T) {
	t.Parallel()
	pf := NewPrefixFS(&bareCapsFS{}, "p/")
	if got := pf.stripTrace(nil); got != nil {
		t.Errorf("stripTrace(nil) 应为 nil，got %+v", got)
	}
}
