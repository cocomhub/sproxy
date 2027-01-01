// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trusted

// capability_remaining_test.go 补两个透明装饰器的剩余能力转发与基础写读成功路径
// （此前 `MetaBucketGuard`：`Inner`/`UpdateMetaExtra`/`WithStagingQuota`/`Explain`/`TraceTree`/
// `CleanupStaleDirMeta`/`InvalidateCachedObject`/`LookupByChecksum`/`OrphanChunks`/`AuditMeta`
// 0%，`Copy` 40%、`Link` 60%、`FileMeta` 60%、`Stat/OpenRead/Delete/Move/Rename/
// `IsLocalVolume`/`ExemptStagingQuota`/`ListDirNames`/`ListDirWithMD5` 66-80%；
// `TrustedVolumeFS`：`ChecksumAndSize`/`writeMetaAfter`/`IsLocalVolume`/`WithStagingQuota`/
// `ExemptStagingQuota`/`LookupByChecksum`/`SourceStat`/`Inner` 0%）。
//
// 判据：装饰器**能力不降级**（有则原样委托、无则明确 `ErrUnsupported`/nil/false），
// 且守卫型装饰器的**每一条写路径/读路径都先过 `guardPath`**。

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// richInner 在 capRecorder 之上再实现剩余可选能力（记录调用并返回固定结果）。
type richInner struct {
	*capRecorder
	stagingQuota syncpkg.StagingQuotaTracker
	local        bool
}

func newRichInner(t *testing.T) *richInner {
	t.Helper()
	return &richInner{capRecorder: newCapRecorder(t)}
}

func (r *richInner) UpdateMetaExtra(_ context.Context, rel string, _ map[string]any) error {
	r.rec("UpdateMetaExtra", rel)
	return nil
}

func (r *richInner) WithStagingQuota(q syncpkg.StagingQuotaTracker) {
	r.stagingQuota = q
	r.rec("WithStagingQuota")
}

func (r *richInner) ExemptStagingQuota() bool {
	r.rec("ExemptStagingQuota")
	return true
}

func (r *richInner) IsLocalVolume() bool {
	r.rec("IsLocalVolume")
	return r.local
}

func (r *richInner) LookupByChecksum(checksum string) []string {
	r.rec("LookupByChecksum", checksum)
	return []string{"user/a.txt"}
}

func (r *richInner) Move(_ context.Context, from, to string) error {
	r.rec("Move", from, to)
	return nil
}

func (r *richInner) Copy(_ context.Context, from, to string) error {
	r.rec("Copy", from, to)
	return nil
}

func (r *richInner) Link(_ context.Context, from, to string) error {
	r.rec("Link", from, to)
	return nil
}

func (r *richInner) FileMeta(_ context.Context, rel string) (*meta.FileMeta, error) {
	r.rec("FileMeta", rel)
	return &meta.FileMeta{TotalSHA256: "sha-rich", Size: 42, ChunkSize: 1 << 20}, nil
}

// fakeTracker 是 StagingQuotaTracker 的最小替身（只用于断言是否被注入）。
type fakeTracker struct{}

func (fakeTracker) ReserveUsage(context.Context, int64) error { return nil }
func (fakeTracker) ReleaseUsage(int64)                        {}

