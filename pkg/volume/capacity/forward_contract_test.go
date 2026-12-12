// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

// forward_contract_test.go 锁定 `CapacityFS` / `Backend` 的**转发与回退契约**。
//
// 为什么必须逐个钉（而不是只测一两个代表）：这两层是**透明装饰器**——
//   - 漏转发 ⇒ 上层 `AssertX(backend)` 恒失败，能力在装配链上**静默消失**
//     （历史事故：RefreshIndex 不转发 ⇒ 索引重建与设置重载「双双不执行」；
//      Settings 不转发 ⇒ 整个卷设置分区在生产路径上是死的）；
//   - 回退写错（如把「未实现」返回 nil 而非 `ErrUnsupported`）⇒ 调用方把
//     「不支持」当成「成功/空结果」，症状是**悄悄不生效**。
//
// 所以每个能力都断言两个方向：inner 实现 ⇒ 透传（含参数与返回值）；inner 未实现 ⇒
// 文档规定的回退（哨兵/nil/空串），而不是「看起来合理」的默认值。

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// ---- FS 级替身：实现全部可选能力，并记录调用 ----

type fullInnerFS struct {
	calls []string

	linkFrom, linkTo string
	metaErr          error
	extraSet         bool
	stagingQuotaSeen syncpkg.StagingQuotaTracker
	exempt           bool
}

func (f *fullInnerFS) note(s string) { f.calls = append(f.calls, s) }

func (f *fullInnerFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) { return nil, nil }
func (f *fullInnerFS) Stat(context.Context, string) (*syncpkg.Entry, error)     { return nil, nil }
func (f *fullInnerFS) OpenRead(context.Context, string) (io.ReadCloser, error)  { return nil, nil }
func (f *fullInnerFS) WriteFile(context.Context, syncpkg.LogicalKey, string, io.Reader, int64, int64) error {
	return nil
}
func (f *fullInnerFS) Rename(context.Context, string, string) error { return nil }
func (f *fullInnerFS) Delete(context.Context, string) error         { return nil }
func (f *fullInnerFS) MakeDir(context.Context, string) error        { return nil }

func (f *fullInnerFS) Link(_ context.Context, from, to string) error {
	f.note("Link")
	f.linkFrom, f.linkTo = from, to
	return nil
}

func (f *fullInnerFS) FileMeta(context.Context, string) (*meta.FileMeta, error) {
	f.note("FileMeta")
	if f.metaErr != nil {
		return nil, f.metaErr
	}
	return &meta.FileMeta{TotalSHA256: "abc", Size: 7}, nil
}

func (f *fullInnerFS) ChecksumAndSize(context.Context, string) (string, int64, error) {
	f.note("ChecksumAndSize")
	return "sha256:abc", 7, nil
}

func (f *fullInnerFS) RegisterMeta(context.Context, string, int64, string, int64, map[string]any) error {
	f.note("RegisterMeta")
	return nil
}

func (f *fullInnerFS) UpdateMetaExtra(_ context.Context, _ string, extra map[string]any) error {
	f.note("UpdateMetaExtra")
	f.extraSet = len(extra) > 0
	return nil
}

func (f *fullInnerFS) WithStagingQuota(q syncpkg.StagingQuotaTracker) {
	f.note("WithStagingQuota")
	f.stagingQuotaSeen = q
}

func (f *fullInnerFS) ExemptStagingQuota() bool {
	f.note("ExemptStagingQuota")
	return f.exempt
}

func (f *fullInnerFS) ListDirNames(context.Context, string) ([]syncpkg.Entry, error) {
	f.note("ListDirNames")
	return []syncpkg.Entry{{Path: "n.txt"}}, nil
}

func (f *fullInnerFS) ListDirWithMD5(context.Context, string) ([]syncpkg.Entry, error) {
	f.note("ListDirWithMD5")
	return []syncpkg.Entry{{Path: "m.txt"}}, nil
}

