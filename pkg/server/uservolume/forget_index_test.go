// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

import "testing"

// TestStore_ForgetIndexedVolume_RestoresSoleSurvivor 两个 owner 同名卷造成 byName 哨兵 nil 后，
// 删除其中一个 owner 的卷：剩余的唯一 owner 卷必须重新可按名查到（旧实现遇 nil 哨兵直接
// return，存活卷直到进程重启都无法按名解析 ⇒ 缓存/装饰长期失效）。
func TestStore_ForgetIndexedVolume_RestoresSoleSurvivor(t *testing.T) {
	t.Parallel()
	s := New(t.TempDir())
	for _, owner := range []string{"alice", "bob"} {
		if err := s.Create(owner, Volume{Name: "foo", Type: "webdav", Extra: map[string]any{"x": owner}}); err != nil {
			t.Fatalf("Create(%s/foo): %v", owner, err)
		}
	}
	if _, ok := s.IndexedVolume("foo"); ok {
		t.Fatal("前置：跨 owner 重名必须 fail-closed")
	}
	if err := s.Delete("alice", "foo"); err != nil {
		t.Fatalf("Delete(alice/foo): %v", err)
	}
	uv, ok := s.IndexedVolume("foo")
	if !ok || uv.Owner != "bob" || uv.Extra["x"] != "bob" {
		t.Fatalf("删除重名之一后剩余唯一卷应按名可查: uv=%+v ok=%v", uv, ok)
	}
	if err := s.Delete("bob", "foo"); err != nil {
		t.Fatalf("Delete(bob/foo): %v", err)
	}
	if _, ok := s.IndexedVolume("foo"); ok {
		t.Fatal("全部删除后不应再按名命中")
	}
}
