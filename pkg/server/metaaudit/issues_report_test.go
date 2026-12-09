// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// meta_audit_issues_test.go 钉住「分块缺失必须登记为可定位的事项」（2026-12-04 真机）。
//
// 真机：`meta-audit` 报 `missing_chunks=28`（28 个文件不可读），此前只存在于手动响应里
// ⇒ `/api/issues` 看不到「哪些文件需要重传」。

import (
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/issues"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestMissingChunkIssues_MapsOwnersToItems 每个缺失文件一条事项（去重 + 带处置建议）。
func TestMissingChunkIssues_MapsOwnersToItems(t *testing.T) {
	t.Parallel()
	rep := syncpkg.MetaAuditReport{
		MissingChunks:  3,
		MissingSamples: []string{"ctr/AAA", "ctr/BBB"},
		MissingOwners:  []string{"a/one.mp4", "a/two.mp4", "a/one.mp4", "  "},
	}
	items := missingChunkIssues(rep)
	if len(items) != 2 {
		t.Fatalf("应按文件去重登记 2 条（空路径跳过）：%+v", items)
	}
	if items[0].Path != "a/one.mp4" || items[1].Path != "a/two.mp4" {
		t.Fatalf("路径映射不符：%+v", items)
	}
	for _, it := range items {
		if !strings.Contains(it.Detail, "重传") {
			t.Fatalf("detail 必须给出处置方式（从源重传）：%q", it.Detail)
		}
		if !strings.Contains(it.Detail, "ctr/AAA") {
			t.Fatalf("detail 应含分块样例便于核对：%q", it.Detail)
		}
	}
}

// TestMissingChunkIssues_NoMissingNoItems 没有缺失 ⇒ 不产生事项（不得空报）。
func TestMissingChunkIssues_NoMissingNoItems(t *testing.T) {
	t.Parallel()
	if got := missingChunkIssues(syncpkg.MetaAuditReport{MissingOwners: []string{"a/x"}}); len(got) != 0 {
		t.Fatalf("missing_chunks=0 时不得登记事项：%+v", got)
	}
	if got := missingChunkIssues(syncpkg.MetaAuditReport{MissingChunks: 3}); len(got) != 0 {
		t.Fatalf("没有 owner 信息时不得虚构路径：%+v", got)
	}
}

// TestMissingChunkIssueKind_MatchesIssuesPackage 服务器包内常量必须与 issues.Kind 同值
// （否则事项面按 kind 过滤/UI 标签全部错位）。
func TestMissingChunkIssueKind_MatchesIssuesPackage(t *testing.T) {
	t.Parallel()
	if string(issues.KindBlobChunkMissing) != issuesKindBlobChunkMissing {
		t.Fatalf("常量漂移：issues.Kind=%q vs server=%q",
			issues.KindBlobChunkMissing, issuesKindBlobChunkMissing)
	}
}

// TestReportMissingChunkIssues_RegistersViaCenter 接线用例：审计结果 → 事项中枢（真实 Manager）。
//
// 只测纯函数发现不了「忘记调用」的接线缺陷（变异：把循环改成空集合 ⇒ 纯函数用例仍绿）。
func TestReportMissingChunkIssues_RegistersViaCenter(t *testing.T) {
	t.Parallel()
	center := issues.NewIssueCenter("") // 内存 store（不落盘）
	h := New(Deps{})
	h.d.IssueCenter = func() *issues.Center { return center }

	h.reportMissingChunkIssues("vol1", syncpkg.MetaAuditReport{
		MissingChunks:  2,
		MissingSamples: []string{"ctr/AAA"},
		MissingOwners:  []string{"a/one.mp4", "a/two.mp4"},
	})

	got := center.Manager().List(issues.ListFilter{Kind: issues.KindBlobChunkMissing})
	if len(got) != 2 {
		t.Fatalf("必须登记 2 条分块缺失事项：%+v", got)
	}
	for _, it := range got {
		if it.Volume != "vol1" {
			t.Fatalf("必须带卷名：%+v", it)
		}
		if it.Status != issues.StatusNeedsHuman {
			t.Fatalf("分块缺失不可自动重试 ⇒ needs_human：%+v", it)
		}
		if it.Retryable {
			t.Fatalf("retryable 必须 false（缺失无法自愈）：%+v", it)
		}
	}
}

// TestReportMissingChunkIssues_NilCenterSafe 未装配事项中枢 ⇒ 不得 panic（零回归）。
func TestReportMissingChunkIssues_NilCenterSafe(t *testing.T) {
	t.Parallel()
	h := New(Deps{})
	h.reportMissingChunkIssues("vol1", syncpkg.MetaAuditReport{MissingChunks: 1, MissingOwners: []string{"a/x"}})
	var nilH *Service
	nilH.reportMissingChunkIssues("vol1", syncpkg.MetaAuditReport{MissingChunks: 1, MissingOwners: []string{"a/x"}})
}

// TestParityMissingDetail 卷级 parity 缺失：有缺失才报；文案必须说明「数据仍可读、失去自愈」。
func TestParityMissingDetail(t *testing.T) {
	t.Parallel()
	if _, ok := parityMissingDetail(syncpkg.MetaAuditReport{}); ok {
		t.Fatal("没有 parity 缺失不得登记")
	}
	detail, ok := parityMissingDetail(syncpkg.MetaAuditReport{MissingParity: 3})
	if !ok {
		t.Fatal("有缺失必须登记")
	}
	for _, want := range []string{"3", "parity", "仍可读", "自愈"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail 缺少关键信息 %q：%s", want, detail)
		}
	}
}

