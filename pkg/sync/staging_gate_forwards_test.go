// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// staging_gate_forwards_test.go 覆盖 StagingQuotaGateFS 的**能力转发面**
// （ListDir/Stat/SourceStat/OpenRead/Rename/Delete/MakeDir 与全部可选能力此前 0 覆盖）：
// 本层只做 staging 配额门卫，其余语义一律透明转发；漏转发 ⇒ 上层类型断言恒 false ⇒ 静默降级。
// 底层未实现 ⇒ 按各能力约定回报（ErrUnsupported / nil / false），不得伪装成功。

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// gateAllFS 实现原 gate 转发涉及的全部接口，并把每次调用记进 calls。
type gateAllFS struct {
	bareCapsFS
	calls       []string
	quotaGot    bool
	exemptValue bool
}

func (f *gateAllFS) rec(op string) { f.calls = append(f.calls, op) }

// --- FS 基础面 ---

func (f *gateAllFS) ListDir(_ context.Context, path string) ([]Entry, error) {
	f.rec("ListDir:" + path)
	return []Entry{{Path: path + "/a.txt"}}, nil
}
func (f *gateAllFS) Stat(_ context.Context, path string) (*Entry, error) {
	f.rec("Stat:" + path)
	return &Entry{Path: path, IsDir: true}, nil
}
func (f *gateAllFS) OpenRead(_ context.Context, path string) (io.ReadCloser, error) {
	f.rec("OpenRead:" + path)
	return io.NopCloser(strings.NewReader("x")), nil
}
func (f *gateAllFS) WriteFile(_ context.Context, _ LogicalKey, path string, _ io.Reader, _, _ int64) error {
	f.rec("WriteFile:" + path)
	return nil
}
func (f *gateAllFS) Rename(_ context.Context, from, to string) error {
	f.rec("Rename:" + from + "->" + to)
	return nil
}
func (f *gateAllFS) Delete(_ context.Context, path string) error {
	f.rec("Delete:" + path)
	return nil
}
func (f *gateAllFS) MakeDir(_ context.Context, path string) error {
	f.rec("MakeDir:" + path)
	return nil
}

// --- 可选能力 ---

func (f *gateAllFS) SourceStat(_ context.Context, path string) (*Entry, error) {
	f.rec("SourceStat:" + path)
	return &Entry{Path: path}, nil
}
func (f *gateAllFS) ReserveSpace(_ context.Context, path string, _ int64) error {
	f.rec("ReserveSpace:" + path)
	return nil
}
func (f *gateAllFS) LookupByChecksum(checksum string) []string {
	f.rec("Lookup:" + checksum)
	return []string{"p"}
}
func (f *gateAllFS) IsLocalVolume() bool {
	f.rec("IsLocalVolume")
	return true
}
func (f *gateAllFS) WriteFromStagedPath(_ context.Context, rel, staged string, _, _ int64) error {
	f.rec("WriteFromStagedPath:" + rel + "|" + staged)
	return nil
}
func (f *gateAllFS) Move(_ context.Context, from, to string) error {
	f.rec("Move:" + from + "->" + to)
	return nil
}
func (f *gateAllFS) Copy(_ context.Context, from, to string) error {
	f.rec("Copy:" + from + "->" + to)
	return nil
}
func (f *gateAllFS) Link(_ context.Context, from, to string) error {
	f.rec("Link:" + from + "->" + to)
	return nil
}
func (f *gateAllFS) OpenRangeRead(_ context.Context, path string, _, size int64) (io.ReadCloser, error) {
	f.rec("OpenRangeRead:" + path)
	return io.NopCloser(strings.NewReader(strings.Repeat("x", int(size)))), nil
}
func (f *gateAllFS) DirectURL(_ context.Context, rel string) (string, bool, error) {
	f.rec("DirectURL:" + rel)
	return "https://example.com/" + rel, true, nil
}
func (f *gateAllFS) FileMeta(_ context.Context, rel string) (*meta.FileMeta, error) {
	f.rec("FileMeta:" + rel)
	return &meta.FileMeta{Size: 3}, nil
}
func (f *gateAllFS) ChecksumAndSize(_ context.Context, rel string) (string, int64, error) {
	f.rec("ChecksumAndSize:" + rel)
	return strings.Repeat("a", 64), 3, nil
}
func (f *gateAllFS) RegisterMeta(_ context.Context, rel string, _ int64, _ string, _ int64, _ map[string]any) error {
	f.rec("RegisterMeta:" + rel)
	return nil
}
func (f *gateAllFS) UpdateMetaExtra(_ context.Context, rel string, _ map[string]any) error {
	f.rec("UpdateMetaExtra:" + rel)
	return nil
}
func (f *gateAllFS) WithStagingQuota(StagingQuotaTracker) { f.quotaGot = true }
func (f *gateAllFS) ExemptStagingQuota() bool             { return f.exemptValue }
func (f *gateAllFS) ListDirNames(_ context.Context, path string) ([]Entry, error) {
	f.rec("ListDirNames:" + path)
	return []Entry{{Path: path + "/n.txt", Name: "n.txt"}}, nil
}
func (f *gateAllFS) ListDirWithMD5(_ context.Context, path string) ([]Entry, error) {
	f.rec("ListDirWithMD5:" + path)
	return []Entry{{Path: path + "/m.txt", Name: "m.txt", Checksum: "abc"}}, nil
}
func (f *gateAllFS) VerifyMany(_ context.Context, items []VerifyItem) []VerifyResult {
	f.rec("VerifyMany")
	out := make([]VerifyResult, len(items))
	for i, it := range items {
		out[i] = VerifyResult{Item: it, State: VerifyOK}
	}
	return out
}
func (f *gateAllFS) RapidRefresh(_ context.Context, _ VerifyItem) (bool, error) {
	f.rec("RapidRefresh")
	return true, nil
}
func (f *gateAllFS) Trace(_ context.Context, rel string, _ InspectMode) (*PathTrace, error) {
	f.rec("Trace:" + rel)
	return &PathTrace{Rel: rel}, nil
}
func (f *gateAllFS) Explain(_ context.Context, rel string, _ InspectMode) (*RealExplanation, error) {
	f.rec("Explain:" + rel)
	return &RealExplanation{RealPath: rel}, nil
}
func (f *gateAllFS) TraceTree(_ context.Context, rel string, _ int, _ InspectMode) (*PathTrace, error) {
	f.rec("TraceTree:" + rel)
	return &PathTrace{Rel: rel}, nil
}
func (f *gateAllFS) CleanupStaleDirMeta(_ context.Context, container string) (int, error) {
	f.rec("Cleanup:" + container)
	return 1, nil
}
func (f *gateAllFS) InvalidateCachedObject(_ context.Context, rel string) error {
	f.rec("Invalidate:" + rel)
	return nil
}
func (f *gateAllFS) OrphanChunks(context.Context) (OrphanReport, error) {
	f.rec("OrphanChunks")
	return OrphanReport{Containers: 2}, nil
}
func (f *gateAllFS) AuditMeta(context.Context) (MetaAuditReport, error) {
	f.rec("AuditMeta")
	return MetaAuditReport{Containers: 5}, nil
}

