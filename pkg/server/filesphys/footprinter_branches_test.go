// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesphys_test

// footprinter_branches_test.go 补齐 `filesphys.Footprinter` 的能力探测与边界分支：
//   - 卷存在但内层 FS **无**物理能力（probe false）⇒ 各方法回落 0/false；
//   - 只实现文件足迹（`PhysFootprint`）而未实现 `PhysBound` ⇒ `PhysBound` 返回 0（类型断言失败）；
//   - 只实现 `DirChainFootprint` 而未实现 `DirPhysBound` ⇒ `DirPhysBound` 返回 0；
//   - 两类能力齐全 ⇒ 各自的实测/上界原样返回；
//   - 未授权 owner（ACL 拒绝）/ 未知卷 / 空路径 / 非法路径（`ResolveUserLocation` 报错）⇒ false。

import (
	"context"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/filesphys"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// physFakeBackend 最小外部后端（FS 返回给定替身）。
type physFakeBackend struct{ fs syncpkg.FS }

func (b physFakeBackend) FS() syncpkg.FS { return b.fs }
func (b physFakeBackend) Close() error   { return nil }

// onlyFileFootFS 只实现 PhysFootprint（缺 PhysBound）。
type onlyFileFootFS struct {
	syncpkg.FS
	seen string
}

func (f *onlyFileFootFS) PhysFootprint(rel string) (int64, bool) {
	f.seen = rel
	return 123, true
}

// fullFilePhysFS 同时实现 PhysFootprint + PhysBound。
type fullFilePhysFS struct {
	syncpkg.FS
	bound int64
}

func (f *fullFilePhysFS) PhysFootprint(string) (int64, bool) { return 456, true }
func (f *fullFilePhysFS) PhysBound(int64) int64              { return f.bound }

// dirChainOnlyFS 只实现 DirChainFootprint（缺 DirPhysBound）。
type dirChainOnlyFS struct{ syncpkg.FS }

func (f *dirChainOnlyFS) DirChainFootprint(context.Context, string) (int64, bool) { return 321, true }

// fullDirFS 同时实现 DirChainFootprint + DirPhysBound。
type fullDirFS struct {
	syncpkg.FS
	bound int64
}

func (f *fullDirFS) DirChainFootprint(context.Context, string) (int64, bool) { return 654, true }
func (f *fullDirFS) DirPhysBound() int64                                     { return f.bound }

// newPhysSet 构造仅含外部卷 "v"（ACL 仅允许 alice）的卷集。
func newPhysSet(t *testing.T, fs syncpkg.FS) *registry.Set {
	t.Helper()
	vs := registry.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = vs.Close() })
	acl := volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"alice": {}}}
	if err := vs.AddExternalVolume(volume.Volume{Name: "v", Type: "phys-fake", ACL: acl}, physFakeBackend{fs: fs}); err != nil {
		t.Fatalf("AddExternalVolume: %v", err)
	}
	return vs
}

// newPhysFootprinter 构造测试用 Footprinter（本地 FS 基座支撑 ResolveUserLocation 路径解析）。
func newPhysFootprinter(t *testing.T, fs syncpkg.FS) (volume.Volume, func() *registry.Set) {
	t.Helper()
	vs := newPhysSet(t, fs)
	v, ok := vs.ByNameFor("alice", "v")
	if !ok {
		t.Fatal("ByNameFor 应找到卷 v")
	}
	return v, func() *registry.Set { return vs }
}

// TestFootprinter_NoPhysicalCapability：内层 FS 无物理能力（probe false）⇒ 全部 0/false。
func TestFootprinter_NoPhysicalCapability(t *testing.T) {
	t.Parallel()
	base := syncpkg.NewLocalFS(t.TempDir(), nil)
	_, setFn := newPhysFootprinter(t, base)
	p := filesphys.Footprinter{Set: setFn}

	if _, ok := p.PhysFootprint("v", "alice", "dir/f.bin"); ok {
		t.Fatal("无 PhysFootprint 能力应 false")
	}
	if got := p.PhysBound("alice", "v", 100); got != 0 {
		t.Fatalf("无 PhysBound 能力应 0，got %d", got)
	}
	if _, ok := p.DirChainFootprint("v", "alice", "d"); ok {
		t.Fatal("无 DirChainFootprint 能力应 false")
	}
	if got := p.DirPhysBound("alice", "v"); got != 0 {
		t.Fatalf("无 DirPhysBound 能力应 0，got %d", got)
	}
}