// TestGuard_RemainingCapabilitiesWithRichInner：Guard 对剩余可选能力「有则委托」。
func TestGuard_RemainingCapabilitiesWithRichInner(t *testing.T) {
	t.Parallel()
	ri := newRichInner(t)
	g := Guard(ri)
	ctx := context.Background()

	if g.Inner() != syncpkg.FS(ri) {
		t.Fatalf("Inner 应返回内层 FS")
	}
	if err := g.UpdateMetaExtra(ctx, "user/x.bin", map[string]any{"k": "v"}); err != nil {
		t.Fatalf("UpdateMetaExtra: %v", err)
	}
	assertCalled(t, ri.capRecorder, "UpdateMetaExtra", "user/x.bin")

	tr := fakeTracker{}
	g.WithStagingQuota(tr)
	if ri.stagingQuota != tr {
		t.Fatal("WithStagingQuota 应把 tracker 传给内层")
	}
	if !g.ExemptStagingQuota() {
		t.Fatal("ExemptStagingQuota 应透传内层 true")
	}
	got := g.LookupByChecksum("sha-x")
	if len(got) != 1 || got[0] != "user/a.txt" {
		t.Fatalf("LookupByChecksum 应透传内层结果，got %v", got)
	}
	assertCalled(t, ri.capRecorder, "LookupByChecksum", "sha-x")

	if _, err := g.Explain(ctx, "user/x", 0); err != nil {
		t.Fatalf("Explain: %v", err)
	}
	assertCalled(t, ri.capRecorder, "Explain", "user/x")
	if _, err := g.TraceTree(ctx, "user", 2, 0); err != nil {
		t.Fatalf("TraceTree: %v", err)
	}
	assertCalled(t, ri.capRecorder, "TraceTree", "user")
	if n, err := g.CleanupStaleDirMeta(ctx, "ctr"); err != nil || n != 2 {
		t.Fatalf("CleanupStaleDirMeta: n=%d err=%v", n, err)
	}
	if err := g.InvalidateCachedObject(ctx, "user/x"); err != nil {
		t.Fatalf("InvalidateCachedObject: %v", err)
	}
	assertCalled(t, ri.capRecorder, "InvalidateCachedObject", "user/x")
	if rep, err := g.OrphanChunks(ctx); err != nil || rep.Containers != 5 {
		t.Fatalf("OrphanChunks: %+v err=%v", rep, err)
	}
	if rep, err := g.AuditMeta(ctx); err != nil || rep.Containers != 6 {
		t.Fatalf("AuditMeta: %+v err=%v", rep, err)
	}
	if _, err := g.FileMeta(ctx, "user/x"); err != nil {
		t.Fatalf("FileMeta: %v", err)
	}
	assertCalled(t, ri.capRecorder, "FileMeta", "user/x")
	if _, err := g.ListDirNames(ctx, "user/dir"); err != nil {
		t.Fatalf("ListDirNames: %v", err)
	}
	assertCalled(t, ri.capRecorder, "ListDirNames", "user/dir")
	if _, err := g.ListDirWithMD5(ctx, "user/dir"); err != nil {
		t.Fatalf("ListDirWithMD5: %v", err)
	}
	assertCalled(t, ri.capRecorder, "ListDirWithMD5", "user/dir")

	// 三态：Move/Copy/Link 成功路径（委托内层记录 from/to）。
	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"Move", func() error { return g.Move(ctx, "user/a", "user/b") }},
		{"Copy", func() error { return g.Copy(ctx, "user/a", "user/b") }},
		{"Link", func() error { return g.Link(ctx, "user/a", "user/b") }},
	} {
		if err := tc.call(); err != nil {
			t.Fatalf("%s 成功路径失败: %v", tc.name, err)
		}
		assertCalled(t, ri.capRecorder, tc.name, "user/b")
	}

	// IsLocalVolume 跟随内层（true/false 两态）。
	ri.local = true
	if !g.IsLocalVolume() {
		t.Fatal("内层 IsLocalVolume=true 应透传")
	}
	ri.local = false
	if g.IsLocalVolume() {
		t.Fatal("内层 IsLocalVolume=false 应透传")
	}
}

// TestGuard_WriteAndReadPathsDenyMeta：每条取路径的方法都先过 guardPath（第二参数也要守卫）。
func TestGuard_WriteAndReadPathsDenyMeta(t *testing.T) {
	t.Parallel()
	ri := newRichInner(t)
	g := Guard(ri)
	ctx := context.Background()
	bad := []string{"meta/secret", "../escape", "user/../meta/x", "/abs", "a/C:/x"}

	for _, p := range bad {
		if err := g.UpdateMetaExtra(ctx, p, nil); err == nil {
			t.Errorf("UpdateMetaExtra(%q) 应拒绝（guardPath）", p)
		}
		if err := g.Move(ctx, "user/ok", p); err == nil {
			t.Errorf("Move(to=%q) 应拒绝", p)
		}
		if err := g.Move(ctx, p, "user/ok"); err == nil {
			t.Errorf("Move(from=%q) 应拒绝", p)
		}
		if err := g.Copy(ctx, p, "user/ok"); err == nil {
			t.Errorf("Copy(from=%q) 应拒绝", p)
		}
		if err := g.Copy(ctx, "user/ok", p); err == nil {
			t.Errorf("Copy(to=%q) 应拒绝", p)
		}
		if err := g.Link(ctx, p, "user/ok"); err == nil {
			t.Errorf("Link(from=%q) 应拒绝", p)
		}
		if err := g.Link(ctx, "user/ok", p); err == nil {
			t.Errorf("Link(to=%q) 应拒绝", p)
		}
	}
	// 全部被拒后内层不得被调用。
	if len(ri.calls["UpdateMetaExtra"]) != 0 || len(ri.calls["Move"]) != 0 || len(ri.calls["Copy"]) != 0 || len(ri.calls["Link"]) != 0 {
		t.Fatalf("被拒路径不得触达内层: %v", ri.calls)
	}
}

