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
