// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// TestRenderCacheDoctor 锁定三条结论文案（干净 / 仅空目录残留 / 孤儿文件）。
//
// 结论必须出现在**第一行之后**且用词明确：此前运维只能手工 find + 心算。
func TestRenderCacheDoctor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		resp cacheDoctorResp
		want string
	}{
		{
			name: "干净",
			resp: cacheDoctorResp{Pool: "p", Summary: cacheDoctorDisk{Entries: 3, Files: 3}},
			want: "结论：干净",
		},
		{
			name: "仅空目录残留",
			resp: cacheDoctorResp{Pool: "p", Summary: cacheDoctorDisk{
				Entries: 3, Files: 3, EmptyDirs: 5, StagingFiles: 2}},
			want: "仍有 5 个空目录 / 2 个 staging 残留",
		},
		{
			// 生产实测形态：收敛后只剩结构锚点（`.sproxy-staging/<卷>` 等）⇒ 必须说「干净」，
			// 不能说「还有残留、重启会回收」（否则运维会反复重启且永远等不到变化）。
			name: "只剩结构锚点",
			resp: cacheDoctorResp{Pool: "p", Summary: cacheDoctorDisk{
				Entries: 109, Files: 109, EmptyDirs: 2, AnchorEmptyDirs: 2}},
			want: "仅有 2 个**结构锚点**空目录",
		},
		{
			// 锚点 + 真残留共存 ⇒ 只报真残留数（锚点不参与「会回收」的计数）。
			name: "锚点与真残留共存",
			resp: cacheDoctorResp{Pool: "p", Summary: cacheDoctorDisk{
				Entries: 3, Files: 3, EmptyDirs: 6, AnchorEmptyDirs: 2}},
			want: "仍有 4 个空目录",
		},
		{
			name: "有孤儿文件",
			resp: cacheDoctorResp{Pool: "p", Summary: cacheDoctorDisk{
				Entries: 3, Files: 5, OrphanFiles: 2}},
			want: "盘上比状态库多 2 个普通文件",
		},
	}
	for _, tc := range cases {
		got := strings.Join(renderCacheDoctor(tc.resp), "\n")
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: 缺少结论 %q，实际：\n%s", tc.name, tc.want, got)
		}
	}
	// 不可读子树必须显式告警（否则「看起来干净」是假象）。
	resp := cacheDoctorResp{Pool: "p", Disks: []cacheDoctorDisk{
		{Index: 0, Root: "/c", Entries: 1, Files: 1, WalkErrors: 2}}}
	if got := strings.Join(renderCacheDoctor(resp), "\n"); !strings.Contains(got, "统计不完整") {
		t.Errorf("子目录不可读时必须告警：%s", got)
	}
}

// TestRenderCacheDoctor_ShowsAutoPruneCount 锁定「删除即自动清理」的**可观测**输出。
//
// 用户口径：只要删缓存就自动检查对应目录是否为空并一起处理。行为在 pool 层已实现，
// 这里保证运维能从 doctor 输出看到「本进程累计自动清理了 N 个目录」，从而确认自动行为
// 真的发生了（否则只能靠手工 find 验证）。
func TestRenderCacheDoctor_ShowsAutoPruneCount(t *testing.T) {
	t.Parallel()
	resp := cacheDoctorResp{Pool: "p", Summary: cacheDoctorDisk{
		Entries: 3, Files: 3, AnchorEmptyDirs: 1, PrunedDirs: 7}}
	got := strings.Join(renderCacheDoctor(resp), "\n")
	if !strings.Contains(got, "本进程累计自动清理空目录 7 个") {
		t.Fatalf("应显示自动清理计数：\n%s", got)
	}
	// 0 时不显示（避免噪音）。
	zero := cacheDoctorResp{Pool: "p", Summary: cacheDoctorDisk{Entries: 1, Files: 1}}
	if strings.Contains(strings.Join(renderCacheDoctor(zero), "\n"), "自动清理") {
		t.Fatal("无自动清理时不应输出该行")
	}
}

// TestRenderCacheDoctor_WalkErrorsDowngradeConclusion 锁定「统计不完整时结论必须降级」。
//
// 缺陷面（与「结构锚点」同类）：`walk_errors > 0` 表示有子树不可读 ⇒ `files`/`dirs`/`empty_dirs`
// 都只是**下界**，此时「文件数 == 条目数」可能是巧合（不可读子树里正好没有文件，也可能有一堆）。
// 旧实现只在明细行提示「该盘统计不完整」，**结论行仍说「干净」** —— 运维会拿这个结论当定论，
// 于是「盘上真有问题」被一句「干净」盖过去。
func TestRenderCacheDoctor_WalkErrorsDowngradeConclusion(t *testing.T) {
	t.Parallel()
	resp := cacheDoctorResp{Pool: "p", Summary: cacheDoctorDisk{
		Entries: 3, Files: 3, WalkErrors: 2,
	}}
	got := strings.Join(renderCacheDoctor(resp), "\n")
	if strings.Contains(got, "结论：干净") {
		t.Fatalf("存在不可读子树时不得给出「干净」结论：\n%s", got)
	}
	if !strings.Contains(got, "统计不完整") {
		t.Fatalf("结论应显式说明统计不完整：\n%s", got)
	}
	// 无不可读子树时结论保持原样（不制造噪音）。
	ok := cacheDoctorResp{Pool: "p", Summary: cacheDoctorDisk{Entries: 3, Files: 3}}
	if !strings.Contains(strings.Join(renderCacheDoctor(ok), "\n"), "结论：干净") {
		t.Fatal("无 walk_errors 时应仍报干净")
	}
}

// TestRenderCacheDoctor_MissingFilesConclusion 锁定「账本多于盘上」的文案。
//
// 缺陷面：账本 2 条、盘上 0 个文件时，旧输出是「盘上比状态库多 -2 个普通文件」—— 与事实相反。
// 这个场景恰是缓存文件被外部删除/盘部分损坏。
func TestRenderCacheDoctor_MissingFilesConclusion(t *testing.T) {
	t.Parallel()
	resp := cacheDoctorResp{Pool: "p", Summary: cacheDoctorDisk{
		Entries: 2, Files: 0, MissingFiles: 2,
	}}
	got := strings.Join(renderCacheDoctor(resp), "\n")
	if strings.Contains(got, "多 -") {
		t.Fatalf("不得输出负数「多 -N」文案：\n%s", got)
	}
	for _, want := range []string{"比**账本少** 2 个", "miss 回源并自愈"} {
		if !strings.Contains(got, want) {
			t.Fatalf("结论缺少 %q：\n%s", want, got)
		}
	}
}
