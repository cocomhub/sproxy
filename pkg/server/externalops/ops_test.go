// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

import (
	"context"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestService_NilSafe 锁定零值/nil 依赖时所有入口不 panic 且 fail-closed。
//
// 判据 16/36：装配层以 `h.externalOps().X(...)` 直调；零值 `externalVolumeOps{}`
// 与 nil Deps 都必须安全返回 (false, nil) 而不是 panic。
func TestService_NilSafe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var zero Service

	if zero.set() != nil || zero.log() == nil {
		t.Fatal("零值 Service 的 set 应为 nil、log 应为默认 logger")
	}
	if _, ok := zero.externalFS("", "v"); ok {
		t.Fatal("零值 Service 的 externalFS 应 ok=false")
	}
	zero.invalidateObject("v", "k")
	zero.invalidatePath("v", "k")

	if ok, err := zero.ExternalDelete(ctx, "o", "v", "p", ""); ok || err != nil {
		t.Fatalf("零值 ExternalDelete = %v/%v, want false/nil", ok, err)
	}
	if ok, err := zero.ExternalProbe(ctx, "o", "v", "p"); ok || err != nil {
		t.Fatalf("零值 ExternalProbe = %v/%v, want false/nil", ok, err)
	}
	if _, _, err := zero.ExternalStat(ctx, "o", "v", "p"); err != nil {
		t.Fatalf("零值 ExternalStat err = %v, want nil", err)
	}
	if ok, err := zero.ExternalMkdir(ctx, "o", "v", "d"); ok || err != nil {
		t.Fatalf("零值 ExternalMkdir = %v/%v, want false/nil", ok, err)
	}
	if ok, err := zero.ExternalRemoveDir(ctx, "o", "v", "d", false); ok || err != nil {
		t.Fatalf("零值 ExternalRemoveDir = %v/%v, want false/nil", ok, err)
	}
	if ok, err := zero.ExternalRename(ctx, "o", "v", "a", "b", ""); ok || err != nil {
		t.Fatalf("零值 ExternalRename = %v/%v, want false/nil", ok, err)
	}
	if _, ok, err := zero.ExternalMeta(ctx, "o", "v", "p"); ok || err != nil {
		t.Fatalf("零值 ExternalMeta = %v/%v, want false/nil", ok, err)
	}
}

// TestVolumeKey 锁定外部卷键空间换算（恒 `<owner>/user/<rel>`；越界拒绝）。
func TestVolumeKey(t *testing.T) {
	t.Parallel()
	v := volume.Volume{Name: "disk1", Type: "s3"}

	if got, ok := VolumeKey(v, "alice", "docs/a.txt"); !ok || got != "alice/user/docs/a.txt" {
		t.Fatalf("VolumeKey = %q/%v, want alice/user/docs/a.txt", got, ok)
	}
	// 路径穿越/绝对路径必须被拒绝（fail-closed，不返回可疑键）。
	// 空 rel 是**合法**的（卷根位于 `<owner>/user`，Mkdir/RemoveDir 用），故不列入。
	for _, bad := range []string{"../escape.txt", "/abs.txt"} {
		if got, ok := VolumeKey(v, "alice", bad); ok {
			t.Fatalf("VolumeKey(%q) 应拒绝，得到 %q", bad, got)
		}
	}
}

// TestChecksumAndSize_NilFS 锁定无 meta 载体时返回空串（调用方据此跳过校验）。
func TestChecksumAndSize_NilFS(t *testing.T) {
	t.Parallel()
	if got, sz := ChecksumAndSize(context.Background(), nil, "k"); got != "" || sz != 0 {
		t.Fatalf("ChecksumAndSize(nil) = %q/%d, want \"\"/0", got, sz)
	}
}
