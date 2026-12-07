// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package registry

// urlresolver_test.go 钉住「URL → 卷内 rel → OpenRead」的判据（2026-12-05 由
// ftp/sftp/webdav/ext-s3 四份副本收敛为唯一实现）。

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// urlFakeFS 只实现 OpenRead（其余方法由嵌入的接口零值承担：调用即 panic，正好暴露越界使用）。
type urlFakeFS struct {
	syncpkg.FS
	gotRel string
	err    error
	body   string
}

func (f *urlFakeFS) OpenRead(_ context.Context, rel string) (io.ReadCloser, error) {
	f.gotRel = rel
	if f.err != nil {
		return nil, f.err
	}
	return io.NopCloser(strings.NewReader(f.body)), nil
}

func TestOpenURLFromFS(t *testing.T) {
	t.Parallel()

	t.Run("正常：取 path 段并剥前导斜杠", func(t *testing.T) {
		t.Parallel()
		fs := &urlFakeFS{body: "payload"}
		rc, err := OpenURLFromFS(context.Background(), "ftp", fs, "ftp://vol/a/b.txt")
		if err != nil {
			t.Fatalf("OpenURLFromFS: %v", err)
		}
		defer func() { _ = rc.Close() }()
		if fs.gotRel != "a/b.txt" {
			t.Fatalf("rel = %q, want a/b.txt", fs.gotRel)
		}
		got, _ := io.ReadAll(rc)
		if string(got) != "payload" {
			t.Fatalf("内容 = %q", got)
		}
	})

	t.Run("空 path 必须报错（不得猜路径）", func(t *testing.T) {
		t.Parallel()
		cases := []string{"ftp://vol", "ftp://vol/", ""}
		for _, u := range cases {
			if _, err := OpenURLFromFS(context.Background(), "ftp", &urlFakeFS{}, u); err == nil {
				t.Fatalf("URL %q 无路径必须报错", u)
			} else if !strings.Contains(err.Error(), "ftp OpenURL") {
				t.Fatalf("错误必须带入口标签: %v", err)
			}
		}
	})

	t.Run("读失败：错误带 rel 且保留底层错误", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("backend down")
		_, err := OpenURLFromFS(context.Background(), "sftp", &urlFakeFS{err: boom}, "sftp://vol/x/y.txt")
		if !errors.Is(err, boom) {
			t.Fatalf("必须包装底层错误, got %v", err)
		}
		if !strings.Contains(err.Error(), "x/y.txt") {
			t.Fatalf("错误应包含 rel 便于定位: %v", err)
		}
	})
}
