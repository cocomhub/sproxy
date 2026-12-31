// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dav

import (
	"context"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

type registerMetaCaptureFS struct {
	syncpkg.FS
	rel string
}

func (r *registerMetaCaptureFS) RegisterMeta(_ context.Context, rel string, _ int64, _ string, _ int64, _ map[string]any) error {
	r.rel = rel
	return nil
}

// TestDavMetaFS_RegisterMeta_MapsPrefixOnce 锁定 RegisterMeta 的键空间契约：
// davMetaFS 的内层是 PrefixFS("user/")，调用方传用户相对路径 rel，内层最终必须收到
// 桶键 user/<rel>（旧实现先 bucketRel 再经 PrefixFS.Key 二次加前缀 ⇒ user/user/<rel>）。
func TestDavMetaFS_RegisterMeta_MapsPrefixOnce(t *testing.T) {
	t.Parallel()
	capture := &registerMetaCaptureFS{FS: syncpkg.NewLocalFS(t.TempDir(), testLogger())}
	d := &davMetaFS{FS: syncpkg.NewPrefixFS(capture, "user/")}
	err := d.RegisterMeta(context.Background(), "dir/a.txt", 1, "abc", 0, nil)
	if err != nil {
		t.Fatalf("RegisterMeta: %v", err)
	}
	if capture.rel != "user/dir/a.txt" {
		t.Fatalf("内层收到键 = %q，want %q", capture.rel, "user/dir/a.txt")
	}
}
