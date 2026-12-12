// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trusted

// forwarders_test.go 钉住**两个透明装饰器**（`TrustedVolumeFS` 可信卷 sidecar /
// `MetaBucketGuard` meta 桶防写）对可选能力的**全量转发**（此前 ~12 个方法 0 覆盖）。
//
// 为什么必须钉（R21/R23）：透明装饰器**漏转发** ⇒ 上层 `fs.(能力)` 断言恒 false ⇒
// **静默降级**（批量校验被跳过、秒传刷新退化、`volume trace` 显示「不支持」）——
// 不报错、不影响功能正确性，因此没有任何其它门禁能发现。
//
// 断言方式：用一个**记录调用的内层 FS**（实现全部可选能力），检查装饰器调用后内层确实收到
// 同名调用与相同参数（透明装饰器**不做键映射**，参数应原样透传 —— 与 `enclosure.ownerFS`
// 的「必须映射」形成对照）。

import (
	"context"
	"errors"
	"io"
	"testing"

	"log/slog"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// capRecorder 记录每个可选能力被调用的次数与最后一次入参。
type capRecorder struct {
	syncpkg.FS
	calls map[string][]string
}

func newCapRecorder(t *testing.T) *capRecorder {
	t.Helper()
	return &capRecorder{FS: syncpkg.NewLocalFS(t.TempDir(), nil), calls: map[string][]string{}}
}

func (r *capRecorder) rec(name string, args ...string) {
	if len(args) == 0 {
		args = []string{""} // 无参能力也要留下「被调用过」的痕迹
	}
	r.calls[name] = append(r.calls[name], args...)
}

func (r *capRecorder) ListDirNames(_ context.Context, p string) ([]syncpkg.Entry, error) {
	r.rec("ListDirNames", p)
	return []syncpkg.Entry{{Path: p}}, nil
}

func (r *capRecorder) ListDirWithMD5(_ context.Context, p string) ([]syncpkg.Entry, error) {
	r.rec("ListDirWithMD5", p)
	return []syncpkg.Entry{{Path: p}}, nil
}

func (r *capRecorder) VerifyMany(_ context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	for _, it := range items {
		r.rec("VerifyMany", it.Key)
	}
	out := make([]syncpkg.VerifyResult, len(items))
	for i := range out {
		out[i] = syncpkg.VerifyResult{State: syncpkg.VerifyOK}
	}
	return out
}

func (r *capRecorder) RapidRefresh(_ context.Context, item syncpkg.VerifyItem) (bool, error) {
	r.rec("RapidRefresh", item.Key)
	return true, nil
}

func (r *capRecorder) Trace(_ context.Context, rel string, _ syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	r.rec("Trace", rel)
	return &syncpkg.PathTrace{}, nil
}

func (r *capRecorder) Explain(_ context.Context, rel string, _ syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	r.rec("Explain", rel)
	return &syncpkg.RealExplanation{}, nil
}

func (r *capRecorder) TraceTree(_ context.Context, rel string, _ int, _ syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	r.rec("TraceTree", rel)
	return &syncpkg.PathTrace{}, nil
}

func (r *capRecorder) CleanupStaleDirMeta(_ context.Context, container string) (int, error) {
	r.rec("CleanupStaleDirMeta", container)
	return 2, nil
}

func (r *capRecorder) InvalidateCachedObject(_ context.Context, rel string) error {
	r.rec("InvalidateCachedObject", rel)
	return nil
}

func (r *capRecorder) OrphanChunks(context.Context) (syncpkg.OrphanReport, error) {
	r.rec("OrphanChunks")
	return syncpkg.OrphanReport{Containers: 5}, nil
}

func (r *capRecorder) AuditMeta(context.Context) (syncpkg.MetaAuditReport, error) {
	r.rec("AuditMeta")
	return syncpkg.MetaAuditReport{Containers: 6}, nil
}

func (r *capRecorder) SourceStat(_ context.Context, p string) (*syncpkg.Entry, error) {
	r.rec("SourceStat", p)
	return &syncpkg.Entry{Path: p}, nil
}

func (r *capRecorder) ChecksumAndSize(_ context.Context, rel string) (string, int64, error) {
	r.rec("ChecksumAndSize", rel)
	return "sum", 3, nil
}

func (r *capRecorder) OpenRangeRead(_ context.Context, p string, _, _ int64) (io.ReadCloser, error) {
	r.rec("OpenRangeRead", p)
	return io.NopCloser(nil), nil
}

// assertCalled 断言内层收到该能力（且最后一个参数是 want）。
func assertCalled(t *testing.T, r *capRecorder, name, want string) {
	t.Helper()
	args, ok := r.calls[name]
	if !ok || len(args) == 0 {
		t.Fatalf("%s 未转发到内层（calls=%v）", name, r.calls)
	}
	if want != "" && args[len(args)-1] != want {
		t.Fatalf("%s 最后一次入参 = %q，want %q（透明装饰器应原样透传）", name, args[len(args)-1], want)
	}
}

// TestTrustedFS_ForwardsAllCapabilities 逐个可选能力断言 `TrustedVolumeFS` 转发。
func TestTrustedFS_ForwardsAllCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rec := newCapRecorder(t)
	fs := Wrap(rec, Options{})
	tv, ok := fs.(*TrustedVolumeFS)
	if !ok {
		t.Fatalf("Wrap 应返回 *TrustedVolumeFS，got %T", fs)
	}

	if _, err := tv.ListDirNames(ctx, "user"); err != nil {
		t.Fatalf("ListDirNames: %v", err)
	}
	assertCalled(t, rec, "ListDirNames", "user")

	if _, err := tv.ListDirWithMD5(ctx, "user"); err != nil {
		t.Fatalf("ListDirWithMD5: %v", err)
	}
	assertCalled(t, rec, "ListDirWithMD5", "user")

	if got := tv.VerifyMany(ctx, []syncpkg.VerifyItem{{Key: "cloud/t/a.bin"}}); len(got) == 0 {
		t.Fatal("VerifyMany 结果不得为空（底层已实现）")
	}
	assertCalled(t, rec, "VerifyMany", "cloud/t/a.bin")

	if ok, err := tv.RapidRefresh(ctx, syncpkg.VerifyItem{Key: "user/b.bin"}); err != nil || !ok {
		t.Fatalf("RapidRefresh: ok=%v err=%v", ok, err)
	}
	assertCalled(t, rec, "RapidRefresh", "user/b.bin")

	if _, err := tv.Trace(ctx, "user/a", syncpkg.InspectMode(0)); err != nil {
		t.Fatalf("Trace: %v", err)
	}
	assertCalled(t, rec, "Trace", "user/a")

	if _, err := tv.Explain(ctx, "user/a", syncpkg.InspectMode(0)); err != nil {
		t.Fatalf("Explain: %v", err)
	}
	assertCalled(t, rec, "Explain", "user/a")

	if _, err := tv.TraceTree(ctx, "user", 2, syncpkg.InspectMode(0)); err != nil {
		t.Fatalf("TraceTree: %v", err)
	}
	assertCalled(t, rec, "TraceTree", "user")

	if n, err := tv.CleanupStaleDirMeta(ctx, "ctr"); err != nil || n != 2 {
		t.Fatalf("CleanupStaleDirMeta: n=%d err=%v", n, err)
	}
	assertCalled(t, rec, "CleanupStaleDirMeta", "ctr")

	if err := tv.InvalidateCachedObject(ctx, "user/a"); err != nil {
		t.Fatalf("InvalidateCachedObject: %v", err)
	}
	assertCalled(t, rec, "InvalidateCachedObject", "user/a")

	if rep, err := tv.OrphanChunks(ctx); err != nil || rep.Containers != 5 {
		t.Fatalf("OrphanChunks: %+v err=%v", rep, err)
	}
	assertCalled(t, rec, "OrphanChunks", "")

	if rep, err := tv.AuditMeta(ctx); err != nil || rep.Containers != 6 {
		t.Fatalf("AuditMeta: %+v err=%v", rep, err)
	}
	assertCalled(t, rec, "AuditMeta", "")
}

