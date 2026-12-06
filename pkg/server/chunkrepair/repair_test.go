// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chunkrepair

// repair_test.go 钉住「解析结果 → 直链」的唯一性判据与修复结论判定（2026-12-06）。

import (
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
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
	if err := outcomeErr(registry.ChunkRepairReport{}); err == nil {
		t.Fatal("无可修分块应报错")
	}
	if err := outcomeErr(registry.ChunkRepairReport{Repaired: []int{1}, StillMissing: []int{2}}); err == nil {
		t.Fatal("仍有缺失应报错")
	}
	if err := outcomeErr(registry.ChunkRepairReport{Repaired: []int{1}}); err != nil {
		t.Fatalf("全部修复应成功：%v", err)
	}
}

// TestPickResolvedDirect_MatchesBySizeWhenNameDiffers 真机形态（2026-12-06）：
// meta 存**归档展示名**（`NHDTB-035 ….avi`），分享内是**原始名**（`…/nhdtb-035.avi`）⇒
// 严格按 name 匹配会 0 命中，自动修复永远失败。size 唯一即应命中。
func TestPickResolvedDirect_MatchesBySizeWhenNameDiffers(t *testing.T) {
	t.Parallel()
	files := []downloader.ResolvedFile{
		{Name: "dir/other.avi", Size: 111, DirectLink: "https://cdn/other"},
		{Name: "dir/nhdtb-035.avi", Size: 1695755534, DirectLink: "https://cdn/target"},
	}
	got, err := PickResolvedDirect(&downloader.ResolveInfo{Files: files}, 1695755534,
		"NHDTB-035 万引きした女子校生に腰が抜けて立てなくなるほど潮吹き身体検査.avi")
	if err != nil || got != "https://cdn/target" {
		t.Fatalf("size 唯一命中应直接用：%q %v", got, err)
	}
	// 等大候选多个 ⇒ 退回 name（basename、大小写不敏感）。
	dup := []downloader.ResolvedFile{
		{Name: "a/NHDTB-035.avi", Size: 100, DirectLink: "https://cdn/a"},
		{Name: "b/other.avi", Size: 100, DirectLink: "https://cdn/b"},
	}
	if got, err := PickResolvedDirect(&downloader.ResolveInfo{Files: dup}, 100, "NHDTB-035.avi"); err != nil || got != "https://cdn/a" {
		t.Fatalf("等大时应按 name 挑：%q %v", got, err)
	}
}
