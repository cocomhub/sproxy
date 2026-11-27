// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

import (
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// fsdecorator_test.go 钉住「整卷唯一入口支持 FS 装饰器」：
//
//   - 装饰器在 `WrapStorageVolume` **内部**应用（4 个装配入口零改动自动继承）；
//   - `be.FS()` 仍只调用**一次**（不新增 R27 直连点）；
//   - 装饰器包在 `CapacityFS` **内层**（数据面语义），而非顶层；
//   - 账本底座仍是**未装饰**的原始 FS（下面用 `Inner()` 与 `be.fs` 同一性间接钉住数据面，
//     账本底座不变由实现保证——counter 在 `raw` 上构造）。

// fakeBackend 是返回真实 LocalFS 的最小外部后端（`WrapStorageVolume` 需可读写卷 FS 建账本）。
type fakeBackend struct {
	fs    syncpkg.FS
	calls int
}

func newFakeBackend(t *testing.T) *fakeBackend {
	t.Helper()
	return &fakeBackend{fs: syncpkg.NewLocalFS(t.TempDir(), nil)}
}

func (b *fakeBackend) FS() syncpkg.FS {
	b.calls++
	return b.fs
}

func (b *fakeBackend) Close() error { return nil }

// markerFS 标识「已被 FS 装饰器包装」（其余能力透传被包装的 FS）。
type markerFS struct {
	syncpkg.FS
}

// capacityFSOf 断言 `wrapped.FS()` 顶层是 `*CapacityFS` 并返回它
// （装饰后的 FS 必须在其**内层**，不能被提到顶层）。
func capacityFSOf(t *testing.T, wrapped registry.ExternalBackend) *CapacityFS {
	t.Helper()
	if wrapped == nil {
		t.Fatal("WrapStorageVolume 返回 nil")
	}
	if _, ok := wrapped.FS().(*markerFS); ok {
		t.Fatal("装饰器结果不应位于顶层（顶层必须是 CapacityFS 以保证卷级记账强制）")
	}
	cf, ok := wrapped.FS().(*CapacityFS)
	if !ok {
		t.Fatalf("数据面顶层应为 *CapacityFS，实际 %T", wrapped.FS())
	}
	return cf
}

// TestWrapStorageVolume_AppliesFSDecoratorViaOption 局部 option 注入装饰器：
// 数据结构、卷名、原始 FS 入参、`.FS()` 单次调用全部锁定。
func TestWrapStorageVolume_AppliesFSDecoratorViaOption(t *testing.T) {
	t.Parallel()
	be := newFakeBackend(t)
	calls := 0
	var gotRaw syncpkg.FS
	wrapped := WrapStorageVolume("v", be, nil, nil, 0, 0,
		WithFSDecorator(func(name string, raw syncpkg.FS) syncpkg.FS {
			calls++
			gotRaw = raw
			if name != "v" {
				t.Errorf("装饰器收到的卷名 = %q, want %q", name, "v")
			}
			return &markerFS{FS: raw}
		}))

	cf := capacityFSOf(t, wrapped)
	if calls != 1 {
		t.Fatalf("装饰器调用次数 = %d, want 1", calls)
	}
	if gotRaw != be.fs {
		t.Fatal("装饰器应收到原始卷 FS 实例（be.FS() 的返回）")
	}
	if _, ok := cf.Inner().(*markerFS); !ok {
		t.Fatalf("CapacityFS 内层应为装饰后 FS（*markerFS），实际 %T", cf.Inner())
	}
	if be.calls != 1 {
		t.Fatalf("be.FS() 调用次数 = %d, want 1（不新增直连点 / R27 预算不上调）", be.calls)
	}
}

// TestWrapStorageVolume_NoDecoratorUsesRaw 无装饰器（含装饰器返回 nil）时数据面回落原始 FS。
func TestWrapStorageVolume_NoDecoratorUsesRaw(t *testing.T) {
	t.Parallel()
	be := newFakeBackend(t)
	wrapped := WrapStorageVolume("v", be, nil, nil, 0, 0)
	cf := capacityFSOf(t, wrapped)
	if cf.Inner() != be.fs {
		t.Fatalf("无装饰器时数据面应为原始 FS，实际 %T", cf.Inner())
	}
	if be.calls != 1 {
		t.Fatalf("be.FS() 调用次数 = %d, want 1", be.calls)
	}

	// 装饰器返回 nil ⇒ 视为不装饰（防御 nil 内层导致后续调用 panic）。
	be2 := newFakeBackend(t)
	wrapped2 := WrapStorageVolume("v", be2, nil, nil, 0, 0,
		WithFSDecorator(func(string, syncpkg.FS) syncpkg.FS { return nil }))
	if capacityFSOf(t, wrapped2).Inner() != be2.fs {
		t.Fatal("装饰器返回 nil 时应回落原始 FS")
	}
}

// TestSetFSDecorator_PackageLevel 进程级 setter：4 装配入口自动继承；局部 option 优先；
// 传 nil 清除。
func TestSetFSDecorator_PackageLevel(t *testing.T) {
	// sproxy:serial: 进程级装饰器是全局状态，本用例校验 setter 语义，无法与其他用例并行。
	globalCalls, optionCalls := 0, 0
	SetFSDecorator(func(_ string, raw syncpkg.FS) syncpkg.FS {
		globalCalls++
		return &markerFS{FS: raw}
	})
	t.Cleanup(func() { SetFSDecorator(nil) })

	// (a) 无局部 option ⇒ 进程级装饰器生效。
	be1 := newFakeBackend(t)
	w1 := WrapStorageVolume("v", be1, nil, nil, 0, 0)
	if globalCalls != 1 {
		t.Fatalf("进程级装饰器调用次数 = %d, want 1", globalCalls)
	}
	if _, ok := capacityFSOf(t, w1).Inner().(*markerFS); !ok {
		t.Fatal("进程级装饰器未应用到数据面")
	}

	// (b) 局部 option 优先于进程级。
	be2 := newFakeBackend(t)
	w2 := WrapStorageVolume("v2", be2, nil, nil, 0, 0,
		WithFSDecorator(func(_ string, raw syncpkg.FS) syncpkg.FS {
			optionCalls++
			return &markerFS{FS: raw}
		}))
	if optionCalls != 1 {
		t.Fatalf("局部装饰器调用次数 = %d, want 1", optionCalls)
	}
	if globalCalls != 1 {
		t.Fatalf("局部 option 存在时不应再调用进程级装饰器（globalCalls=%d）", globalCalls)
	}
	if _, ok := capacityFSOf(t, w2).Inner().(*markerFS); !ok {
		t.Fatal("局部装饰器未应用到数据面")
	}

	// (c) SetFSDecorator(nil) 清除 ⇒ 回到原始 FS。
	SetFSDecorator(nil)
	be3 := newFakeBackend(t)
	w3 := WrapStorageVolume("v3", be3, nil, nil, 0, 0)
	if capacityFSOf(t, w3).Inner() != be3.fs {
		t.Fatal("SetFSDecorator(nil) 后数据面应回到原始 FS")
	}
	if globalCalls != 1 {
		t.Fatalf("清除后不应再调用进程级装饰器（globalCalls=%d）", globalCalls)
	}
}