// TestTrustedFS_UnsupportedSurfacedNotSwallowed 锁定：底层**未实现**时装饰器必须把
// `ErrUnsupported` 冒给上层（不得返回零值/假成功）—— 调用方据此回落，门禁 R21 的语义前提。
func TestTrustedFS_UnsupportedSurfacedNotSwallowed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// 只实现基础 7 方法的内层（LocalFS 自带 OpenRangeRead，故不测它）。
	bare := bareFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	tv := &TrustedVolumeFS{inner: bare, opts: Options{Logger: slog.Default()}}

	if _, err := tv.Trace(ctx, "user/a", syncpkg.InspectMode(0)); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("Trace 未实现应 ErrUnsupported，got %v", err)
	}
	if _, err := tv.CleanupStaleDirMeta(ctx, "ctr"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("CleanupStaleDirMeta 未实现应 ErrUnsupported，got %v", err)
	}
	// **契约差异**：缓存失效是 best-effort —— 底层未实现 ⇒ `nil`（不再重试），
	// 与其它能力的 `ErrUnsupported` 不同（`InvalidateCachedObjectVia` 的显式约定）。
	if err := tv.InvalidateCachedObject(ctx, "user/a"); err != nil {
		t.Fatalf("未实现时缓存失效应为 nil（best-effort），got %v", err)
	}
	if rep, err := tv.OrphanChunks(ctx); err == nil && rep.Containers != 0 {
		t.Fatalf("OrphanChunks 未实现应报错或空报告，got %+v err=%v", rep, err)
	}
	// VerifyMany 的约定特殊：底层未实现 ⇒ **nil**（调用方按「结果长度不符」跳过），
	// **不得**返回「全部 mismatch」（会被读成需要重传）。
	if got := tv.VerifyMany(ctx, []syncpkg.VerifyItem{{Key: "a"}}); got != nil {
		t.Fatalf("VerifyMany 未实现应返回 nil，got %+v", got)
	}
}

