// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chunkrepair

// repair_test.go 钉住「解析结果 → 直链」的唯一性判据与修复结论判定（2026-12-06）。

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
)

func TestPickResolvedDirect(t *testing.T) {
	t.Parallel()
	if got, err := PickResolvedDirect(&downloader.ResolveInfo{URL: "https://a/x", Size: 100}, 100, "x"); err != nil || got != "https://a/x" {
		t.Fatalf("单文件结果应直接用：%q %v", got, err)
	}
	if _, err := PickResolvedDirect(&downloader.ResolveInfo{URL: "https://a/x", Size: 99}, 100, "x"); err == nil {
		t.Fatal("大小不符必须报错")
	}
	files := []downloader.ResolvedFile{
		{Name: "a.mp4", Size: 100, DirectLink: "https://a/a"},
		{Name: "b.mp4", Size: 200, DirectLink: "https://a/b"},
		{Name: "b.mp4", Size: 300, DirectLink: "https://a/b2"},
	}
	if got, err := PickResolvedDirect(&downloader.ResolveInfo{Files: files}, 200, "b.mp4"); err != nil || got != "https://a/b" {
		t.Fatalf("应按 name+size 唯一命中：%q %v", got, err)
	}
	// 0 命中（size 与 name 都对不上）⇒ 报错。
	if _, err := PickResolvedDirect(&downloader.ResolveInfo{Files: files}, 999, "zzz.mp4"); err == nil ||
		!strings.Contains(err.Error(), "没有与 meta 匹配") {
		t.Fatalf("0 命中必须报错：%v", err)
	}
	dup := []downloader.ResolvedFile{
		{Name: "c.mp4", Size: 100, DirectLink: "https://a/c1"},
		{Name: "c.mp4", Size: 100, DirectLink: "https://a/c2"},
	}
	if _, err := PickResolvedDirect(&downloader.ResolveInfo{Files: dup}, 100, "c.mp4"); err == nil ||
		!strings.Contains(err.Error(), "无法唯一确定") {
		t.Fatalf("多命中必须报错：%v", err)
	}
}

func TestOutcomeErr(t *testing.T) {
	t.Parallel()
	// 一个缺失都没有 ⇒ 复核发现事项已不成立（审计快照过期/分块已清理）⇒ 闭环。
	if err := outcomeErr(registry.ChunkRepairReport{}); err != nil {
		t.Fatalf("无缺失时应视为已闭环：%v", err)
	}
	// 有缺失但一个也没修成 ⇒ 必须报错（绝不谎报成功）。
	if err := outcomeErr(registry.ChunkRepairReport{Missing: []int{2}}); err == nil ||
		!strings.Contains(err.Error(), "没有可修复的分块") {
		t.Fatalf("有缺失却未修复必须报错：%v", err)
	}
	if err := outcomeErr(registry.ChunkRepairReport{Missing: []int{1, 2}, Repaired: []int{1}, StillMissing: []int{2}}); err == nil {
		t.Fatal("仍有缺失应报错")
	}
	if err := outcomeErr(registry.ChunkRepairReport{Missing: []int{1}, Repaired: []int{1}}); err != nil {
		t.Fatalf("全部修复应成功：%v", err)
	}
}

// TestPickResolvedDirect_MatchesBySizeWhenNameDiffers 真机形态（2026-12-06）：
// meta 存**归档展示名**（`EXAMPLE-035 ….avi`），分享内是**原始名**（`…/EXAMPLE-035.avi`）⇒
// 严格按 name 匹配会 0 命中，自动修复永远失败。size 唯一即应命中。
func TestPickResolvedDirect_MatchesBySizeWhenNameDiffers(t *testing.T) {
	t.Parallel()
	files := []downloader.ResolvedFile{
		{Name: "dir/other.avi", Size: 111, DirectLink: "https://cdn/other"},
		{Name: "dir/EXAMPLE-035.avi", Size: 1073741824, DirectLink: "https://cdn/target"},
	}
	got, err := PickResolvedDirect(&downloader.ResolveInfo{Files: files}, 1073741824,
		"EXAMPLE-035 归档展示名.avi")
	if err != nil || got != "https://cdn/target" {
		t.Fatalf("size 唯一命中应直接用：%q %v", got, err)
	}
	// 等大候选多个 ⇒ 退回 name（basename、大小写不敏感）。
	dup := []downloader.ResolvedFile{
		{Name: "a/EXAMPLE-035.avi", Size: 100, DirectLink: "https://cdn/a"},
		{Name: "b/other.avi", Size: 100, DirectLink: "https://cdn/b"},
	}
	if got, err := PickResolvedDirect(&downloader.ResolveInfo{Files: dup}, 100, "EXAMPLE-035.avi"); err != nil || got != "https://cdn/a" {
		t.Fatalf("等大时应按 name 挑：%q %v", got, err)
	}
}

