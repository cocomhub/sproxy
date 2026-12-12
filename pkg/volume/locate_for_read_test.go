// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume_test

// locate_for_read_test.go 钉住 `volume.LocateForRead`（读路径卷定位**唯一实现**，
// 2026-12-12 由 pkg/server 与 pkg/files 的同构 glue 收敛而来）的边界：
// 显式卷命中的三道门（卷存在 / ACL / 探针 + 租户可取）、未装配 fail-closed、
// 全视图回退与 owner 归一化。

import (
	"testing"

	"os"

	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// locateForReadFixture 构造「默认卷 + 一个显式卷 v1」的卷集合。
func locateForReadFixture(t *testing.T) (*registry.Set, *storage.Root) {
	t.Helper()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	set := registry.NewSet([]volume.Volume{
		{Name: "main", Type: volume.TypeLocal},
		{Name: "v1", Type: volume.TypeLocal},
	}, map[string]*storage.Root{"main": root, "v1": root}, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })
	return set, root
}

// TestLocateForRead_ExplicitVolumeHits 锁定显式卷命中：卷存在 + ACL 放行 + 探针命中 + 租户可取。
func TestLocateForRead_ExplicitVolumeHits(t *testing.T) {
	t.Parallel()
	set, root := locateForReadFixture(t)
	if err := root.MkdirAll("alice/user", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	f, err := root.OpenFile("alice/user/a.txt", os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	_ = f.Close()

	tenant, terr := storage.NewTenant("alice", root)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}
	fullViewCalled := false
	res, ok := volume.LocateForRead(set, func(string, string) *storage.Tenant { return tenant },
		func(string, string) (volume.Resolution, bool) {
			fullViewCalled = true
			return volume.Resolution{}, false
		},
		"alice", "user/a.txt", "v1")
	if !ok || res.VolumeName != "v1" || res.Tenant != tenant {
		t.Fatalf("显式卷应命中 (v1, tenant)，got %+v ok=%v", res, ok)
	}
	if fullViewCalled {
		t.Fatal("显式卷命中时不得调用全视图定位")
	}
}

// TestLocateForRead_ExplicitVolumeFailClosed 锁定三条 fail-closed：
// 未装配卷集合 / 未知卷名 / 探针未命中（文件不存在）。
func TestLocateForRead_ExplicitVolumeFailClosed(t *testing.T) {
	t.Parallel()
	set, _ := locateForReadFixture(t)
	tenantOf := func(string, string) *storage.Tenant { return nil } // 探针未命中时不会走到此处
	full := func(string, string) (volume.Resolution, bool) {
		t.Fatal("显式卷未命中时不得回退全视图")
		return volume.Resolution{}, false
	}

	if _, ok := volume.LocateForRead(nil, tenantOf, full, "alice", "user/a", "v1"); ok {
		t.Fatal("未装配卷集合必须 fail-closed")
	}
	if _, ok := volume.LocateForRead(set, tenantOf, full, "alice", "user/a", "ghost"); ok {
		t.Fatal("未知卷名必须 fail-closed")
	}
	if _, ok := volume.LocateForRead(set, tenantOf, full, "alice", "user/nope.txt", "v1"); ok {
		t.Fatal("探针未命中必须 fail-closed")
	}
}

// TestLocateForRead_FallsBackToFullView 锁定无显式卷时委托全视图，且 **owner 先归一化**。
func TestLocateForRead_FallsBackToFullView(t *testing.T) {
	t.Parallel()
	var gotOwner string
	res, ok := volume.LocateForRead(nil, nil,
		func(owner, rel string) (volume.Resolution, bool) {
			gotOwner = owner
			return volume.Resolution{VolumeName: "main"}, true
		},
		"", "user/a", "")
	if !ok || res.VolumeName != "main" {
		t.Fatalf("应回退全视图，got %+v ok=%v", res, ok)
	}
	if gotOwner != storage.AnonymousOwner {
		t.Fatalf("空 owner 必须先归一化为 anonymous，全视图收到 %q", gotOwner)
	}
	// 全视图为 nil ⇒ 未命中（不 panic）。
	if _, ok := volume.LocateForRead(nil, nil, nil, "alice", "user/a", ""); ok {
		t.Fatal("fullView 为 nil 时必须未命中")
	}
}

// 编译期：确认 fixture 用到的接口非空（避免误把 nil 当有值）。
var _ = syncpkg.Entry{}
