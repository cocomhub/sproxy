// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// cloud_download_items_test.go 钉住「云任务/归档下载项」的唯一约定（2026-12-05 收敛）。
//
// 判据的重点是**远端路径与 kind 的组合**：审查 C1 要求普通下载不直接透传内部桶路径，
// 而是靠 kind + <id>/<file> 让服务端按 owner 拼接。这一条若在某个入口漏改，就会变成
// 「该入口绕过服务端校验」——所以在此锁死。

import (
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/client"
)

func TestCloudTaskDownloadItem(t *testing.T) {
	t.Parallel()
	task := &client.CloudTask{ID: "TASK001", Filename: "movie.mkv", Status: client.TaskStatusCompleted}
	item := cloudTaskDownloadItem(task, "TASK001", "/tmp/out")

	if item.Kind != client.DownloadKindCloudTask {
		t.Fatalf("Kind = %q, want cloud_task（内部桶路径必须经 kind 由服务端拼接）", item.Kind)
	}
	if want := "TASK001/movie.mkv"; item.RemotePath != want {
		t.Fatalf("RemotePath = %q, want %q", item.RemotePath, want)
	}
	if want := filepath.Join("/tmp/out", "movie.mkv"); item.LocalPath != want {
		t.Fatalf("LocalPath = %q, want %q", item.LocalPath, want)
	}
}

// TestCloudArchiveDownloadItem_NeutralizesTraversal 锁「归档名只取 Base」：用户给的
// 相对/绝对/穿越路径都不得进入远端路径（否则会把内部桶路径信成用户输入）。
func TestCloudArchiveDownloadItem_NeutralizesTraversal(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in       string
		wantBase string
	}{
		{"a.tar.gz", "a.tar.gz"},
		{"sub/dir/b.tar.gz", "b.tar.gz"},
		{"../../etc/c.tar.gz", "c.tar.gz"},
		{"/abs/d.tar.gz", "d.tar.gz"},
	}
	for _, tc := range cases {
		item := cloudArchiveDownloadItem(tc.in, "/tmp/out")
		if item.Kind != client.DownloadKindCloudArchive {
			t.Fatalf("%q: Kind = %q, want cloud_archive", tc.in, item.Kind)
		}
		if item.RemotePath != tc.wantBase {
			t.Fatalf("%q: RemotePath = %q, want %q", tc.in, item.RemotePath, tc.wantBase)
		}
		if item.LocalPath != filepath.Join("/tmp/out", tc.wantBase) {
			t.Fatalf("%q: LocalPath = %q", tc.in, item.LocalPath)
		}
	}
}
