// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume_test

// resolve_test.go —— `volume.Resolver`（「owner+rel → 卷/租户」唯一实现）的契约测试。
//
// 本文件覆盖 Resolver **自身**的语义（nil 安全、默认卷名回填、未命中、租户缓存）。
// 「与装配根 `Handlers.locateOwnerFile` 逐字一致」由装配根的对照测试锁定
// （`pkg/server/resolver_parity_test.go`）—— 分层门禁禁止本包 import `pkg/server`。

import (
	"os"
	"path"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// newTenantCache 打开一个临时租户缓存（R60：Root 必须登记关闭）。
func newTenantCache(t *testing.T) *storage.TenantCache {
	t.Helper()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	c := storage.NewTenantCache(root)
	t.Cleanup(func() {
		_ = c.Close()
		_ = root.Close()
	})
	return c
}

// seedFile 在 root 上落一个文件（`Locate` 的判据是 **stat 命中**，不是纯路径映射）。
func seedFile(t *testing.T, root *storage.Root, rel string) {
	t.Helper()
	if dir := path.Dir(rel); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("OpenFile(%q): %v", rel, err)
	}
	_, _ = f.Write([]byte("x"))
	_ = f.Close()
}

// TestResolver_NilSafety 锁定三参数皆 nil 时的 fail-closed 行为（判据 39/42）。
func TestResolver_NilSafety(t *testing.T) {
	t.Parallel()
	var nilResolver *volume.Resolver
	if _, ok := nilResolver.Locate("alice", "user/a.txt"); ok {
		t.Fatal("nil Resolver 的 Locate 必须未命中")
	}
	if got := nilResolver.TenantFor("alice"); got != nil {
		t.Fatalf("nil Resolver 的 TenantFor 必须返回 nil，得到 %v", got)
	}

	r := volume.NewResolver(nil, nil, nil)
	if _, ok := r.Locate("alice", "user/a.txt"); ok {
		t.Fatal("nil router 必须未命中")
	}
	if got := r.TenantFor("alice"); got != nil {
		t.Fatalf("nil tenants 必须返回 nil，得到 %v", got)
	}
}

// TestResolver_Locate_DefaultVolumeNameBackfilled 锁定**默认卷名回填**：
// Router 命中默认卷时 `Volume` 为空串（它不携带默认卷名），Resolver 必须补回。
//
// 变异：去掉回填 ⇒ VolumeName 为空串 ⇒ 红。
func TestResolver_Locate_DefaultVolumeNameBackfilled(t *testing.T) {
	t.Parallel()
	tenants := newTenantCache(t)
	router := volume.NewRouter(volume.RouterDeps{
		DefaultTenant:  tenants.TenantFor,
		DefaultAllowed: func(string) bool { return true },
	})
	r := volume.NewResolver(router, tenants, func() string { return "main" })
	seedFile(t, tenants.TenantFor("alice").Root(), "user/a.txt")

	loc, ok := r.Locate("alice", "user/a.txt")
	if !ok {
		t.Fatal("默认卷应命中")
	}
	if loc.VolumeName != "main" {
		t.Fatalf("默认卷名应回填为 main，得到 %q", loc.VolumeName)
	}
	if loc.Tenant == nil {
		t.Fatal("命中的 Location 应带租户句柄")
	}
}

// TestResolver_Locate_NoDefaultVolumeFunc 未装配卷集（defaultVolume 为 nil）⇒
// 默认卷命中但卷名保持空串（**旧装配路径的既有语义**，不得凭空造名）。
func TestResolver_Locate_NoDefaultVolumeFunc(t *testing.T) {
	t.Parallel()
	tenants := newTenantCache(t)
	router := volume.NewRouter(volume.RouterDeps{
		DefaultTenant:  tenants.TenantFor,
		DefaultAllowed: func(string) bool { return true },
	})
	r := volume.NewResolver(router, tenants, nil)
	seedFile(t, tenants.TenantFor("alice").Root(), "user/a.txt")

	loc, ok := r.Locate("alice", "user/a.txt")
	if !ok {
		t.Fatal("默认卷应命中")
	}
	if loc.VolumeName != "" {
		t.Fatalf("未装配卷集时卷名应为空串，得到 %q", loc.VolumeName)
	}
}

// TestResolver_Locate_ViewVolumeAndMiss 锁定**视图卷命中**与两类未命中。
//
// Router 的扫描序是「默认卷优先 → 逐个视图卷 stat 命中」（`rel` 原样在各卷租户根上 stat，
// 卷名前缀剥离属 `LocateExplicitVolume` 的职责，不在本函数）。
func TestResolver_Locate_ViewVolumeAndMiss(t *testing.T) {
	t.Parallel()
	defCache := newTenantCache(t) // 默认卷：**不落文件**（保证不抢命中）
	volCache := newTenantCache(t) // v1 卷：独立根
	router := volume.NewRouter(volume.RouterDeps{
		DefaultTenant:  defCache.TenantFor,
		DefaultAllowed: func(string) bool { return true },
		Views: func(owner string) []volume.RouterView {
			return []volume.RouterView{{Name: "v1", Tenant: volCache.TenantFor(owner), Allowed: true}}
		},
	})
	r := volume.NewResolver(router, defCache, func() string { return "main" })
	seedFile(t, volCache.TenantFor("alice").Root(), "user/a.txt")

	loc, ok := r.Locate("alice", "user/a.txt")
	if !ok || loc.VolumeName != "v1" {
		t.Fatalf("默认卷无此文件时应命中视图卷 v1，得到 %+v ok=%v", loc, ok)
	}
	if loc.Tenant == nil {
		t.Fatal("命中视图卷应带租户句柄")
	}

	// 空 rel ⇒ 未命中（Router 的既有判据）。
	if _, ok := r.Locate("alice", ""); ok {
		t.Fatal("空 rel 必须未命中")
	}
	// 非法 owner ⇒ 未命中（fail-closed）。
	if _, ok := r.Locate("../etc", "user/a.txt"); ok {
		t.Fatal("非法 owner 必须未命中")
	}
	// 文件不存在 ⇒ 未命中（Locate 的判据是 stat 命中，不是纯路径映射）。
	if _, ok := r.Locate("alice", "user/nope.txt"); ok {
		t.Fatal("不存在的路径必须未命中")
	}
}

// TestResolver_TenantFor_NormalizesEmptyOwner 锁定 `"" → anonymous` 归一化
// （这正是 P1 把 `normalizeOwner` 注入删除后依赖的语义）。
func TestResolver_TenantFor_NormalizesEmptyOwner(t *testing.T) {
	t.Parallel()
	tenants := newTenantCache(t)
	r := volume.NewResolver(nil, tenants, nil)

	got := r.TenantFor("")
	if got == nil {
		t.Fatal("空 owner 应归一为 anonymous 并返回租户")
	}
	if again := r.TenantFor(storage.AnonymousOwner); again == nil || again.Root() != got.Root() {
		t.Fatal("空 owner 与显式 anonymous 必须命中同一租户")
	}
}