func (f *fullInnerFS) VerifyMany(_ context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	f.note("VerifyMany")
	return make([]syncpkg.VerifyResult, len(items))
}

func (f *fullInnerFS) RapidRefresh(context.Context, syncpkg.VerifyItem) (bool, error) {
	f.note("RapidRefresh")
	return true, nil
}

// ---- backend 级替身：实现全部可选能力 ----

type fullBackend struct {
	fs    syncpkg.FS
	calls []string

	settings   []registry.VolumeSettings
	phase      string
	blobRes    syncpkg.BlobToLogicalResolver
	repairErr  error
	presigned  string
	openURLStr string
}

func (b *fullBackend) FS() syncpkg.FS { return b.fs }
func (b *fullBackend) Close() error   { return nil }

func (b *fullBackend) note(s string) { b.calls = append(b.calls, s) }

func (b *fullBackend) Ping(context.Context) error { b.note("Ping"); return nil }

func (b *fullBackend) Stats(context.Context) (*registry.VolumeStats, error) {
	b.note("Stats")
	return &registry.VolumeStats{UsedBytes: 1}, nil
}

func (b *fullBackend) OpenURL(context.Context, string) (io.ReadCloser, error) {
	b.note("OpenURL")
	return io.NopCloser(strings.NewReader(b.openURLStr)), nil
}

func (b *fullBackend) PresignedURL(context.Context, string, string, int64) (string, error) {
	b.note("PresignedURL")
	return b.presigned, nil
}

func (b *fullBackend) Settings(context.Context) ([]registry.VolumeSettings, error) {
	b.note("Settings")
	return b.settings, nil
}

func (b *fullBackend) UpdateSettings(context.Context, string, json.RawMessage) error {
	b.note("UpdateSettings")
	return nil
}

func (b *fullBackend) RefreshIndex(context.Context) error { b.note("RefreshIndex"); return nil }

func (b *fullBackend) BlobResolver() syncpkg.BlobToLogicalResolver {
	b.note("BlobResolver")
	return b.blobRes
}

func (b *fullBackend) StartMetaPrewarm(context.Context) { b.note("StartMetaPrewarm") }

func (b *fullBackend) RefreshPhase() string { b.note("RefreshPhase"); return b.phase }

func (b *fullBackend) RepairChunksFromMetaSource(context.Context, string, string, bool,
	func(context.Context, string, int64, string) (string, error)) (registry.ChunkRepairReport, error) {
	b.note("RepairChunksFromMetaSource")
	return registry.ChunkRepairReport{Rel: "a"}, b.repairErr
}

func (b *fullBackend) RepairChunksFromParity(context.Context, string, string, bool) (registry.ChunkRepairReport, error) {
	b.note("RepairChunksFromParity")
	return registry.ChunkRepairReport{Rel: "b"}, nil
}

// bareBackend 只实现必需方法（用于断言「未实现 ⇒ 规定回退」）。
type bareBackend struct{ fs syncpkg.FS }

func (b *bareBackend) FS() syncpkg.FS { return b.fs }
func (b *bareBackend) Close() error   { return nil }

