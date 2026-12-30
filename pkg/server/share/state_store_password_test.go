// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestStateBackedStore_CreatePreservesPasswordHash 锁定 StateStore 后端创建分享时
// 必须原样保存 PasswordHash：此前 StateBackedStore.Create 构造 Link 漏了该字段，
// 口令保护分享在生产（StateStore 后端）被静默降级为无口令公开链接。
func TestStateBackedStore_CreatePreservesPasswordHash(t *testing.T) {
	t.Parallel()
	f := newFakeState()
	s := NewStateBackedStore(f, nil, "", testutil.DiscardLogger())
	const hash = "SCRYPT-HASH-EXAMPLE-ONLY"
	link, err := s.Create(Spec{
		Filename: "EXAMPLE-share.bin", TenantID: "alice", Rel: "user/EXAMPLE-share.bin",
		Owner: "ak-1", TTL: time.Hour, PasswordHash: hash,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if link.PasswordHash != hash {
		t.Fatalf("Create 返回 link.PasswordHash=%q want %q", link.PasswordHash, hash)
	}
	peek := s.Peek(link.Token)
	if peek == nil {
		t.Fatal("Peek 应读到刚创建的分享")
	}
	if peek.PasswordHash != hash {
		t.Fatalf("StateStore 持久化回读 PasswordHash=%q want %q", peek.PasswordHash, hash)
	}
}
