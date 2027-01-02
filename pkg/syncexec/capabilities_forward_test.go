// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncexec

// capabilities_forward_test.go 覆盖 `quotaLocalFS` 的**能力转发面**与 Executor 的小接口
// （capabilities.go 全部方法此前 0 覆盖）：
// 本层只是「pull 本地写侧配额感知」装饰器，其余可选能力必须**透明转发**；漏转发 ⇒ 上层
// `fs.(能力)` 断言恒 false ⇒ 静默降级（批量校验/秒传/直链/审查全被悄悄跳过）。
// 底层未实现 ⇒ 按各能力约定回报（ErrUnsupported / nil / false），不得伪装成功。

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/quota"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
)

// allCapsInner 实现 quotaLocalFS 转发涉及的全部可选能力（键原样记录，便于断言「不映射」）。
type allCapsInner struct {
	calls    []string
	quotaGot bool
	exempt   bool
}

func (f *allCapsInner) rec(op string) { f.calls = append(f.calls, op) }

func (f *allCapsInner) ListDir(_ context.Context, p string) ([]syncpkg.Entry, error) {
	f.rec("ListDir:" + p)
	return []syncpkg.Entry{{Path: p + "/a.txt"}}, nil
}
func (f *allCapsInner) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	f.rec("Stat:" + p)
	return &syncpkg.Entry{Path: p}, nil
}
func (f *allCapsInner) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	f.rec("OpenRead:" + p)
	return io.NopCloser(strings.NewReader("x")), nil
}
func (f *allCapsInner) WriteFile(_ context.Context, _ syncpkg.LogicalKey, p string, _ io.Reader, _, _ int64) error {
	f.rec("WriteFile:" + p)
	return nil
}
func (f *allCapsInner) Rename(_ context.Context, from, to string) error {
	f.rec("Rename:" + from + "->" + to)
	return nil
}
func (f *allCapsInner) Delete(_ context.Context, p string) error {
	f.rec("Delete:" + p)
	return nil
}
func (f *allCapsInner) MakeDir(_ context.Context, p string) error {
	f.rec("MakeDir:" + p)
	return nil
}

