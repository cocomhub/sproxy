// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// --- WrapOption 生效 / storageVolumeOf / 计数器构造 ---

// TestWrapOptions_AssignFields 锁定三个 WrapOption 真的写到 wrapConfig 对应字段。
//
// 判据：option 闭包最容易「参数名写错但编译通过」（同类型不同字段），
// 只断言「不 panic」发现不了；必须逐字段核对。
func TestWrapOptions_AssignFields(t *testing.T) {
	t.Parallel()
	c := &wrapConfig{}
	WithLedgerDir("/ledger")(c)
	WithLedgerDirIfLocal("/local-ledger")(c)
	c2 := &wrapConfig{}
	WithFSDecorator(func(_ string, raw syncpkg.FS) syncpkg.FS { return raw })(c2)

	if c.ledgerDir != "/ledger" {
		t.Fatalf("WithLedgerDir 未写入 ledgerDir, got %q", c.ledgerDir)
	}
	if c.ledgerDirIfLocal != "/local-ledger" {
		t.Fatalf("WithLedgerDirIfLocal 未写入 ledgerDirIfLocal, got %q", c.ledgerDirIfLocal)
	}
	if c2.fsDecorator == nil {
		t.Fatal("WithFSDecorator 未写入 fsDecorator")
	}
}

// TestStorageVolumeOf_Identity 锁定「外部后端 + 显式卷名」的提升视图。
//
// 判据：`Kind` **恒为 KindStorage** —— 本入口仅承载真实字节的存储卷；
// 封装卷（KindWrapper）按设计零配额代码，不走本入口。若这里返回 Wrapper，
// 会让封装卷被错误计入配额。
func TestStorageVolumeOf_Identity(t *testing.T) {
	t.Parallel()
	sv := storageVolumeOf{name: "mydisk"}
	if sv.Name() != "mydisk" {
		t.Fatalf("Name = %q, want mydisk", sv.Name())
	}
	if sv.Kind() != volume.KindStorage {
		t.Fatalf("Kind = %v, want KindStorage（本入口只承载存储卷）", sv.Kind())
	}
}

// TestNewVolumeCounter_AndLocal 锁定两个计数器构造点都能建出可用计数器。
//
// 为什么两个都要测：它们是**不同落点**（卷 FS vs 节点本地目录）的唯一入口，
// 供「不走 WrapStorageVolume 的装配路径」使用；任一失效会让对应路径没有账本
// ⇒ 配额静默失效（fail-open）。
func TestNewVolumeCounter_AndLocal(t *testing.T) {
	t.Parallel()
	raw := syncpkg.NewLocalFS(t.TempDir(), nil)
	pool := quota.NewPool(1000)

	c1 := NewVolumeCounter(raw, 1000, pool)
	if c1 == nil {
		t.Fatal("NewVolumeCounter 返回 nil")
	}
	if c1.Capacity() != 1000 {
		t.Fatalf("Capacity = %d, want 1000", c1.Capacity())
	}

	c2 := NewLocalVolumeCounter(t.TempDir(), 500, pool)
	if c2 == nil {
		t.Fatal("NewLocalVolumeCounter 返回 nil")
	}
	if c2.Capacity() != 500 {
		t.Fatalf("Capacity = %d, want 500", c2.Capacity())
	}
}

// TestCapacityFS_CounterReachable 锁定 Counter() 返回构造时的同一实例。
func TestCapacityFS_CounterReachable(t *testing.T) {
	t.Parallel()
	c := NewVolumeCounter(syncpkg.NewLocalFS(t.TempDir(), nil), 100, quota.NewPool(100))
	f := &CapacityFS{counter: c}
	if f.Counter() != c {
		t.Fatal("Counter() 必须返回构造时注入的实例（不得重新构造）")
	}
}

var _ registry.StorageVolume = storageVolumeOf{}