// TestStagingQuotaGate_ForwardsBasicAndMeta 锁定基础面与路径相关可选能力的转发（键**不加前缀**：
// gate 不是键空间装饰器，必须原样透传，否则上层按视图键读写会落错位置）。
func TestStagingQuotaGate_ForwardsBasicAndMeta(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := &gateAllFS{}
	g := WrapStagingQuota(inner, nil)

	if _, err := g.ListDir(ctx, "dir"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if e, err := g.Stat(ctx, "a"); err != nil || e == nil {
		t.Fatalf("Stat: %+v / %v", e, err)
	}
	if e, err := g.SourceStat(ctx, "a"); err != nil || e == nil {
		t.Fatalf("SourceStat: %+v / %v", e, err)
	}
	rc, oerr := g.OpenRead(ctx, "a")
	if oerr != nil {
		t.Fatalf("OpenRead: %v", oerr)
	}
	_ = rc.Close()
	if rerr := g.Rename(ctx, "a", "b"); rerr != nil {
		t.Fatalf("Rename: %v", rerr)
	}
	if derr := g.Delete(ctx, "a"); derr != nil {
		t.Fatalf("Delete: %v", derr)
	}
	if merr := g.MakeDir(ctx, "d"); merr != nil {
		t.Fatalf("MakeDir: %v", merr)
	}
	if serr := g.ReserveSpace(ctx, "big", 10); serr != nil {
		t.Fatalf("ReserveSpace: %v", serr)
	}
	if got := g.LookupByChecksum("sum"); len(got) != 1 || got[0] != "p" {
		t.Errorf("LookupByChecksum = %v", got)
	}
	if !g.IsLocalVolume() {
		t.Error("IsLocalVolume 应转发 true")
	}
	if err := g.WriteFromStagedPath(ctx, "rel", "/tmp/s", 3, 0); err != nil {
		t.Fatalf("WriteFromStagedPath: %v", err)
	}
	if err := g.Move(ctx, "a", "b"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if err := g.Copy(ctx, "a", "b"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if err := g.Link(ctx, "a", "b"); err != nil {
		t.Fatalf("Link: %v", err)
	}
	rrc, err := g.OpenRangeRead(ctx, "a", 0, 2)
	if err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	_ = rrc.Close()
	if u, ok, derr := g.DirectURL(ctx, "a"); derr != nil || !ok || u == "" {
		t.Errorf("DirectURL: %q/%v/%v", u, ok, derr)
	}
	if fm, ferr := g.FileMeta(ctx, "a"); ferr != nil || fm == nil {
		t.Errorf("FileMeta: %+v / %v", fm, ferr)
	}
	if sum, sz, cerr := g.ChecksumAndSize(ctx, "a"); cerr != nil || sz != 3 || sum == "" {
		t.Errorf("ChecksumAndSize: %q/%d/%v", sum, sz, cerr)
	}
	if rerr := g.RegisterMeta(ctx, "a", 1, "s", 0, nil); rerr != nil {
		t.Errorf("RegisterMeta: %v", rerr)
	}
	if uerr := g.UpdateMetaExtra(ctx, "a", nil); uerr != nil {
		t.Errorf("UpdateMetaExtra: %v", uerr)
	}

	want := []string{
		"ListDir:dir", "Stat:a", "SourceStat:a", "OpenRead:a", "Rename:a->b", "Delete:a", "MakeDir:d",
		"ReserveSpace:big", "Lookup:sum", "IsLocalVolume", "WriteFromStagedPath:rel|/tmp/s",
		"Move:a->b", "Copy:a->b", "Link:a->b", "OpenRangeRead:a", "DirectURL:a", "FileMeta:a",
		"ChecksumAndSize:a", "RegisterMeta:a", "UpdateMetaExtra:a",
	}
	if strings.Join(inner.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("转发顺序/键不符:\n got  %v\n want %v", inner.calls, want)
	}
}

// TestStagingQuotaGate_ForwardsListAndAudit 锁定列举/批量校验/审查/审计/缓存失效的转发。
func TestStagingQuotaGate_ForwardsListAndAudit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := &gateAllFS{}
	g := WrapStagingQuota(inner, nil)

	if es, err := g.ListDirNames(ctx, "d"); err != nil || len(es) != 1 {
		t.Errorf("ListDirNames: %v / %v", es, err)
	}
	if es, err := g.ListDirWithMD5(ctx, "d"); err != nil || len(es) != 1 || es[0].Checksum != "abc" {
		t.Errorf("ListDirWithMD5: %v / %v", es, err)
	}
	if res := g.VerifyMany(ctx, []VerifyItem{{Key: "k"}}); len(res) != 1 || res[0].State != VerifyOK {
		t.Errorf("VerifyMany: %+v", res)
	}
	if hit, err := g.RapidRefresh(ctx, VerifyItem{Key: "k"}); err != nil || !hit {
		t.Errorf("RapidRefresh: %v / %v", hit, err)
	}
	if tr, err := g.Trace(ctx, "r", InspectIndex); err != nil || tr == nil {
		t.Errorf("Trace: %+v / %v", tr, err)
	}
	if ex, err := g.Explain(ctx, "r", InspectDisk); err != nil || ex == nil {
		t.Errorf("Explain: %+v / %v", ex, err)
	}
	if tt, err := g.TraceTree(ctx, "r", 2, InspectIndex); err != nil || tt == nil {
		t.Errorf("TraceTree: %+v / %v", tt, err)
	}
	if n, err := g.CleanupStaleDirMeta(ctx, "c"); err != nil || n != 1 {
		t.Errorf("CleanupStaleDirMeta: %d / %v", n, err)
	}
	if err := g.InvalidateCachedObject(ctx, "r"); err != nil {
		t.Errorf("InvalidateCachedObject: %v", err)
	}
	if rep, err := g.OrphanChunks(ctx); err != nil || rep.Containers != 2 {
		t.Errorf("OrphanChunks: %+v / %v", rep, err)
	}
	if rep, err := g.AuditMeta(ctx); err != nil || rep.Containers != 5 {
		t.Errorf("AuditMeta: %+v / %v", rep, err)
	}

	// 配额注入与豁免自述：可注入 ⇒ 透传；不可注入 ⇒ 不 panic。
	tracker := &fakeStagingQuota{}
	g.WithStagingQuota(tracker)
	if !inner.quotaGot {
		t.Error("WithStagingQuota 应转发到内层")
	}
	if g.ExemptStagingQuota() {
		t.Error("内层未豁免时应 false")
	}
	inner.exemptValue = true
	if !g.ExemptStagingQuota() {
		t.Error("内层豁免为真时应转发 true")
	}
	bare := WrapStagingQuota(&bareCapsFS{}, nil)
	bare.WithStagingQuota(tracker) // 内层不可注入 ⇒ 静默跳过
	if bare.ExemptStagingQuota() {
		t.Error("内层未实现豁免时应 false（默认强制 gate）")
	}
}

// TestStagingQuotaGate_UnsupportedInner 锁定「底层无能力」时各转发的约定返回值：
// ErrUnsupported（不得伪装成功）/ nil（无法判定）/ false（默认外部卷）。
func TestStagingQuotaGate_UnsupportedInner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g := WrapStagingQuota(&noMethodGateFS{}, nil)

	if err := g.ReserveSpace(ctx, "p", 1); !errors.Is(err, ErrUnsupported) {
		t.Errorf("ReserveSpace 无能力应 ErrUnsupported，got %v", err)
	}
	if got := g.LookupByChecksum("x"); got != nil {
		t.Errorf("LookupByChecksum 无能力应 nil，got %v", got)
	}
	if g.IsLocalVolume() {
		t.Error("IsLocalVolume 无能力应 false（默认外部卷）")
	}
	if err := g.WriteFromStagedPath(ctx, "r", "/s", 1, 0); !errors.Is(err, ErrUnsupported) {
		t.Errorf("WriteFromStagedPath 无能力应 ErrUnsupported，got %v", err)
	}
	if err := g.Move(ctx, "a", "b"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Move 无能力应 ErrUnsupported，got %v", err)
	}
	if err := g.Copy(ctx, "a", "b"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Copy 无能力应 ErrUnsupported，got %v", err)
	}
	if err := g.Link(ctx, "a", "b"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Link 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := g.OpenRangeRead(ctx, "a", 0, 1); !errors.Is(err, ErrUnsupported) {
		t.Errorf("OpenRangeRead 无能力应 ErrUnsupported，got %v", err)
	}
	if _, _, err := g.DirectURL(ctx, "a"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("DirectURL 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := g.FileMeta(ctx, "a"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("FileMeta 无能力应 ErrUnsupported，got %v", err)
	}
	if _, _, err := g.ChecksumAndSize(ctx, "a"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("ChecksumAndSize 无能力应 ErrUnsupported，got %v", err)
	}
	if err := g.RegisterMeta(ctx, "a", 1, "s", 0, nil); !errors.Is(err, ErrUnsupported) {
		t.Errorf("RegisterMeta 无能力应 ErrUnsupported，got %v", err)
	}
	if err := g.UpdateMetaExtra(ctx, "a", nil); !errors.Is(err, ErrUnsupported) {
		t.Errorf("UpdateMetaExtra 无能力应 ErrUnsupported，got %v", err)
	}
	if res := g.VerifyMany(ctx, []VerifyItem{{Key: "k"}}); res != nil {
		t.Errorf("VerifyMany 无能力应 nil（无法判定），got %+v", res)
	}
	if _, err := g.RapidRefresh(ctx, VerifyItem{Key: "k"}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("RapidRefresh 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := g.Trace(ctx, "r", InspectIndex); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Trace 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := g.Explain(ctx, "r", InspectIndex); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Explain 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := g.TraceTree(ctx, "r", 2, InspectIndex); !errors.Is(err, ErrUnsupported) {
		t.Errorf("TraceTree 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := g.CleanupStaleDirMeta(ctx, "c"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("CleanupStaleDirMeta 无能力应 ErrUnsupported，got %v", err)
	}
	if err := g.InvalidateCachedObject(ctx, "r"); err != nil {
		t.Errorf("InvalidateCachedObject 无能力应 no-op(nil)，got %v", err)
	}
	if _, err := g.OrphanChunks(ctx); !errors.Is(err, ErrUnsupported) {
		t.Errorf("OrphanChunks 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := g.AuditMeta(ctx); !errors.Is(err, ErrUnsupported) {
		t.Errorf("AuditMeta 无能力应 ErrUnsupported，got %v", err)
	}
	// 列举回落：无 NameLister/MD5Lister ⇒ 回落 ListDir。
	if es, err := g.ListDirNames(ctx, "d"); err != nil || len(es) != 1 || es[0].Path != "d/a.txt" {
		t.Errorf("ListDirNames 应回落 ListDir: %v / %v", es, err)
	}
	if es, err := g.ListDirWithMD5(ctx, "d"); err != nil || len(es) != 1 || es[0].Path != "d/a.txt" {
		t.Errorf("ListDirWithMD5 应回落 ListDir: %v / %v", es, err)
	}
	_ = time.Now
}

// noMethodGateFS 只实现 FS 基础面（ListDir/Stat），不实现任何可选能力。
// 注意：内嵌 bareCapsFS 的 nil FS 在未实现方法上会 panic ⇒ 需实现基础面。
type noMethodGateFS struct{ bareCapsFS }

func (noMethodGateFS) ListDir(_ context.Context, path string) ([]Entry, error) {
	return []Entry{{Path: path + "/a.txt"}}, nil
}
func (noMethodGateFS) Stat(_ context.Context, path string) (*Entry, error) {
	return &Entry{Path: path}, nil
}
