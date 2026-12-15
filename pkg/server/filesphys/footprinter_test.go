// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesphys

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestFootprinter_NilSetSafe 锁定未注入卷集时的契约（全部回落「无物理量」）。
//
// 判据（安全）：物理量**未知**绝不能当成 0 —— 调用方（配额账本）会据此按逻辑量记账，
// 那在小文件/多目录场景下可能低记上千倍。所以 `PhysFootprint` 必须返回 ok=false，
// `PhysBound` 必须原样返回 logical（不下调）。
func TestFootprinter_NilSetSafe(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		p    Footprinter
	}{
		{"零值", Footprinter{}},
		{"Set 返回 nil", Footprinter{Set: func() *registry.Set { return nil }}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, ok := c.p.PhysFootprint("v", "alice", "user/a.bin"); ok {
				t.Fatal("未注入卷集时不得报物理量（未知 ≠ 0）")
			}
			// PhysBound 在无能力时返回 **0**（不是 logical）—— 取 max 由装配层
			// `physBoundFor` 负责。写断言前先读实现（判据 17）。
			if got := c.p.PhysBound("", "v", 100); got != 0 {
				t.Fatalf("PhysBound = %d, want 0（无能力由装配层取 max 兜底）", got)
			}
			if got := c.p.DirPhysBound("", "v"); got != 0 {
				t.Fatalf("DirPhysBound = %d, want 0", got)
			}
			if _, ok := c.p.DirChainFootprint("v", "alice", "user/d"); ok {
				t.Fatal("未注入卷集时目录链足迹不得报 ok")
			}
		})
	}
}

// TestFootprinter_NoCapabilityReturnsZero 锁定无物理量能力时一律 0。
//
// 判据：`physBoundFor`（装配层）用 `max(logical, PhysBound(...))` 兜底 ⇒ 本方法
// 返回 0 不会让配额下调。**零值不等于「未知」在这里是可接受的**，因为兜底在上一层。
func TestFootprinter_NoCapabilityReturnsZero(t *testing.T) {
	t.Parallel()
	vs := registry.NewSet(nil, nil, nil, nil, "")
	t.Cleanup(func() { _ = vs.Close() })
	p := Footprinter{Set: func() *registry.Set { return vs }}
	for _, logical := range []int64{0, 1, 100, -1} {
		if got := p.PhysBound("", "v", logical); got != 0 {
			t.Fatalf("logical=%d ⇒ PhysBound=%d, want 0", logical, got)
		}
	}
}
