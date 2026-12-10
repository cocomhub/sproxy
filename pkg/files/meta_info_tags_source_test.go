// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"testing"
)

// TestGetMetaInfo_TagsFromTagStore 锁定 `GetMetaInfo.Tags` 与 `tag show` **同源**。
//
// 真机回归（2026-12-10）：vaultlocal（trusted 卷）上 `sclient tag show` 有值（a,z），
// 但 `sclient meta` 的 tags 为空——因为 GetMetaInfo 直接读 meta 桶 sidecar 的 FileMeta.Tags，
// 而标签实际写在卷原生 meta 的 Extra["tags"] ⇒ 两条读路径不同源。
func TestGetMetaInfo_TagsFromTagStore(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	body := []byte("meta-tags-src")
	env.upload(t, "alice", "t.txt", body, sha256Hex(body), 0)
	if err := env.svc.TagFiles("alice", []string{"t.txt"}, []string{"z", "a"}); err != nil {
		t.Fatalf("TagFiles: %v", err)
	}

	info, err := env.svc.GetMetaInfo(context.Background(), GetMetaInput{Owner: "alice", RemotePath: "t.txt"})
	if err != nil {
		t.Fatalf("GetMetaInfo: %v", err)
	}
	if len(info.Tags) != 2 || info.Tags[0] != "a" || info.Tags[1] != "z" {
		t.Fatalf("GetMetaInfo.Tags = %v，期望 [a z]（必须与 tag store 同源）", info.Tags)
	}
	// 与 tag show 的读路径一致（同一实现）。
	if got := env.svc.tagsFor("alice", env.tenantFor("alice"), "t.txt"); len(got) != 2 {
		t.Fatalf("tagsFor = %v，期望 2 项", got)
	}
}