// TestCapacityFS_ForwardsOptionalCapsToInner：FS 级可选能力必须透传到 inner。
func TestCapacityFS_ForwardsOptionalCapsToInner(t *testing.T) {
	t.Parallel()
	inner := &fullInnerFS{exempt: true}
	fs := Wrap(inner, &fakeCounter{capacity: 1 << 20})
	ctx := t.Context()

	if e, err := fs.FileMeta(ctx, "a.txt"); err != nil || e == nil || e.Size != 7 {
		t.Fatalf("FileMeta 必须透传: entry=%+v err=%v", e, err)
	}
	if sum, size, err := fs.ChecksumAndSize(ctx, "a.txt"); err != nil || sum != "sha256:abc" || size != 7 {
		t.Fatalf("ChecksumAndSize 必须透传: %q %d %v", sum, size, err)
	}
	if err := fs.RegisterMeta(ctx, "a.txt", 1, "sha", 0, map[string]any{"k": "v"}); err != nil {
		t.Fatalf("RegisterMeta: %v", err)
	}
	if err := fs.UpdateMetaExtra(ctx, "a.txt", map[string]any{"damaged": true}); err != nil {
		t.Fatalf("UpdateMetaExtra: %v", err)
	}
	if !inner.extraSet {
		t.Fatal("UpdateMetaExtra 必须把 extra 透传（不得吞掉）")
	}
	if err := fs.Link(ctx, "a.txt", "b.txt"); err != nil {
		t.Fatalf("Link: %v", err)
	}
	if inner.linkFrom != "a.txt" || inner.linkTo != "b.txt" {
		t.Fatalf("Link 参数必须原样透传: %q → %q", inner.linkFrom, inner.linkTo)
	}
	var sentinel syncpkg.StagingQuotaTracker
	fs.WithStagingQuota(sentinel)
	if inner.stagingQuotaSeen != sentinel {
		t.Fatal("WithStagingQuota 必须把 tracker 透传给 inner（per-instance 语义）")
	}
	if !fs.ExemptStagingQuota() {
		t.Fatal("ExemptStagingQuota 必须透传 inner 的判定")
	}
	if es, err := fs.ListDirNames(ctx, "docs"); err != nil || len(es) != 1 || es[0].Path != "n.txt" {
		t.Fatalf("ListDirNames 必须透传轻量列举: %+v %v", es, err)
	}
	if es, err := fs.ListDirWithMD5(ctx, "docs"); err != nil || len(es) != 1 || es[0].Path != "m.txt" {
		t.Fatalf("ListDirWithMD5 必须透传带摘要列举（漏转发 ⇒ 退回逐文件 meta，实测 41.8s vs 0.44s）: %+v %v", es, err)
	}
	items := []syncpkg.VerifyItem{{Key: "a"}, {Key: "b"}}
	if res := fs.VerifyMany(ctx, items); len(res) != len(items) {
		t.Fatalf("VerifyMany 必须逐项透传结果（长度不符即无法判定）: %+v", res)
	}
	if ok, err := fs.RapidRefresh(ctx, syncpkg.VerifyItem{Key: "a"}); err != nil || !ok {
		t.Fatalf("RapidRefresh 必须透传（零传输刷新远端摘要）: %v %v", ok, err)
	}
	for _, want := range []string{"FileMeta", "ChecksumAndSize", "RegisterMeta", "UpdateMetaExtra", "Link", "WithStagingQuota", "ExemptStagingQuota",
		"ListDirNames", "ListDirWithMD5", "VerifyMany", "RapidRefresh"} {
		found := false
		for _, c := range inner.calls {
			if c == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("能力 %s 未透传到 inner（calls=%v）", want, inner.calls)
		}
	}
}