func (f *allCapsInner) ListDirWithMD5(_ context.Context, p string) ([]syncpkg.Entry, error) {
	f.rec("ListDirWithMD5:" + p)
	return []syncpkg.Entry{{Path: p + "/m.txt", Checksum: "abc"}}, nil
}
func (f *allCapsInner) ListDirNames(_ context.Context, p string) ([]syncpkg.Entry, error) {
	f.rec("ListDirNames:" + p)
	return []syncpkg.Entry{{Path: p + "/n.txt"}}, nil
}
func (f *allCapsInner) SourceStat(_ context.Context, p string) (*syncpkg.Entry, error) {
	f.rec("SourceStat:" + p)
	return &syncpkg.Entry{Path: p}, nil
}
func (f *allCapsInner) WriteIfAbsent(_ context.Context, p string, _ io.Reader, _, _ int64) (bool, error) {
	f.rec("WriteIfAbsent:" + p)
	return true, nil
}
func (f *allCapsInner) WriteFromStagedPath(_ context.Context, rel, staged string, _, _ int64) error {
	f.rec("WriteFromStagedPath:" + rel + "|" + staged)
	return nil
}
func (f *allCapsInner) Move(_ context.Context, from, to string) error {
	f.rec("Move:" + from + "->" + to)
	return nil
}
func (f *allCapsInner) Copy(_ context.Context, from, to string) error {
	f.rec("Copy:" + from + "->" + to)
	return nil
}
func (f *allCapsInner) Link(_ context.Context, from, to string) error {
	f.rec("Link:" + from + "->" + to)
	return nil
}
func (f *allCapsInner) ReserveSpace(_ context.Context, p string, _ int64) error {
	f.rec("ReserveSpace:" + p)
	return nil
}
func (f *allCapsInner) OpenRangeRead(_ context.Context, p string, _, size int64) (io.ReadCloser, error) {
	f.rec("OpenRangeRead:" + p)
	return io.NopCloser(strings.NewReader(strings.Repeat("x", int(size)))), nil
}
func (f *allCapsInner) DirectURL(_ context.Context, rel string) (string, bool, error) {
	f.rec("DirectURL:" + rel)
	return "https://example.com/" + rel, true, nil
}
func (f *allCapsInner) FileMeta(_ context.Context, rel string) (*meta.FileMeta, error) {
	f.rec("FileMeta:" + rel)
	return &meta.FileMeta{Size: 4}, nil
}
func (f *allCapsInner) ChecksumAndSize(_ context.Context, rel string) (string, int64, error) {
	f.rec("ChecksumAndSize:" + rel)
	return "sum", 4, nil
}
func (f *allCapsInner) RegisterMeta(_ context.Context, rel string, _ int64, _ string, _ int64, _ map[string]any) error {
	f.rec("RegisterMeta:" + rel)
	return nil
}
func (f *allCapsInner) UpdateMetaExtra(_ context.Context, rel string, _ map[string]any) error {
	f.rec("UpdateMetaExtra:" + rel)
	return nil
}
func (f *allCapsInner) IsLocalVolume() bool { return true }
func (f *allCapsInner) ExemptStagingQuota() bool {
	return f.exempt
}
func (f *allCapsInner) WithStagingQuota(syncpkg.StagingQuotaTracker) { f.quotaGot = true }
func (f *allCapsInner) Trace(_ context.Context, rel string, _ syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	f.rec("Trace:" + rel)
	return &syncpkg.PathTrace{Rel: rel}, nil
}
func (f *allCapsInner) Explain(_ context.Context, rel string, _ syncpkg.InspectMode) (*syncpkg.RealExplanation, error) {
	f.rec("Explain:" + rel)
	return &syncpkg.RealExplanation{RealPath: rel}, nil
}
func (f *allCapsInner) TraceTree(_ context.Context, rel string, _ int, _ syncpkg.InspectMode) (*syncpkg.PathTrace, error) {
	f.rec("TraceTree:" + rel)
	return &syncpkg.PathTrace{Rel: rel}, nil
}
func (f *allCapsInner) CleanupStaleDirMeta(_ context.Context, container string) (int, error) {
	f.rec("Cleanup:" + container)
	return 2, nil
}
func (f *allCapsInner) InvalidateCachedObject(_ context.Context, rel string) error {
	f.rec("Invalidate:" + rel)
	return nil
}
func (f *allCapsInner) VerifyMany(_ context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	f.rec("VerifyMany")
	out := make([]syncpkg.VerifyResult, len(items))
	for i, it := range items {
		out[i] = syncpkg.VerifyResult{Item: it, State: syncpkg.VerifyOK}
	}
	return out
}
func (f *allCapsInner) RapidRefresh(_ context.Context, _ syncpkg.VerifyItem) (bool, error) {
	f.rec("RapidRefresh")
	return true, nil
}
func (f *allCapsInner) LookupByChecksum(sum string) []string {
	f.rec("Lookup:" + sum)
	return []string{"p"}
}
func (f *allCapsInner) OrphanChunks(context.Context) (syncpkg.OrphanReport, error) {
	f.rec("OrphanChunks")
	return syncpkg.OrphanReport{Containers: 3}, nil
}
func (f *allCapsInner) AuditMeta(context.Context) (syncpkg.MetaAuditReport, error) {
	f.rec("AuditMeta")
	return syncpkg.MetaAuditReport{Containers: 6}, nil
}

// bareInner 只实现 FS 基础面（没有任何可选能力）。
type bareInner struct{}

func (bareInner) ListDir(_ context.Context, p string) ([]syncpkg.Entry, error) {
	return []syncpkg.Entry{{Path: p + "/a.txt"}}, nil
}
func (bareInner) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	return &syncpkg.Entry{Path: p}, nil
}
func (bareInner) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (bareInner) WriteFile(context.Context, syncpkg.LogicalKey, string, io.Reader, int64, int64) error {
	return nil
}
func (bareInner) Rename(context.Context, string, string) error { return nil }
func (bareInner) Delete(context.Context, string) error         { return nil }
func (bareInner) MakeDir(context.Context, string) error        { return nil }

