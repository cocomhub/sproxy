// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// meta_audit_schedule_test.go 钉住「周期元数据审计」的语义（2026-12-04）。
//
// 背景：某卷 28 个文件各缺 1 个分块，**只有手动** `meta-audit` 才被发现（读取时才 500）。
// 周期任务把「审计 → 事项」自动化，让新缺失当天可见。

import (
	"context"
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/issuesapi"

	"github.com/cocomhub/sproxy/pkg/server/issues"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// fakeAuditFS 是只实现 MetaAuditor 的最小 FS（其余方法 panic：本用例只用审计）。
type fakeAuditFS struct {
	syncpkg.FS
	rep syncpkg.MetaAuditReport
	err error
}

func (f fakeAuditFS) AuditMeta(context.Context) (syncpkg.MetaAuditReport, error) {
	return f.rep, f.err
}

// plainFS 不支持审计（AssertMetaAuditor == nil）。
type plainFS struct{ syncpkg.FS }

// auditFakeLister 是 metaAuditLister 的测试替身。
type auditFakeLister struct {
	order []string
	fss   map[string]syncpkg.FS
}

func (l auditFakeLister) Names() []string {
	return l.order
}

func (l auditFakeLister) UserFS(name string) (syncpkg.FS, bool) {
	fs, ok := l.fss[name]
	return fs, ok
}

// TestAuditVolumesOnce_ReportsMissingAndSkipsUnsupported 汇总 + 事项登记 + 不支持计入 Skipped。
func TestAuditVolumesOnce_ReportsMissingAndSkipsUnsupported(t *testing.T) {
	t.Parallel()
	center := issuesapi.NewIssueCenter("")
	h := &Handlers{}
	h.issueCenter = center

	l := auditFakeLister{
		order: []string{"vol-broken", "vol-plain", "vol-err", "vol-missing"},
		fss: map[string]syncpkg.FS{
			"vol-broken": fakeAuditFS{rep: syncpkg.MetaAuditReport{
				MissingChunks: 2, MissingOwners: []string{"a/x.mp4", "a/y.mp4"},
				MissingSamples: []string{"ctr/AAA"},
			}},
			"vol-plain":   plainFS{},
			"vol-err":     fakeAuditFS{err: errors.New("backend unreachable")},
			"vol-missing": fakeAuditFS{rep: syncpkg.MetaAuditReport{Unreadable: 1}},
		},
	}
	sum := h.auditVolumesOnce(context.Background(), l)

	if sum.Volumes != 2 {
		t.Fatalf("成功审计卷数应为 2（vol-broken/vol-missing）：%+v", sum)
	}
	if sum.Skipped != 1 {
		t.Fatalf("不支持审计的卷必须计入 Skipped（不得当成无异常）：%+v", sum)
	}
	if sum.Missing != 2 || sum.Unreadable != 1 {
		t.Fatalf("汇总计数不符：%+v", sum)
	}
	got := center.Manager().List(issues.ListFilter{Kind: issues.KindBlobChunkMissing})
	if len(got) != 2 {
		t.Fatalf("缺块文件必须登记为事项（2 条）：%+v", got)
	}
	for _, it := range got {
		if it.Volume != "vol-broken" || it.Status != issues.StatusNeedsHuman {
			t.Fatalf("事项归属/状态不符：%+v", it)
		}
	}
}

// TestRegisterMetaAuditTask_DisabledByZero 间隔 <=0 ⇒ 不注册（默认关闭，零回归）。
func TestRegisterMetaAuditTask_DisabledByZero(t *testing.T) {
	t.Parallel()
	h := &Handlers{}
	if err := h.RegisterMetaAuditTask(0); err != nil {
		t.Fatalf("未装配/间隔 0 时不得报错：%v", err)
	}
}
