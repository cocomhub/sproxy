// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package authn

import (
	"context"
	"testing"
)

// --- 身份上下文往返（上移自 pkg/server/auth.go）---

// TestIdentity_RoundTrip 锁定三个键各自的写入→读回。
func TestIdentity_RoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	if got := ActorFrom(ctx); got != "" {
		t.Fatalf("空 ctx 的 ActorFrom = %q, want 空", got)
	}
	if got := EntryIDFrom(ctx); got != "" {
		t.Fatalf("空 ctx 的 EntryIDFrom = %q, want 空", got)
	}
	if got := PrincipalFrom(ctx); got != nil {
		t.Fatalf("空 ctx 的 PrincipalFrom = %v, want nil", got)
	}

	ctx = WithActor(ctx, "ak-alice")
	ctx = WithEntryID(ctx, "sk-1")
	p := &Principal{AK: "ak-alice", Owner: "alice", Role: "admin", Mesh: "m1"}
	ctx = WithPrincipal(ctx, p)

	if got := ActorFrom(ctx); got != "ak-alice" {
		t.Fatalf("ActorFrom = %q", got)
	}
	if got := EntryIDFrom(ctx); got != "sk-1" {
		t.Fatalf("EntryIDFrom = %q", got)
	}
	got := PrincipalFrom(ctx)
	if got == nil || got.AK != "ak-alice" || got.Owner != "alice" || got.Role != "admin" {
		t.Fatalf("PrincipalFrom = %+v", got)
	}
}

// TestIdentity_KeysDoNotCollide 锁定三个键互不干扰（同 ctx 共存）。
//
// 判据：曾把它们合用一个 key 类型会导致「写 actor 后读 principal 读到非预期值」
// 这类静默串味；三个独立 key 类型是唯一可靠隔离。
func TestIdentity_KeysDoNotCollide(t *testing.T) {
	t.Parallel()
	ctx := WithActor(context.Background(), "a")
	ctx = WithEntryID(ctx, "e")
	ctx = WithPrincipal(ctx, &Principal{AK: "a"})

	if ActorFrom(ctx) != "a" || EntryIDFrom(ctx) != "e" {
		t.Fatal("三个键发生串味")
	}
	if p := PrincipalFrom(ctx); p == nil || p.AK != "a" {
		t.Fatalf("Principal 被覆盖: %+v", p)
	}
	// 只写 principal 时 actor 仍为空（不互相填充）。
	only := WithPrincipal(context.Background(), &Principal{AK: "x"})
	if ActorFrom(only) != "" {
		t.Fatalf("只设 principal 时 ActorFrom = %q, want 空", ActorFrom(only))
	}
}

// TestIdentity_NilPrincipal 锁定显式写 nil Principal 的读回语义。
//
// 判据：`WithPrincipal(ctx, nil)` 必须与「未设置」等价（读回 nil），
// 不能因为 ctx 里存了 typed-nil 就在断言处炸掉。
func TestIdentity_NilPrincipal(t *testing.T) {
	t.Parallel()
	ctx := WithPrincipal(context.Background(), nil)
	if got := PrincipalFrom(ctx); got != nil {
		t.Fatalf("显式 nil Principal 应读回 nil, got %+v", got)
	}
}