// TestWrapMetaSourceErr_V1IsNotApplicable v1 随机档 ⇒ 必须判**不适用**（转人工，不重试），
// 否则每 5 分钟一遍永不成功的重试（真机 2026-12-07：20 条/tick 全是 v1 档）。
func TestWrapMetaSourceErr_V1IsNotApplicable(t *testing.T) {
	t.Parallel()
	base := fmt.Errorf("按 meta 来源修复失败: %w: 该文件为 v1 随机档；收尾路径是**整文件重写**",
		shardseal.ErrReencryptUnsupported)
	err := wrapMetaSourceErr(base)
	if !errors.Is(err, issues.ErrNotApplicable) {
		t.Fatalf("v1 档必须映射为 ErrNotApplicable，实际 %v", err)
	}
	if !errors.Is(err, shardseal.ErrReencryptUnsupported) {
		t.Fatal("必须保留原始原因（便于日志定位）")
	}
	if !strings.Contains(err.Error(), "整文件重写") {
		t.Fatalf("文案必须保留收尾路径：%v", err)
	}
}

// TestWrapMetaSourceErr_OtherStaysFailure 其余错误保持「失败」语义（可退避重试）。
func TestWrapMetaSourceErr_OtherStaysFailure(t *testing.T) {
	t.Parallel()
	err := wrapMetaSourceErr(errors.New("读取源区间失败"))
	if errors.Is(err, issues.ErrNotApplicable) {
		t.Fatalf("普通失败不得被当作不适用：%v", err)
	}
	if !strings.Contains(err.Error(), "按 meta 来源修复失败") {
		t.Fatalf("应保留上下文：%v", err)
	}
}

// TestOutcomeErr_NothingMissingIsSuccess 复核发现**已无缺失** ⇒ 视为已闭环
// （否则僵尸事项会永久占用 tick 预算：真机 2026-12-07 有一条「没有可修复的分块」重试 3 次）。
func TestOutcomeErr_NothingMissingIsSuccess(t *testing.T) {
	t.Parallel()
	if err := outcomeErr(registry.ChunkRepairReport{}); err != nil {
		t.Fatalf("无缺失应闭环，实际 %v", err)
	}
	if err := outcomeErr(registry.ChunkRepairReport{Missing: []int{3}, Repaired: []int{3}}); err != nil {
		t.Fatalf("全部修复应成功，实际 %v", err)
	}
	err := outcomeErr(registry.ChunkRepairReport{Missing: []int{3}})
	if err == nil || !strings.Contains(err.Error(), "没有可修复的分块") {
		t.Fatalf("有缺失但未修成必须报失败，实际 %v", err)
	}
	if err := outcomeErr(registry.ChunkRepairReport{Missing: []int{3}, StillMissing: []int{3}}); err == nil {
		t.Fatal("仍有残留必须报失败")
	}
}

// TestExecute_NoCfgIsNotApplicable 未配置备份目录 ⇒ 判「不适用」（不是「失效」）。
func TestExecute_NoCfgIsNotApplicable(t *testing.T) {
	t.Parallel()
	err := Execute(context.Background(), Deps{}, "vol", "gone/x.bin")
	if err == nil || !errors.Is(err, issues.ErrNotApplicable) {
		t.Fatalf("未装配应判不适用：%v", err)
	}
	if errors.Is(err, issues.ErrObsolete) {
		t.Fatal("未装配不能当成「失效」")
	}
}

// TestRepairViaMetaSource_NotExistIsObsolete 目标不在索引 ⇒ ErrNotExist ⇒ Execute 应转「失效」。
func TestRepairViaMetaSource_NotExistIsObsolete(t *testing.T) {
	t.Parallel()
	err := classifyRepairErr(fmt.Errorf("按 meta 来源修复失败: %w", fs.ErrNotExist))
	if !errors.Is(err, issues.ErrObsolete) {
		t.Fatalf("ErrNotExist 必须转 ErrObsolete：%v", err)
	}
}

// TestWrapMetaSourceErr_TruncatedIsNotApplicable 源被截断（CDN 只开放部分字节）⇒ 判「不适用」
// 转人工换源（换链/重试都不会成功；真机 2026-12-07：216? 不，是 416）。
func TestWrapMetaSourceErr_TruncatedIsNotApplicable(t *testing.T) {
	t.Parallel()
	base := fmt.Errorf("按 meta 来源修复失败: %w: 尾部不可读（size=1024 请求 416）",
		secretdata.ErrRemoteSourceTruncated)
	err := wrapMetaSourceErr(base)
	if !errors.Is(err, issues.ErrNotApplicable) {
		t.Fatalf("截断源必须判不适用：%v", err)
	}
	if !errors.Is(err, secretdata.ErrRemoteSourceTruncated) {
		t.Fatal("必须保留原始原因")
	}
}

// TestWrapMetaSourceErr_SourceGoneIsNotApplicable 来源分享已下架/删除（永久条件）⇒ 判「不适用」
// 转人工换源（重试无用；真机 2026-12-07：分享 NOT_FOUND 每轮重试）。
func TestWrapMetaSourceErr_SourceGoneIsNotApplicable(t *testing.T) {
	t.Parallel()
	err := wrapMetaSourceErr(fmt.Errorf("取账号区直链失败: %w", secretdata.ErrSourceGone))
	if !errors.Is(err, issues.ErrNotApplicable) {
		t.Fatalf("来源失效必须判不适用：%v", err)
	}
	if !errors.Is(err, secretdata.ErrSourceGone) {
		t.Fatal("必须保留原始原因")
	}
}