// TestFootprinter_FileFootprintWithoutBound：只实现 PhysFootprint ⇒ 实测可用、PhysBound 回落 0。
func TestFootprinter_FileFootprintWithoutBound(t *testing.T) {
	t.Parallel()
	fs := &onlyFileFootFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	_, setFn := newPhysFootprinter(t, fs)
	p := filesphys.Footprinter{Set: setFn}

	got, ok := p.PhysFootprint("v", "alice", "dir/f.bin")
	if !ok || got != 123 {
		t.Fatalf("PhysFootprint 应返回替身值 123，got (%d,%v)", got, ok)
	}
	if fs.seen == "" {
		t.Fatal("PhysFootprint 必须把解析后的卷内键传给内层（非空）")
	}
	// 只实现 PhysFootprint 时 PhysBound 类型断言失败 ⇒ 0（由装配层 max(logical, ...) 兜底）。
	if b := p.PhysBound("alice", "v", 100); b != 0 {
		t.Fatalf("缺 PhysBound 应返回 0，got %d", b)
	}
}

// TestFootprinter_FullFilePhys：PhysFootprint 实测与 PhysBound 上界都原样返回。
func TestFootprinter_FullFilePhys(t *testing.T) {
	t.Parallel()
	fs := &fullFilePhysFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), bound: 999}
	_, setFn := newPhysFootprinter(t, fs)
	p := filesphys.Footprinter{Set: setFn}

	if got, ok := p.PhysFootprint("v", "alice", "a.bin"); !ok || got != 456 {
		t.Fatalf("PhysFootprint=(%d,%v) want (456,true)", got, ok)
	}
	if got := p.PhysBound("alice", "v", 50); got != 999 {
		t.Fatalf("PhysBound=%d want 999", got)
	}
}

// TestFootprinter_DirCapabilities：只有 DirChainFootprint ⇒ DirPhysBound 0；齐全 ⇒ 原样返回。
func TestFootprinter_DirCapabilities(t *testing.T) {
	t.Parallel()
	// 仅 DirChainFootprint（缺 DirPhysBound）。
	{
		fs := &dirChainOnlyFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
		_, setFn := newPhysFootprinter(t, fs)
		p := filesphys.Footprinter{Set: setFn}
		if n, ok := p.DirChainFootprint("v", "alice", "d"); !ok || n != 321 {
			t.Fatalf("DirChainFootprint=(%d,%v) want (321,true)", n, ok)
		}
		if b := p.DirPhysBound("alice", "v"); b != 0 {
			t.Fatalf("缺 DirPhysBound 应返回 0，got %d", b)
		}
	}
	// 两者齐全。
	{
		fs := &fullDirFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), bound: 777}
		_, setFn := newPhysFootprinter(t, fs)
		p := filesphys.Footprinter{Set: setFn}
		if n, ok := p.DirChainFootprint("v", "alice", "d"); !ok || n != 654 {
			t.Fatalf("DirChainFootprint=(%d,%v) want (654,true)", n, ok)
		}
		if b := p.DirPhysBound("alice", "v"); b != 777 {
			t.Fatalf("DirPhysBound=%d want 777", b)
		}
	}
}

// TestFootprinter_Rejections：未知卷 / 未授权 owner / 空路径 / 非法路径 ⇒ false/0。
func TestFootprinter_Rejections(t *testing.T) {
	t.Parallel()
	fs := &fullDirFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), bound: 5}
	_, setFn := newPhysFootprinter(t, fs)
	p := filesphys.Footprinter{Set: setFn}

	// 未知卷。
	if _, ok := p.PhysFootprint("ghost", "alice", "a.bin"); ok {
		t.Fatal("未知卷 PhysFootprint 应 false")
	}
	// 未授权 owner（ACL 仅允许 alice）。
	if _, ok := p.PhysFootprint("v", "bob", "a.bin"); ok {
		t.Fatal("未授权 owner PhysFootprint 应 false")
	}
	if _, ok := p.DirChainFootprint("v", "bob", "d"); ok {
		t.Fatal("未授权 owner DirChainFootprint 应 false")
	}
	// 空路径（目录解析显式拒绝）。
	if _, ok := p.DirChainFootprint("v", "alice", ""); ok {
		t.Fatal("空路径 DirChainFootprint 应 false")
	}
	// 非法路径（ResolveUserLocation 失败）：含 `..` 段。
	for _, bad := range []string{"../escape", "a/../b"} {
		if _, ok := p.PhysFootprint("v", "alice", bad); ok {
			t.Fatalf("非法路径 %q PhysFootprint 应 false", bad)
		}
		if _, ok := p.DirChainFootprint("v", "alice", bad); ok {
			t.Fatalf("非法路径 %q DirChainFootprint 应 false", bad)
		}
	}
}