// TestCapacityFS_OptionalCapsFallbackWhenInnerLacksThem：inner 未实现 ⇒ 规定回退
// （nil / false / ErrUnsupported），**不得**伪装成功。
func TestCapacityFS_OptionalCapsFallbackWhenInnerLacksThem(t *testing.T) {
	t.Parallel()
	inner := &fakeInner{sizes: map[string]int64{}}
	fs := Wrap(inner, &fakeCounter{capacity: 1 << 20})
	ctx := t.Context()

	if e, err := fs.FileMeta(ctx, "a.txt"); !errors.Is(err, syncpkg.ErrUnsupported) || e != nil {
		t.Fatalf("未实现 meta.Provider ⇒ ErrUnsupported: entry=%+v err=%v", e, err)
	}
	if sum, size, err := fs.ChecksumAndSize(ctx, "a.txt"); !errors.Is(err, syncpkg.ErrUnsupported) || sum != "" || size != 0 {
		t.Fatalf("未实现 ChecksumProvider ⇒ ErrUnsupported: %q %d %v", sum, size, err)
	}
	if err := fs.Link(ctx, "a", "b"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("未实现 Linker ⇒ ErrUnsupported: %v", err)
	}
	// 未实现 NameLister/MD5Lister ⇒ 由 helper 回落到 ListDir（fakeInner.ListDir 返回空）。
	if es, err := fs.ListDirNames(ctx, "docs"); err != nil || len(es) != 0 {
		t.Fatalf("未实现 NameLister ⇒ 回落 ListDir: %+v %v", es, err)
	}
	if res := fs.VerifyMany(ctx, []syncpkg.VerifyItem{{Key: "a"}}); res != nil {
		t.Fatalf("未实现 BatchVerifier ⇒ 返回 nil（调用方按「无法判定」跳过，不得谎报 mismatch）: %+v", res)
	}
	if _, err := fs.RapidRefresh(ctx, syncpkg.VerifyItem{Key: "a"}); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("未实现 RapidRefresher ⇒ ErrUnsupported（调用方回落重传）: %v", err)
	}
	fs.WithStagingQuota(nil) // 未实现 ⇒ 静默 no-op（能力无返回值）
	if fs.ExemptStagingQuota() {
		t.Fatal("未实现 StagingQuotaExempt ⇒ false（默认不豁免）")
	}
}

