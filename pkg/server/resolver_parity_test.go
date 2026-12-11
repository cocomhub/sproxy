// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// resolver_parity_test.go —— Phase 4 / P2-1 的**新旧对照测试**。
//
// `pkg/volume.Resolver`（唯一实现）与装配根 `Handlers.locateOwnerFile` / `tenantFor`
// 在**同一夹具**上必须逐例给出相同结果。
//
// P2-1 时它对照的是「新实现 vs 旧实现」；**P2-2 后装配根已改为委托**，因此本测试现在锁定的
// 是**委托接线正确性**：`h.volumeResolver()` 的默认卷名闭包、租户缓存、Router 视图三个输入
// 必须与直接构造的 Resolver 完全一致（闭包取错字段/漏传 tenants 都会红）。
//
// 分层门禁禁止 `pkg/volume` import `pkg/server` ⇒ 对照测试只能放在装配根这一侧
// （`pkg/volume` 侧另有 `resolve_test.go` 覆盖自身语义）。

import (
	"os"
	"path"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// parityFixture 构造「单卷（默认卷 main）+ 租户缓存」的最小装配。
func parityFixture(t *testing.T) *Handlers {
	t.Helper()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	cache := storage.NewTenantCache(root)
	t.Cleanup(func() {
		_ = cache.Close()
		_ = root.Close()
	})
	set := registry.NewSet([]volume.Volume{{Name: "main", Type: "local"}}, nil, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() }) // R60：Set 为每卷懒建 TenantCache（持目录句柄）
	return &Handlers{tenants: cache, volSet: set}
}

// newParityResolver 用与 Handlers 完全相同的输入构造 Resolver（默认卷名取自 volSet）。
func newParityResolver(h *Handlers) *volume.Resolver {
	return volume.NewResolver(h.volumeRouter(), h.tenants, func() string {
		if h.volSet == nil {
			return ""
		}
		return h.volSet.Default().Name
	})
}

// seedParityFile 在租户根上落文件（`Locate` 判据是 stat 命中）。
func seedParityFile(t *testing.T, h *Handlers, owner, rel string) {
	t.Helper()
	tnt := h.tenants.TenantFor(storage.NormalizeOwner(owner))
	if tnt == nil || tnt.Root() == nil {
		t.Fatalf("租户不可用: %q", owner)
	}
	if dir := path.Dir(rel); dir != "." {
		if err := tnt.Root().MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
	}
	f, err := tnt.Root().OpenFile(rel, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	_, _ = f.Write([]byte("x"))
	_ = f.Close()
}

// TestResolverParity_Locate 逐例对照「旧 locateOwnerFile」与「新 Resolver.Locate」。
func TestResolverParity_Locate(t *testing.T) {
	t.Parallel()
	h := parityFixture(t)
	res := newParityResolver(h)
	seedParityFile(t, h, "alice", "user/a.txt")
	seedParityFile(t, h, "alice", "cloud/b.bin")

	cases := []struct{ name, owner, rel string }{
		{"默认卷命中", "alice", "user/a.txt"},
		{"另一桶命中", "alice", "cloud/b.bin"},
		{"空 owner 归一 anonymous 后未命中", "", "user/a.txt"},
		{"文件不存在", "alice", "user/nope.txt"},
		{"空 rel", "alice", ""},
		{"非法 owner", "../etc", "user/a.txt"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			oldLoc, oldOK := h.locateOwnerFile(c.owner, c.rel)
			newLoc, newOK := res.Locate(c.owner, c.rel)

			if oldOK != newOK {
				t.Fatalf("命中判据不一致: old=%v new=%v", oldOK, newOK)
			}
			if !oldOK {
				return
			}
			if oldLoc.VolumeName != newLoc.VolumeName {
				t.Fatalf("卷名不一致: old=%q new=%q", oldLoc.VolumeName, newLoc.VolumeName)
			}
			// 租户必须是**同一实例**（同一 TenantCache ⇒ 同一指针），不能只比内容。
			if oldLoc.Tenant != newLoc.Tenant {
				t.Fatalf("租户句柄不一致: old=%p new=%p", oldLoc.Tenant, newLoc.Tenant)
			}
		})
	}
}

// TestResolverParity_TenantFor 对照「旧 tenantFor」与「新 Resolver.TenantFor」。
func TestResolverParity_TenantFor(t *testing.T) {
	t.Parallel()
	h := parityFixture(t)
	res := newParityResolver(h)

	for _, owner := range []string{"alice", "", storage.AnonymousOwner, "bob"} {
		oldT := h.tenantFor(owner)
		newT := res.TenantFor(owner)
		if oldT != newT {
			t.Fatalf("owner=%q 租户不一致: old=%p new=%p", owner, oldT, newT)
		}
	}
}

// TestResolverParity_Unassembled 未装配卷集 / 租户缓存时的 fail-closed 一致性。
func TestResolverParity_Unassembled(t *testing.T) {
	t.Parallel()
	h := &Handlers{} // 全 nil
	res := newParityResolver(h)

	if _, oldOK := h.locateOwnerFile("alice", "user/a.txt"); oldOK {
		t.Fatal("未装配时旧实现必须未命中")
	}
	if _, newOK := res.Locate("alice", "user/a.txt"); newOK {
		t.Fatal("未装配时新实现必须未命中")
	}
	if oldT, newT := h.tenantFor("alice"), res.TenantFor("alice"); oldT != nil || newT != nil {
		t.Fatalf("未装配时租户必须为 nil: old=%p new=%p", oldT, newT)
	}
}
