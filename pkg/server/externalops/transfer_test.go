// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestResolveTransferFS_OwnerScopedSameName 用户维度卷命名空间：跨 owner 同名卷按
// (owner,name) 解析到各自后端；owner-less 调用在重名歧义下 fail-closed，全局唯一卷仍可解析。
func TestResolveTransferFS_OwnerScopedSameName(t *testing.T) {
	t.Parallel()
	aliceFS := newMemFS()
	bobFS := newMemFS()
	set := registry.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	if err := set.AddExternalVolume(volume.Volume{Name: "same", Owner: "alice", Type: "webdav"}, fakeBackend{fs: aliceFS}); err != nil {
		t.Fatalf("AddExternalVolume(alice): %v", err)
	}
	if err := set.AddExternalVolume(volume.Volume{Name: "same", Owner: "bob", Type: "webdav"}, fakeBackend{fs: bobFS}); err != nil {
		t.Fatalf("AddExternalVolume(bob): %v", err)
	}
	if err := set.AddExternalVolume(volume.Volume{Name: "global", Type: "webdav"}, fakeBackend{fs: newMemFS()}); err != nil {
		t.Fatalf("AddExternalVolume(global): %v", err)
	}
	if _, _, v, ok := ResolveTransferFS(set, "alice", "same"); !ok || v.Owner != "alice" {
		t.Fatalf("alice 同名卷解析 = ok:%v owner:%q", ok, v.Owner)
	}
	if _, _, v, ok := ResolveTransferFS(set, "bob", "same"); !ok || v.Owner != "bob" {
		t.Fatalf("bob 同名卷解析 = ok:%v owner:%q", ok, v.Owner)
	}
	if _, _, _, ok := ResolveTransferFS(set, "", "same"); ok {
		t.Fatal("owner-less 重名歧义必须 fail-closed")
	}
	if _, _, v, ok := ResolveTransferFS(set, "", "global"); !ok || v.Owner != "" {
		t.Fatalf("全局唯一卷 owner-less 应可解析: ok=%v owner=%q", ok, v.Owner)
	}
}
