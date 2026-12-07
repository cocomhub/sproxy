// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// decorator_forward_test.go 钉住「装饰器转发可选能力」的统一语义（2026-12-05 收敛）：
//
//	底层实现 ⇒ 委托（返回值原样）；底层未实现 ⇒ **按能力各自的约定返回**：
//	  VerifyMany/LookupByChecksum ⇒ nil（= 无法判定 / 不支持反查）
//	  InvalidateCachedObject     ⇒ nil（no-op：没有缓存就没有可失效条目）
//	  其余                        ⇒ 零值 + ErrUnsupported（调用方按「不支持」处置）
//
// 这些「不支持时返回什么」是最容易被不同装饰器写成不同样子的部分，故逐条钉住。

import (
	"context"
	"errors"
	"testing"
)

// bareCapsFS 只满足 FS 接口、**不实现**任何可选能力（嵌入接口零值 ⇒ 未实现方法调用即 panic，
// 正好暴露「helper 误把未实现当已实现」）。
type bareCapsFS struct{ FS }

// allCapsFSX 实现本文件涉及的**全部**可选能力，值都带可识别标记。
type allCapsFSX struct{ bareCapsFS }

func (allCapsFSX) VerifyMany(context.Context, []VerifyItem) []VerifyResult {
	return []VerifyResult{{Item: VerifyItem{Key: "verified"}, State: VerifyOK}}
}
func (allCapsFSX) RapidRefresh(context.Context, VerifyItem) (bool, error) { return true, nil }
func (allCapsFSX) Trace(context.Context, string, InspectMode) (*PathTrace, error) {
	return &PathTrace{Rel: "traced"}, nil
}
func (allCapsFSX) Explain(context.Context, string, InspectMode) (*RealExplanation, error) {
	return &RealExplanation{RealPath: "explained"}, nil
}
func (allCapsFSX) TraceTree(context.Context, string, int, InspectMode) (*PathTrace, error) {
	return &PathTrace{Rel: "tree"}, nil
}
func (allCapsFSX) CleanupStaleDirMeta(context.Context, string) (int, error) { return 3, nil }
func (allCapsFSX) InvalidateCachedObject(context.Context, string) error {
	return errors.New("invalidated")
}
func (allCapsFSX) LookupByChecksum(string) []string { return []string{"a/b"} }
func (allCapsFSX) OrphanChunks(context.Context) (OrphanReport, error) {
	return OrphanReport{Containers: 7}, nil
}
func (allCapsFSX) AuditMeta(context.Context) (MetaAuditReport, error) {
	return MetaAuditReport{Containers: 5}, nil
}

func TestForwarders_DelegatesWhenSupported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := allCapsFSX{}

	if got := VerifyManyVia(ctx, inner, []VerifyItem{{Key: "x"}}); len(got) != 1 || got[0].Item.Key != "verified" {
		t.Fatalf("VerifyManyVia 未委托: %+v", got)
	}
	if ok, err := RapidRefreshVia(ctx, inner, VerifyItem{Key: "x"}); !ok || err != nil {
		t.Fatalf("RapidRefreshVia 未委托: (%v,%v)", ok, err)
	}
	if tr, err := TraceVia(ctx, inner, "r", InspectIndex); err != nil || tr.Rel != "traced" {
		t.Fatalf("TraceVia 未委托: %+v %v", tr, err)
	}
	if ex, err := ExplainVia(ctx, inner, "r", InspectIndex); err != nil || ex.RealPath != "explained" {
		t.Fatalf("ExplainVia 未委托: %+v %v", ex, err)
	}
	if tr, err := TraceTreeVia(ctx, inner, "r", 2, InspectIndex); err != nil || tr.Rel != "tree" {
		t.Fatalf("TraceTreeVia 未委托: %+v %v", tr, err)
	}
	if n, err := CleanupStaleDirMetaVia(ctx, inner, "c"); n != 3 || err != nil {
		t.Fatalf("CleanupStaleDirMetaVia 未委托: (%d,%v)", n, err)
	}
	// 底层返回错误时必须原样上抛（不得被 helper 吞成 nil）。
	if err := InvalidateCachedObjectVia(ctx, inner, "r"); err == nil || err.Error() != "invalidated" {
		t.Fatalf("InvalidateCachedObjectVia 未透传错误: %v", err)
	}
	if got := LookupByChecksumVia(inner, "sum"); len(got) != 1 || got[0] != "a/b" {
		t.Fatalf("LookupByChecksumVia 未委托: %v", got)
	}
	if rep, err := OrphanChunksVia(ctx, inner); err != nil || rep.Containers != 7 {
		t.Fatalf("OrphanChunksVia 未委托: %+v %v", rep, err)
	}
	if rep, err := AuditMetaVia(ctx, inner); err != nil || rep.Containers != 5 {
		t.Fatalf("AuditMetaVia 未委托: %+v %v", rep, err)
	}
}