// TestGuard_IncapableInnerFallbacks：内层未实现可选能力时的「降级口径」。
func TestGuard_IncapableInnerFallbacks(t *testing.T) {
	t.Parallel()
	plain := bareFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	g := Guard(plain)
	ctx := context.Background()

	if err := g.UpdateMetaExtra(ctx, "user/x", nil); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("无 MetaExtraUpdater ⇒ ErrUnsupported，got %v", err)
	}
	if _, err := g.FileMeta(ctx, "user/x"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("无 meta.Provider ⇒ ErrUnsupported，got %v", err)
	}
	if _, err := g.Explain(ctx, "user/x", 0); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("无 StorageInspector ⇒ ErrUnsupported，got %v", err)
	}
	if _, err := g.TraceTree(ctx, "user", 1, 0); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("无 TreeInspector ⇒ ErrUnsupported，got %v", err)
	}
	if _, err := g.CleanupStaleDirMeta(ctx, "ctr"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("无 DirMetaCleaner ⇒ ErrUnsupported，got %v", err)
	}
	if _, err := g.OrphanChunks(ctx); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("无 OrphanAuditor ⇒ ErrUnsupported，got %v", err)
	}
	if _, err := g.AuditMeta(ctx); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("无 MetaAuditor ⇒ ErrUnsupported，got %v", err)
	}
	if err := g.InvalidateCachedObject(ctx, "user/x"); err != nil {
		t.Fatalf("无 CacheInvalidator ⇒ no-op（nil），got %v", err)
	}
	if g.LookupByChecksum("cs") != nil {
		t.Fatal("无 ContentLocator ⇒ nil")
	}
	if g.ExemptStagingQuota() {
		t.Fatal("无 StagingQuotaExempt ⇒ false")
	}
	if g.IsLocalVolume() {
		t.Fatal("bareFS（无 LocalVolume）⇒ IsLocalVolume=false")
	}
	g.WithStagingQuota(fakeTracker{}) // 无能力 ⇒ no-op（不得 panic）

	// ListDirNames/ListDirWithMD5 无能力 ⇒ 回落 ListDir（结果等价）。
	if err := plain.MakeDir(ctx, "user/dir"); err != nil {
		t.Fatalf("MakeDir 夹具: %v", err)
	}
	if _, err := g.ListDirNames(ctx, "user/dir"); err != nil {
		t.Fatalf("ListDirNames 回落 ListDir 应成功: %v", err)
	}
	if _, err := g.ListDirWithMD5(ctx, "user/dir"); err != nil {
		t.Fatalf("ListDirWithMD5 回落 ListDir 应成功: %v", err)
	}
}

