// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestSet_OwnerScopedDuplicateUserVolumes 锁用户维度卷命名空间基础设施：
// 不同 owner 可注册同名外部卷并各自 owner-scoped 查到；非 owner 查询歧义 fail-closed；
// 同 owner 重名与全局卷保留名仍拒绝。
func TestSet_OwnerScopedDuplicateUserVolumes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	set := NewSet(
		[]volume.Volume{{Name: "default", RootDir: dir}},
		map[string]*storage.Root{"default": root},
		nil, map[string]*quota.Pool{"default": quota.NewPool(0)}, "default",
	)
	t.Cleanup(func() { _ = set.Close() })

	beA := &fakeExternal{}
	beB := &fakeExternal{}
	vA := volume.Volume{Name: "foo", Owner: "alice", Type: "webdav"}
	vB := volume.Volume{Name: "foo", Owner: "bob", Type: "webdav"}
	if err := set.AddExternalVolume(vA, beA); err != nil {
		t.Fatalf("AddExternalVolume(alice/foo): %v", err)
	}
	if err := set.AddExternalVolume(vB, beB); err != nil {
		t.Fatalf("AddExternalVolume(bob/foo) 应允许跨 owner 同名: %v", err)
	}
	// 非 owner 按名查询歧义 ⇒ fail-closed。
	if _, ok := set.ByName("foo"); ok {
		t.Fatal("ByName(foo) 在跨 owner 同名时必须 fail-closed")
	}
	if got := set.External("foo"); got != nil {
		t.Fatalf("External(foo) 在歧义时必须返回 nil，got %T", got)
	}
	// owner-scoped 查询各自独立。
	if got, ok := set.ByNameFor("alice", "foo"); !ok || got.Owner != "alice" {
		t.Fatalf("ByNameFor(alice,foo) = %+v ok=%v", got, ok)
	}
	if got, ok := set.ByNameFor("bob", "foo"); !ok || got.Owner != "bob" {
		t.Fatalf("ByNameFor(bob,foo) = %+v ok=%v", got, ok)
	}
	if set.ExternalFor("alice", "foo") != beA || set.ExternalFor("bob", "foo") != beB {
		t.Fatal("ExternalFor 必须返回各自 owner 的后端")
	}
	if set.ExternalFor("carol", "foo") != nil {
		t.Fatal("非 owner 不可见他人用户卷")
	}
	if _, ok := set.StorageVolumeFor("alice", "foo"); !ok {
		t.Fatal("StorageVolumeFor(alice,foo) 应命中")
	}
	// 同 owner 重名拒绝。
	if err := set.AddExternalVolume(volume.Volume{Name: "foo", Owner: "alice", Type: "webdav"}, &fakeExternal{}); err == nil {
		t.Fatal("同 owner 重名必须拒绝")
	}
	// 与全局卷同名（保留名）拒绝。
	if err := set.AddExternalVolume(volume.Volume{Name: "default", Owner: "alice", Type: "webdav"}, &fakeExternal{}); err == nil {
		t.Fatal("用户卷与全局卷同名必须拒绝")
	}
	// 全局卷（Owner 为空）与已有用户卷同名也拒绝。
	if err := set.AddExternalVolume(volume.Volume{Name: "foo", Type: "webdav"}, &fakeExternal{}); err == nil {
		t.Fatal("全局卷与用户卷同名必须拒绝")
	}
	// 移除只影响指定 owner，另一个同名卷仍可查。
	if err := set.RemoveExternalVolumeFor("alice", "foo"); err != nil {
		t.Fatalf("RemoveExternalVolumeFor(alice,foo): %v", err)
	}
	if set.ExternalFor("alice", "foo") != nil {
		t.Fatal("alice/foo 已移除")
	}
	if set.ExternalFor("bob", "foo") != beB {
		t.Fatal("移除 alice/foo 不得影响 bob/foo")
	}
	if got, ok := set.ByName("foo"); !ok || got.Owner != "bob" {
		t.Fatalf("剩余唯一 foo 应可按名查到: %+v ok=%v", got, ok)
	}
}