// TestBackendFwd_DelegatesEveryBackendCapability：backend 级能力逐项透传。
func TestBackendFwd_DelegatesEveryBackendCapability(t *testing.T) {
	t.Parallel()
	be := &fullBackend{fs: &fakeInner{sizes: map[string]int64{}}, phase: "scanning",
		presigned: "https://example.com/x", openURLStr: "payload",
		settings: []registry.VolumeSettings{{Key: "policy"}}}
	counter := &fakeCounter{capacity: 100, used: 40}
	wrapped := WrapBackend(be, counter)
	ctx := t.Context()

	if err := wrapped.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if st, err := wrapped.Stats(ctx); err != nil || st == nil || st.UsedBytes != 1 {
		t.Fatalf("Stats: %+v %v", st, err)
	}
	rc, err := wrapped.OpenURL(ctx, "s3://b/k")
	if err != nil {
		t.Fatalf("OpenURL: %v", err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "payload" {
		t.Fatalf("OpenURL 内容必须透传，got %q", body)
	}
	if u, err := wrapped.PresignedURL(ctx, "a", "GET", 60); err != nil || u != "https://example.com/x" {
		t.Fatalf("PresignedURL: %q %v", u, err)
	}
	if ss, err := wrapped.Settings(ctx); err != nil || len(ss) != 1 || ss[0].Key != "policy" {
		t.Fatalf("Settings: %+v %v", ss, err)
	}
	if err := wrapped.UpdateSettings(ctx, "policy", json.RawMessage(`{"a":1}`)); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if err := wrapped.RefreshIndex(ctx); err != nil {
		t.Fatalf("RefreshIndex: %v", err)
	}
	_ = wrapped.BlobResolver()
	wrapped.StartMetaPrewarm(ctx)
	if got := wrapped.RefreshPhase(); got != "scanning" {
		t.Fatalf("RefreshPhase 必须透传: %q", got)
	}
	if rep, err := wrapped.RepairChunksFromMetaSource(ctx, "a", "/bak", true,
		func(context.Context, string, int64, string) (string, error) { return "", nil }); err != nil || rep.Rel != "a" {
		t.Fatalf("RepairChunksFromMetaSource: %+v %v", rep, err)
	}
	if rep, err := wrapped.RepairChunksFromParity(ctx, "a", "/bak", true); err != nil || rep.Rel != "b" {
		t.Fatalf("RepairChunksFromParity: %+v %v", rep, err)
	}

	// 记账门面：Usage/Capacity/Counter 与同一计数器同源（多源即漂移面）。
	if got := wrapped.Usage(); got != 40 {
		t.Fatalf("Usage 必须读本层计数器: %d", got)
	}
	if got := wrapped.Capacity(); got != 100 {
		t.Fatalf("Capacity 必须读本层计数器: %d", got)
	}
	if wrapped.Counter() != counter {
		t.Fatal("Counter 必须返回同一实例（单账本）")
	}
	if err := wrapped.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if counter.flushes != 1 {
		t.Fatalf("Flush 必须落到计数器: %d", counter.flushes)
	}
	if wrapped.Quota() != nil {
		t.Fatal("WrapBackend 直包没有配额层 ⇒ Quota() 必须为 nil（不得伪装）")
	}

	for _, want := range []string{"Ping", "Stats", "OpenURL", "PresignedURL", "Settings", "UpdateSettings",
		"RefreshIndex", "BlobResolver", "StartMetaPrewarm", "RefreshPhase",
		"RepairChunksFromMetaSource", "RepairChunksFromParity"} {
		found := false
		for _, c := range be.calls {
			if c == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("backend 能力 %s 未透传（calls=%v）", want, be.calls)
		}
	}
}

// TestBackendFwd_FallbacksAreHonest：inner 未实现 ⇒ 哨兵/nil/空串，调用方可判定「不支持」。
func TestBackendFwd_FallbacksAreHonest(t *testing.T) {
	t.Parallel()
	wrapped := WrapBackend(&bareBackend{fs: &fakeInner{sizes: map[string]int64{}}}, &fakeCounter{capacity: 10})
	ctx := t.Context()

	if err := wrapped.Ping(ctx); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("Ping 未实现 ⇒ ErrUnsupported: %v", err)
	}
	if st, err := wrapped.Stats(ctx); !errors.Is(err, syncpkg.ErrUnsupported) || st != nil {
		t.Fatalf("Stats 未实现 ⇒ (nil, ErrUnsupported): %+v %v", st, err)
	}
	if rc, err := wrapped.OpenURL(ctx, "u"); !errors.Is(err, syncpkg.ErrUnsupported) || rc != nil {
		t.Fatalf("OpenURL 未实现 ⇒ (nil, ErrUnsupported): %v", err)
	}
	if u, err := wrapped.PresignedURL(ctx, "a", "GET", 1); !errors.Is(err, syncpkg.ErrUnsupported) || u != "" {
		t.Fatalf("PresignedURL 未实现 ⇒ (\"\", ErrUnsupported): %q %v", u, err)
	}
	if ss, err := wrapped.Settings(ctx); !errors.Is(err, syncpkg.ErrUnsupported) || ss != nil {
		t.Fatalf("Settings 未实现 ⇒ ErrUnsupported（不得返回空列表冒充「无可调配置」）: %v", err)
	}
	if err := wrapped.UpdateSettings(ctx, "s", nil); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("UpdateSettings 未实现 ⇒ ErrUnsupported: %v", err)
	}
	// RefreshIndex 有专用哨兵：调用方据此区分「不支持」与「重建失败」。
	if err := wrapped.RefreshIndex(ctx); !errors.Is(err, registry.ErrIndexRefreshNotImplemented) {
		t.Fatalf("RefreshIndex 未实现 ⇒ ErrIndexRefreshNotImplemented: %v", err)
	}
	if got := wrapped.BlobResolver(); got != nil {
		t.Fatalf("BlobResolver 未实现 ⇒ nil: %v", got)
	}
	wrapped.StartMetaPrewarm(ctx) // 无返回值 ⇒ 静默 no-op
	if got := wrapped.RefreshPhase(); got != "" {
		t.Fatalf("RefreshPhase 未实现 ⇒ 空串: %q", got)
	}
	if rep, err := wrapped.RepairChunksFromMetaSource(ctx, "a", "/bak", true, nil); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("RepairChunksFromMetaSource 未实现 ⇒ ErrUnsupported: %+v %v", rep, err)
	}
}
