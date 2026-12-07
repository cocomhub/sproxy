// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// dirs_test.go 钉住「写文件前逐级补父目录」的判据（2026-12-05 由 ftp/sftp/webdav
// 三份副本收敛为唯一实现）。三家后端的建目录协议不同，但铺路规则必须一致。

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestEnsureParentDirs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rel  string
		want []string
	}{
		{"深层", "a/b/c/file.txt", []string{"a", "a/b", "a/b/c"}},
		{"单级", "dir/file.txt", []string{"dir"}},
		{"根下平坦", "file.txt", nil},
		{"父目录为根", "/file.txt", nil},
		{"前导斜杠剥离", "/a/b/file.txt", []string{"a", "a/b"}},
		{"连续斜杠跳过空段", "a//b/file.txt", []string{"a", "a/b"}},
		{"尾随分隔（path.Dir 先归一）", "a/b/", []string{"a", "a/b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			err := EnsureParentDirs(context.Background(), tc.rel, func(_ context.Context, dir string) error {
				got = append(got, dir)
				return nil
			})
			if err != nil {
				t.Fatalf("EnsureParentDirs: %v", err)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("创建序列 = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestEnsureParentDirs_MkdirFailureContinues 锁「单级失败不中断」：目录已存在在三种协议里
// 表现为不同错误（FTP 550 / SFTP failure / WebDAV 405），不能把它当致命错误。
func TestEnsureParentDirs_MkdirFailureContinues(t *testing.T) {
	t.Parallel()
	var got []string
	err := EnsureParentDirs(context.Background(), "a/b/file.txt", func(_ context.Context, dir string) error {
		got = append(got, dir)
		if dir == "a" {
			return errors.New("550 directory already exists")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("单级失败不得上抛: %v", err)
	}
	if len(got) != 2 || got[1] != "a/b" {
		t.Fatalf("失败后必须继续铺设更深级别, got %v", got)
	}
}
