// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// chunk_repair_exec_test.go 钉住「解析结果 → 直链」的**唯一性**判据（2026-12-06）：
// 分享内多文件时必须按 name+size 精确命中一个；0 个或多个都报错（绝不猜，避免修错文件）。

import (
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

func TestPickResolvedDirect(t *testing.T) {
	t.Parallel()
	// 单文件结果：大小匹配（或解析器未给大小）⇒ 直接用。
	if got, err := pickResolvedDirect(&downloader.ResolveInfo{URL: "https://a/x", Size: 100}, 100, "x"); err != nil || got != "https://a/x" {
		t.Fatalf("单文件结果应直接用：%q %v", got, err)
	}
	// 单文件结果大小不符 ⇒ 报错。
	if _, err := pickResolvedDirect(&downloader.ResolveInfo{URL: "https://a/x", Size: 99}, 100, "x"); err == nil {
		t.Fatal("大小不符必须报错")
	}
	files := []downloader.ResolvedFile{
		{Name: "a.mp4", Size: 100, DirectLink: "https://a/a"},
		{Name: "b.mp4", Size: 200, DirectLink: "https://a/b"},
		{Name: "b.mp4", Size: 300, DirectLink: "https://a/b2"}, // 同名不同大小
	}
	// 唯一命中（name+size）。
	if got, err := pickResolvedDirect(&downloader.ResolveInfo{Files: files}, 200, "b.mp4"); err != nil || got != "https://a/b" {
		t.Fatalf("应按 name+size 唯一命中：%q %v", got, err)
	}
	// 0 命中 ⇒ 报错。
	if _, err := pickResolvedDirect(&downloader.ResolveInfo{Files: files}, 999, "b.mp4"); err == nil ||
		!strings.Contains(err.Error(), "没有与 meta 匹配") {
		t.Fatalf("0 命中必须报错：%v", err)
	}
	// 多命中（同名同大小两份）⇒ 报错（拒绝猜）。
	dup := []downloader.ResolvedFile{
		{Name: "c.mp4", Size: 100, DirectLink: "https://a/c1"},
		{Name: "c.mp4", Size: 100, DirectLink: "https://a/c2"},
	}
	if _, err := pickResolvedDirect(&downloader.ResolveInfo{Files: dup}, 100, "c.mp4"); err == nil ||
		!strings.Contains(err.Error(), "无法唯一确定") {
		t.Fatalf("多命中必须报错：%v", err)
	}
}

// TestRunParityRepair_Outcome 无可修/仍有缺失都算失败（不谎报成功）。
func TestRunParityRepair_Outcome(t *testing.T) {
	t.Parallel()
	if err := repairOutcomeErr(registry.ChunkRepairReport{}); err == nil {
		t.Fatal("无可修分块应报错")
	}
	if err := repairOutcomeErr(registry.ChunkRepairReport{Repaired: []int{1}, StillMissing: []int{2}}); err == nil {
		t.Fatal("仍有缺失应报错")
	}
	if err := repairOutcomeErr(registry.ChunkRepairReport{Repaired: []int{1}}); err != nil {
		t.Fatalf("全部修复应成功：%v", err)
	}
}
