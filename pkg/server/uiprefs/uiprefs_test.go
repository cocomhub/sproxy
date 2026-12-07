// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uiprefs

import (
	"context"
	"testing"
)

// TestUIPrefs_NormalizeDefaults 锁定归一化后的安全默认值。
//
// 判据：配置损坏/缺字段时必须回落到**安全默认**（软删 + 不跳过确认），
// 绝不能因为字段缺失就变成硬删或跳过确认。
func TestUIPrefs_NormalizeDefaults(t *testing.T) {
	t.Parallel()
	var zero UIPrefs
	got := zero.Normalize()
	if got.Delete.DefaultMode != UIDeleteModeSoft {
		t.Fatalf("零值默认模式 = %q, want %q", got.Delete.DefaultMode, UIDeleteModeSoft)
	}
	if got.Delete.SkipConfirm {
		t.Fatal("零值不得跳过确认（安全默认必须要求确认）")
	}
}

// TestUIPrefs_NormalizeKeepsExplicit 锁定显式值不被默认覆盖。
func TestUIPrefs_NormalizeKeepsExplicit(t *testing.T) {
	t.Parallel()
	skip := true
	p := UIPrefs{Delete: UIDeletePrefs{DefaultMode: UIDeleteModeHard, SkipConfirm: skip}}
	got := p.Normalize()
	if got.Delete.DefaultMode != UIDeleteModeHard {
		t.Fatalf("显式 hard 被改成 %q", got.Delete.DefaultMode)
	}
	if !got.Delete.SkipConfirm {
		t.Fatal("显式 skip_confirm=true 被改回 false")
	}
}

// TestService_NilSafe 锁定零值 Service 的 nil 安全（判据 16）。
func TestService_NilSafe(t *testing.T) {
	t.Parallel()
	var s *Service
	if !s.DeleteDefaultSoft("alice") {
		t.Fatal("nil Service 必须回落安全默认（软删）")
	}
	if got := s.requestOwner(nil); got != "" {
		t.Fatalf("nil Service requestOwner = %q, want 空", got)
	}
	if got := s.normalizeOwner("alice"); got != "alice" {
		t.Fatalf("nil Service normalizeOwner = %q, want 恒等", got)
	}
	s.recordAudit(context.Background(), Event{}) // 不得 panic
}