// TestGuard_ForwardersWithCapableInner 锁定 `MetaBucketGuard` 在**内层具备能力**时也全量转发
// （`guard_fs_test.go` 已有 fallback 分支用例；这里补「有能力」分支）。
func TestGuard_ForwardersWithCapableInner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rec := newCapRecorder(t)
	g := &MetaBucketGuard{inner: rec}

	if _, err := g.ListDirNames(ctx, "user"); err != nil {
		t.Fatalf("ListDirNames: %v", err)
	}
	assertCalled(t, rec, "ListDirNames", "user")

	if _, err := g.ListDirWithMD5(ctx, "user"); err != nil {
		t.Fatalf("ListDirWithMD5: %v", err)
	}
	assertCalled(t, rec, "ListDirWithMD5", "user")

	if got := g.VerifyMany(ctx, []syncpkg.VerifyItem{{Key: "k1"}}); len(got) != 1 {
		t.Fatalf("VerifyMany 应透传结果，got %+v", got)
	}
	assertCalled(t, rec, "VerifyMany", "k1")

	if ok, err := g.RapidRefresh(ctx, syncpkg.VerifyItem{Key: "k2"}); err != nil || !ok {
		t.Fatalf("RapidRefresh: ok=%v err=%v", ok, err)
	}
	assertCalled(t, rec, "RapidRefresh", "k2")

	if _, err := g.Trace(ctx, "user/a", syncpkg.InspectMode(0)); err != nil {
		t.Fatalf("Trace: %v", err)
	}
	assertCalled(t, rec, "Trace", "user/a")
}

// bareFS 只满足 `sync.FS`（不实现任何可选能力）。
type bareFS struct{ syncpkg.FS }