// TestForwarders_UnsupportedSemantics 是**核心判据**：不支持时各自返回什么。
func TestForwarders_UnsupportedSemantics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := bareCapsFS{}

	// 1) nil 语义（不得返回「全部 mismatch」——那会被读成需要重传）。
	if got := VerifyManyVia(ctx, inner, []VerifyItem{{Key: "x"}}); got != nil {
		t.Fatalf("VerifyMany 不支持时必须 nil（不得伪造 mismatch）: %+v", got)
	}
	if got := LookupByChecksumVia(inner, "sum"); got != nil {
		t.Fatalf("LookupByChecksum 不支持时必须 nil: %v", got)
	}
	// 2) no-op 语义：没有缓存层就没有可失效条目，不得让读取路径失败。
	if err := InvalidateCachedObjectVia(ctx, inner, "r"); err != nil {
		t.Fatalf("InvalidateCachedObject 不支持时必须 no-op: %v", err)
	}

	// 3) 零值 + ErrUnsupported（调用方按「不支持」处置）。
	if ok, err := RapidRefreshVia(ctx, inner, VerifyItem{Key: "x"}); ok || !IsUnsupported(err) {
		t.Fatalf("RapidRefresh 不支持 ⇒ (false, ErrUnsupported)，got (%v,%v)", ok, err)
	}
	if tr, err := TraceVia(ctx, inner, "r", InspectIndex); tr != nil || !IsUnsupported(err) {
		t.Fatalf("Trace 不支持 ⇒ (nil, ErrUnsupported)，got (%v,%v)", tr, err)
	}
	if ex, err := ExplainVia(ctx, inner, "r", InspectIndex); ex != nil || !IsUnsupported(err) {
		t.Fatalf("Explain 不支持 ⇒ (nil, ErrUnsupported)，got (%v,%v)", ex, err)
	}
	if tr, err := TraceTreeVia(ctx, inner, "r", 2, InspectIndex); tr != nil || !IsUnsupported(err) {
		t.Fatalf("TraceTree 不支持 ⇒ (nil, ErrUnsupported)，got (%v,%v)", tr, err)
	}
	if n, err := CleanupStaleDirMetaVia(ctx, inner, "c"); n != 0 || !IsUnsupported(err) {
		t.Fatalf("CleanupStaleDirMeta 不支持 ⇒ (0, ErrUnsupported)，got (%d,%v)", n, err)
	}
	if rep, err := OrphanChunksVia(ctx, inner); !IsUnsupported(err) || rep.Containers != 0 {
		t.Fatalf("OrphanChunks 不支持 ⇒ (零报告, ErrUnsupported)，got (%+v,%v)", rep, err)
	}
	if rep, err := AuditMetaVia(ctx, inner); !IsUnsupported(err) || rep.Containers != 0 {
		t.Fatalf("AuditMeta 不支持 ⇒ (零报告, ErrUnsupported)，got (%+v,%v)", rep, err)
	}
}