// TestParityMissingIssueKind_MatchesIssuesPackage 常量与 issues.Kind 同值（过滤/标签才不会错位）。
func TestParityMissingIssueKind_MatchesIssuesPackage(t *testing.T) {
	t.Parallel()
	if string(issues.KindBlobParityMissing) != issuesKindBlobParityMissing {
		t.Fatalf("kind 漂移：%q vs %q", issues.KindBlobParityMissing, issuesKindBlobParityMissing)
	}
}

// TestUnattributedDetail 无主缺失：有才报；文案必须给出「先重建索引」的处置。
func TestUnattributedDetail(t *testing.T) {
	t.Parallel()
	if _, ok := unattributedDetail(syncpkg.MetaAuditReport{}); ok {
		t.Fatal("没有无主缺失不得登记")
	}
	detail, ok := unattributedDetail(syncpkg.MetaAuditReport{MissingChunks: 5, MissingUnattributed: 3})
	if !ok {
		t.Fatal("有无主缺失必须登记")
	}
	for _, want := range []string{"3", "不在索引", "volume refresh"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail 缺少关键信息 %q：%s", want, detail)
		}
	}
}

// TestUnattributedIssueKind_MatchesIssuesPackage kind 常量必须同值（过滤/标签不错位）。
func TestUnattributedIssueKind_MatchesIssuesPackage(t *testing.T) {
	t.Parallel()
	if string(issues.KindBlobMissingUnattributed) != issuesKindBlobMissingUnattributed {
		t.Fatalf("kind 漂移：%q vs %q", issues.KindBlobMissingUnattributed, issuesKindBlobMissingUnattributed)
	}
}

// TestStrayMetaDetail 锁定「索引外 meta」也是可处置事项（不只在报告里留数字）。
func TestStrayMetaDetail(t *testing.T) {
	t.Parallel()
	if _, ok := strayMetaDetail(syncpkg.MetaAuditReport{}); ok {
		t.Fatal("无 stray 时不得上报（不空报）")
	}
	rep := syncpkg.MetaAuditReport{StrayMetas: 2, StraySamples: []string{"cont-A/meta-A"}}
	detail, ok := strayMetaDetail(rep)
	if !ok {
		t.Fatal("有 stray 时必须上报")
	}
	for _, want := range []string{"2", "volume refresh", "位置样例", "cont-A/meta-A"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("说明必须包含 %q（可执行处置），实得: %s", want, detail)
		}
	}
}

// TestStrayMetaIssueKind_MatchesIssuesPackage 锁定 kind 常量与服务端定义同值（避免两边漂移）。
func TestStrayMetaIssueKind_MatchesIssuesPackage(t *testing.T) {
	t.Parallel()
	if issuesKindBlobStrayMeta != string(issues.KindBlobStrayMeta) {
		t.Fatalf("kind 漂移：metaaudit=%q issues=%q", issuesKindBlobStrayMeta, issues.KindBlobStrayMeta)
	}
}

// fakeResolverReporter 同时实现「上报」与「按 ID 闭环」（模拟 *issues.Center）。
type fakeResolverReporter struct {
	reports  []string
	resolved []string
}

func (f *fakeResolverReporter) ReportStorageIssue(volume, kind, path, detail string, retryable bool) {
	f.reports = append(f.reports, volume+"|"+kind+"|"+path)
}

func (f *fakeResolverReporter) ResolveIssue(id, _ string) bool {
	f.resolved = append(f.resolved, id)
	return true
}

// TestVolumeIssues_ResolvedWhenGone 锁定：卷级聚合事项在**问题消失**时必须自动闭环，
// 否则审计已证明干净、清单却永远挂着 needs_human（真机 2026-12-08：stray 清零后事项仍在）。
func TestVolumeIssues_ResolvedWhenGone(t *testing.T) {
	t.Parallel()
	svc := &Service{}
	rep := &fakeResolverReporter{}
	svc.reportMissingChunkIssuesTo(rep, "v1", syncpkg.MetaAuditReport{}) // 全零 ⇒ 三类都不成立
	if len(rep.reports) != 0 {
		t.Fatalf("全零不得上报，实得 %d 条", len(rep.reports))
	}
	wantIDs := map[string]bool{
		issues.ItemID(issues.KindBlobMissingUnattributed, "v1", unattributedIssuePath): false,
		issues.ItemID(issues.KindBlobStrayMeta, "v1", strayMetaIssuePath):              false,
		issues.ItemID(issues.KindBlobParityMissing, "v1", parityIssuePath):             false,
	}
	for _, id := range rep.resolved {
		if _, ok := wantIDs[id]; ok {
			wantIDs[id] = true
		}
	}
	for id, ok := range wantIDs {
		if !ok {
			t.Fatalf("问题消失时必须闭环 %s，实际 resolved=%v", id, rep.resolved)
		}
	}
}

// TestVolumeIssues_NotResolvedWhenPresent 有问题时**不得**闭环（不能一边上报一边 resolve）。
func TestVolumeIssues_NotResolvedWhenPresent(t *testing.T) {
	t.Parallel()
	svc := &Service{}
	rep := &fakeResolverReporter{}
	svc.reportMissingChunkIssuesTo(rep, "v1", syncpkg.MetaAuditReport{
		StrayMetas: 1, StraySamples: []string{"c/m"},
	})
	for _, id := range rep.resolved {
		if strings.Contains(id, string(issues.KindBlobStrayMeta)) {
			t.Fatalf("stray 存在时不得闭环，实际 resolved=%v", rep.resolved)
		}
	}
}