// TestQuotaLocalFS_ForwardsCapabilities 锁定全部可选能力**原样键**委托（quotaLocalFS 不是
// 键空间装饰器，键不得改写）。
func TestQuotaLocalFS_ForwardsCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := &allCapsInner{}
	q := &quotaLocalFS{inner: inner}

	if q.Inner() != inner {
		t.Error("Inner 应返回被包装 FS")
	}
	// 基础 7 方法。
	if _, err := q.ListDir(ctx, "d"); err != nil {
		t.Errorf("ListDir: %v", err)
	}
	if _, err := q.Stat(ctx, "d"); err != nil {
		t.Errorf("Stat: %v", err)
	}
	rc, err := q.OpenRead(ctx, "f")
	if err != nil {
		t.Errorf("OpenRead: %v", err)
	}
	_ = rc.Close()
	if err := q.Rename(ctx, "a", "b"); err != nil {
		t.Errorf("Rename: %v", err)
	}
	if err := q.Delete(ctx, "a"); err != nil {
		t.Errorf("Delete: %v", err)
	}
	if err := q.MakeDir(ctx, "d"); err != nil {
		t.Errorf("MakeDir: %v", err)
	}
	// 可选能力。
	if es, err := q.ListDirWithMD5(ctx, "d"); err != nil || len(es) != 1 || es[0].Checksum != "abc" {
		t.Errorf("ListDirWithMD5: %v / %v", es, err)
	}
	if _, err := q.ListDirNames(ctx, "d"); err != nil {
		t.Errorf("ListDirNames: %v", err)
	}
	if _, err := q.SourceStat(ctx, "f"); err != nil {
		t.Errorf("SourceStat: %v", err)
	}
	if ok, err := q.WriteIfAbsent(ctx, "f", strings.NewReader("x"), 1, 0); !ok || err != nil {
		t.Errorf("WriteIfAbsent: %v / %v", ok, err)
	}
	if err := q.WriteFromStagedPath(ctx, "f", "/tmp/s", 1, 0); err != nil {
		t.Errorf("WriteFromStagedPath: %v", err)
	}
	if err := q.Move(ctx, "a", "b"); err != nil {
		t.Errorf("Move: %v", err)
	}
	if err := q.Copy(ctx, "a", "b"); err != nil {
		t.Errorf("Copy: %v", err)
	}
	if err := q.Link(ctx, "a", "b"); err != nil {
		t.Errorf("Link: %v", err)
	}
	if err := q.ReserveSpace(ctx, "f", 10); err != nil {
		t.Errorf("ReserveSpace: %v", err)
	}
	if rrc, rerr := q.OpenRangeRead(ctx, "f", 0, 2); rerr != nil {
		t.Errorf("OpenRangeRead: %v", rerr)
	} else {
		_ = rrc.Close()
	}
	if u, ok, derr := q.DirectURL(ctx, "f"); derr != nil || !ok || u == "" {
		t.Errorf("DirectURL: %q/%v/%v", u, ok, derr)
	}
	if fm, ferr := q.FileMeta(ctx, "f"); ferr != nil || fm == nil {
		t.Errorf("FileMeta: %v / %v", fm, ferr)
	}
	if sum, sz, cerr := q.ChecksumAndSize(ctx, "f"); cerr != nil || sz != 4 || sum != "sum" {
		t.Errorf("ChecksumAndSize: %q/%d/%v", sum, sz, cerr)
	}
	if rerr := q.RegisterMeta(ctx, "f", 1, "s", 0, nil); rerr != nil {
		t.Errorf("RegisterMeta: %v", rerr)
	}
	if uerr := q.UpdateMetaExtra(ctx, "f", nil); uerr != nil {
		t.Errorf("UpdateMetaExtra: %v", uerr)
	}
	if !q.IsLocalVolume() {
		t.Error("IsLocalVolume 应转发 true")
	}
	if q.ExemptStagingQuota() {
		t.Error("内层豁免 false 应转发 false")
	}
	inner.exempt = true
	if !q.ExemptStagingQuota() {
		t.Error("内层豁免 true 应转发 true")
	}
	q.WithStagingQuota(nil)
	if !inner.quotaGot {
		t.Error("WithStagingQuota 应转发到内层")
	}
	if _, terr := q.Trace(ctx, "r", syncpkg.InspectIndex); terr != nil {
		t.Errorf("Trace: %v", terr)
	}
	if _, eerr := q.Explain(ctx, "r", syncpkg.InspectDisk); eerr != nil {
		t.Errorf("Explain: %v", eerr)
	}
	if _, tterr := q.TraceTree(ctx, "r", 2, syncpkg.InspectIndex); tterr != nil {
		t.Errorf("TraceTree: %v", tterr)
	}
	if n, cerr := q.CleanupStaleDirMeta(ctx, "c"); cerr != nil || n != 2 {
		t.Errorf("CleanupStaleDirMeta: %d / %v", n, cerr)
	}
	if ierr := q.InvalidateCachedObject(ctx, "r"); ierr != nil {
		t.Errorf("InvalidateCachedObject: %v", ierr)
	}
	if res := q.VerifyMany(ctx, []syncpkg.VerifyItem{{Key: "k"}}); len(res) != 1 || res[0].State != syncpkg.VerifyOK {
		t.Errorf("VerifyMany: %+v", res)
	}
	if hit, rerr := q.RapidRefresh(ctx, syncpkg.VerifyItem{Key: "k"}); rerr != nil || !hit {
		t.Errorf("RapidRefresh: %v / %v", hit, rerr)
	}
	if got := q.LookupByChecksum("sum"); len(got) != 1 || got[0] != "p" {
		t.Errorf("LookupByChecksum: %v", got)
	}
	if rep, oerr := q.OrphanChunks(ctx); oerr != nil || rep.Containers != 3 {
		t.Errorf("OrphanChunks: %+v / %v", rep, oerr)
	}
	if rep, aerr := q.AuditMeta(ctx); aerr != nil || rep.Containers != 6 {
		t.Errorf("AuditMeta: %+v / %v", rep, aerr)
	}

	// 委托记录齐全（抽查关键项：键未被改写）。
	joined := strings.Join(inner.calls, ",")
	for _, want := range []string{"ListDir:d", "Move:a->b", "Lookup:sum", "Trace:r", "OrphanChunks", "AuditMeta"} {
		if !strings.Contains(joined, want) {
			t.Errorf("缺少委托记录 %q（got %s）", want, joined)
		}
	}
}