// TestGuard_BasicOpsSuccessPaths：Stat/OpenRead/Rename/Delete 成功路径与空路径（guardPath 放行）。
func TestGuard_BasicOpsSuccessPaths(t *testing.T) {
	t.Parallel()
	inner := syncpkg.NewLocalFS(t.TempDir(), nil)
	g := Guard(inner)
	ctx := context.Background()

	if err := g.MakeDir(ctx, "user/dir"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	if err := g.WriteFile(ctx, syncpkg.LogicalKey{}, "user/dir/a.txt", strings.NewReader("hello"), 5, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	e, err := g.Stat(ctx, "user/dir/a.txt")
	if err != nil || e == nil || e.Size != 5 {
		t.Fatalf("Stat 成功路径: entry=%+v err=%v", e, err)
	}
	rc, err := g.OpenRead(ctx, "user/dir/a.txt")
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "hello" {
		t.Fatalf("OpenRead 内容不符: %q", body)
	}
	if err := g.Rename(ctx, "user/dir/a.txt", "user/dir/b.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if err := g.Delete(ctx, "user/dir/b.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// 空路径放行（guardPath("") 不做桶判定）。
	if _, err := g.ListDir(ctx, ""); err != nil {
		t.Fatalf("ListDir(\"\") 应放行: %v", err)
	}
}

// TestTrustedFS_RemainingCapabilities：TrustedVolumeFS 的 0% 能力转发与 writeMetaAfter。
func TestTrustedFS_RemainingCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 内层有全部可选能力 ⇒ 原样委托（含本地/外部两态）。
	ri := newRichInner(t)
	tv := &TrustedVolumeFS{inner: ri}
	if tv.Inner() != syncpkg.FS(ri) {
		t.Fatal("Inner 应返回内层 FS")
	}
	if ck, sz, err := tv.ChecksumAndSize(ctx, "user/x"); err != nil || ck != "sum" || sz != 3 {
		t.Fatalf("ChecksumAndSize 应委托内层 ChecksumProvider: %q %d %v", ck, sz, err)
	}
	assertCalled(t, ri.capRecorder, "ChecksumAndSize", "user/x")
	tr := fakeTracker{}
	tv.WithStagingQuota(tr)
	if ri.stagingQuota != tr {
		t.Fatal("WithStagingQuota 应透传给内层")
	}
	if !tv.ExemptStagingQuota() {
		t.Fatal("ExemptStagingQuota 应透传")
	}
	if got := tv.LookupByChecksum("sha"); len(got) != 1 || got[0] != "user/a.txt" {
		t.Fatalf("LookupByChecksum 应透传: %v", got)
	}
	ri.local = true
	if !tv.IsLocalVolume() {
		t.Fatal("内层 IsLocalVolume=true 应透传")
	}
	if _, err := tv.SourceStat(ctx, "user/x"); err != nil {
		t.Fatalf("SourceStat 应委托内层 SourceStatter: %v", err)
	}
	assertCalled(t, ri.capRecorder, "SourceStat", "user/x")

	// ② 内层无能力：降级口径（false / nil / 回落）。
	plain := bareFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	tv2 := &TrustedVolumeFS{inner: plain}
	if tv2.IsLocalVolume() {
		t.Fatal("bareFS 无 LocalVolume ⇒ IsLocalVolume=false")
	}
	if tv2.ExemptStagingQuota() {
		t.Fatal("无 StagingQuotaExempt ⇒ false")
	}
	tv2.WithStagingQuota(fakeTracker{}) // no-op
	if tv2.LookupByChecksum("cs") != nil {
		t.Fatal("无 ContentLocator ⇒ nil")
	}
	// 无 SourceStatter ⇒ 回落 inner.Stat（存在文件可读回条目）。
	if err := plain.WriteFile(ctx, syncpkg.LogicalKey{}, "user/f.bin", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("WriteFile 夹具: %v", err)
	}
	if e, err := tv2.SourceStat(ctx, "user/f.bin"); err != nil || e == nil || e.Size != 1 {
		t.Fatalf("SourceStat 应回落 inner.Stat: entry=%+v err=%v", e, err)
	}

	// ③ ChecksumAndSize 无 ChecksumProvider ⇒ 回落 FileMeta（写后取 sidecar）。
	if err := plain.WriteFile(ctx, syncpkg.LogicalKey{}, "user/a.txt", strings.NewReader("hello"), 5, 0); err != nil {
		t.Fatalf("写入夹具: %v", err)
	}
	// 通过 WriteFile 经 TrustedVolumeFS 生成 sidecar（仅 bareFS 需有 meta 桶写权限——LocalFS 即可）。
	tvWrite := Wrap(bareFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}, Options{}).(*TrustedVolumeFS)
	if err := tvWrite.WriteFile(ctx, syncpkg.LogicalKey{}, "user/a.txt", strings.NewReader("hello"), 5, 0); err != nil {
		t.Fatalf("TrustedVolumeFS.WriteFile: %v", err)
	}
	ck, sz, err := tvWrite.ChecksumAndSize(ctx, "user/a.txt")
	if err != nil || ck == "" || sz != 5 {
		t.Fatalf("ChecksumAndSize 回落 FileMeta 应返回摘要与大小: ck=%q sz=%d err=%v", ck, sz, err)
	}
	// 不存在的文件 ⇒ FileMeta 错误（fail-closed）。
	if _, _, err := tvWrite.ChecksumAndSize(ctx, "user/missing.bin"); err == nil {
		t.Fatal("缺失 sidecar 时 ChecksumAndSize 应报错")
	}

	// ④ writeMetaAfter：主文件存在 ⇒ 落 sidecar；不存在/非法 size ⇒ 静默返回。
	dir := t.TempDir()
	inner := syncpkg.NewLocalFS(dir, nil)
	tv3 := &TrustedVolumeFS{inner: inner}
	if err := inner.WriteFile(ctx, syncpkg.LogicalKey{}, "user/x.bin", strings.NewReader("hello"), 5, 0); err != nil {
		t.Fatalf("写入主文件: %v", err)
	}
	tv3.writeMetaAfter(ctx, "user/x.bin", 5, 0)
	if e, err := inner.Stat(ctx, meta.MetaPath("user/x.bin")); err != nil || e == nil {
		t.Fatalf("writeMetaAfter 应生成 sidecar: entry=%+v err=%v", e, err)
	}
	tv3.writeMetaAfter(ctx, "user/missing.bin", 5, 0) // 读回失败 ⇒ 静默
	tv3.writeMetaAfter(ctx, "user/x.bin", -1, 0)      // 非法 size ⇒ Calculator 构造失败 ⇒ 静默
}