// TestQuotaLocalFS_UnsupportedInner 锁定「底层无能力」时的约定回报：
// ErrUnsupported（不得伪装成功）/ nil（无法判定）/ false（默认外部卷）。
func TestQuotaLocalFS_UnsupportedInner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	q := &quotaLocalFS{inner: bareInner{}}

	// 带回落的能力：ListDirWithMD5 / ListDirNames / SourceStat 回落基础面。
	if es, err := q.ListDirWithMD5(ctx, "d"); err != nil || len(es) != 1 {
		t.Errorf("ListDirWithMD5 应回落 ListDir: %v / %v", es, err)
	}
	if es, err := q.ListDirNames(ctx, "d"); err != nil || len(es) != 1 {
		t.Errorf("ListDirNames 应回落 ListDir: %v / %v", es, err)
	}
	if _, err := q.SourceStat(ctx, "f"); err != nil {
		t.Errorf("SourceStat 应回落 Stat: %v", err)
	}
	// 其余：ErrUnsupported / nil / false。
	if _, err := q.WriteIfAbsent(ctx, "f", strings.NewReader("x"), 1, 0); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("WriteIfAbsent 无能力应 ErrUnsupported，got %v", err)
	}
	if err := q.WriteFromStagedPath(ctx, "f", "/s", 1, 0); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("WriteFromStagedPath 无能力应 ErrUnsupported，got %v", err)
	}
	if err := q.Move(ctx, "a", "b"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("Move 无能力应 ErrUnsupported，got %v", err)
	}
	if err := q.Copy(ctx, "a", "b"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("Copy 无能力应 ErrUnsupported，got %v", err)
	}
	if err := q.Link(ctx, "a", "b"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("Link 无能力应 ErrUnsupported，got %v", err)
	}
	if err := q.ReserveSpace(ctx, "f", 1); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("ReserveSpace 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := q.OpenRangeRead(ctx, "f", 0, 1); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("OpenRangeRead 无能力应 ErrUnsupported，got %v", err)
	}
	if _, _, err := q.DirectURL(ctx, "f"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("DirectURL 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := q.FileMeta(ctx, "f"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("FileMeta 无能力应 ErrUnsupported，got %v", err)
	}
	if _, _, err := q.ChecksumAndSize(ctx, "f"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("ChecksumAndSize 无能力应 ErrUnsupported，got %v", err)
	}
	if err := q.RegisterMeta(ctx, "f", 1, "s", 0, nil); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("RegisterMeta 无能力应 ErrUnsupported，got %v", err)
	}
	if err := q.UpdateMetaExtra(ctx, "f", nil); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("UpdateMetaExtra 无能力应 ErrUnsupported，got %v", err)
	}
	if q.IsLocalVolume() {
		t.Error("无能力应 false（默认外部卷）")
	}
	if q.ExemptStagingQuota() {
		t.Error("无豁免能力应 false（默认强制 gate）")
	}
	q.WithStagingQuota(nil) // 不可注入 ⇒ 静默跳过
	if _, err := q.Trace(ctx, "r", syncpkg.InspectIndex); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("Trace 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := q.Explain(ctx, "r", syncpkg.InspectIndex); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("Explain 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := q.TraceTree(ctx, "r", 2, syncpkg.InspectIndex); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("TraceTree 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := q.CleanupStaleDirMeta(ctx, "c"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("CleanupStaleDirMeta 无能力应 ErrUnsupported，got %v", err)
	}
	if err := q.InvalidateCachedObject(ctx, "r"); err != nil {
		t.Errorf("InvalidateCachedObject 无能力应 no-op(nil)，got %v", err)
	}
	if res := q.VerifyMany(ctx, []syncpkg.VerifyItem{{Key: "k"}}); res != nil {
		t.Errorf("VerifyMany 无能力应 nil（无法判定），got %+v", res)
	}
	if _, err := q.RapidRefresh(ctx, syncpkg.VerifyItem{Key: "k"}); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("RapidRefresh 无能力应 ErrUnsupported，got %v", err)
	}
	if got := q.LookupByChecksum("sum"); got != nil {
		t.Errorf("LookupByChecksum 无能力应 nil，got %v", got)
	}
	if _, err := q.OrphanChunks(ctx); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("OrphanChunks 无能力应 ErrUnsupported，got %v", err)
	}
	if _, err := q.AuditMeta(ctx); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Errorf("AuditMeta 无能力应 ErrUnsupported，got %v", err)
	}
}

// TestExecutor_SmallAccessors 覆盖 Executor 的小访问器与 setter（此前 0~66%）：
// SetScopeResolver、conflictRecorder（nil / 有索引 / 无 logger）、userRootFor 三态、
// scopeFor/tenantScope 回退、examScope 无解析器、physSize 三态。
func TestExecutor_SmallAccessors(t *testing.T) {
	t.Parallel()
	// SetScopeResolver 注入后 scopeFor 优先走 ScopeFor。
	var seen string
	e := &Executor{}
	e.SetScopeResolver(func(owner, rel string) *quota.Scope {
		seen = owner + "|" + rel
		return nil
	})
	if e.scopeFor("alice", "user/a.txt") != nil {
		t.Error("回调返回 nil 应透传 nil")
	}
	if seen != "alice|user/a.txt" {
		t.Errorf("ScopeFor 调用参数不符: %q", seen)
	}

	// 未注入 ScopeFor 时回落 TenantScope；两者皆无 ⇒ nil。
	e2 := &Executor{}
	if e2.scopeFor("alice", "user/a.txt") != nil {
		t.Error("无 resolver 应 nil")
	}
	if e2.tenantScope("alice") != nil {
		t.Error("无 TenantScope 应 nil")
	}

	// userRootFor 三态：未配置解析器 / 解析失败 / 成功。
	if _, err := e2.userRootFor("alice"); err == nil {
		t.Error("未配置 TenantRoot 应报错")
	}
	e3 := &Executor{TenantRoot: func(string) (string, string, bool) { return "", "", false }}
	if _, err := e3.userRootFor("alice"); err == nil {
		t.Error("租户不可用应报错")
	}
	e4 := &Executor{TenantRoot: func(owner string) (string, string, bool) {
		return "/data/" + owner + "/user", "/data/" + owner + "/meta", true
	}}
	if root, err := e4.userRootFor("alice"); err != nil || root != "/data/alice/user" {
		t.Errorf("userRootFor = %q / %v", root, err)
	}

	// conflictRecorder：无索引 ⇒ nil 回调；有索引 ⇒ 记录（Logger nil 也不 panic）。
	if rec := e2.conflictRecorder("alice"); rec != nil {
		t.Error("未注入 ConflictIndex 应返回 nil 回调")
	}
	idx, ierr := syncmgr.NewConflictIndex(t.TempDir())
	if ierr != nil {
		t.Fatalf("ConflictIndex: %v", ierr)
	}
	e5 := &Executor{ConflictIndex: idx}
	rec := e5.conflictRecorder("alice")
	if rec == nil {
		t.Fatal("注入 ConflictIndex 后应返回非 nil 回调")
	}
	rec(syncpkg.ConflictRecord{Path: "a.txt", HunkCount: 1, Timestamp: time.Now().UnixNano()})
	if got := len(idx.List("alice")); got != 1 {
		t.Fatalf("冲突记录应绑定任务 owner alice，got %d 条", got)
	}
	if got := len(idx.List("bob")); got != 0 {
		t.Fatalf("冲突记录不得对其它 owner 可见，got %d 条", got)
	}

	// physSize 三态：nil / 非正值 / 有折算。
	q := &quotaLocalFS{}
	if got := q.physSize(10); got != 10 {
		t.Errorf("无折算器应恒等，got %d", got)
	}
	q2 := &quotaLocalFS{phys: func(n int64) int64 { return n + 28 }}
	if got := q2.physSize(10); got != 38 {
		t.Errorf("应折算为 38，got %d", got)
	}
	if got := q2.physSize(0); got != 0 {
		t.Errorf("非正值不折算，got %d", got)
	}
	if got := q2.examScope("a.txt"); got != nil {
		t.Errorf("无 scopeFor 应 nil，got %v", got)
	}
}
