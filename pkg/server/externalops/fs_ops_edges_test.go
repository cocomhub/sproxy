// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

import (
	"context"
	"net/http"
	"testing"
)

func TestExternalMkdir_ExistingFileConflict(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs.put("alice/user/occupied.txt", "body")

	ok, err := f.svc.ExternalMkdir(context.Background(), "alice", "ext", "occupied.txt")
	if !ok || httpStatus(t, err) != http.StatusConflict {
		t.Fatalf("同名文件占位应 409: ok=%v err=%v", ok, err)
	}
	if f.fs.dirs["alice/user/occupied.txt"] {
		t.Fatal("同名文件路径不应被创建为目录")
	}
	if !f.fs.has("alice/user/occupied.txt") {
		t.Fatal("原文件不应被覆盖")
	}
}

func TestExternalRename_AutoCreatesNestedParent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs.put("alice/user/src.txt", "nested-body")

	ok, err := f.svc.ExternalRename(context.Background(), "alice", "ext", "src.txt", "nested/deep/dst.txt", "")
	if !ok || err != nil {
		t.Fatalf("ExternalRename = ok=%v err=%v", ok, err)
	}
	if !f.fs.has("alice/user/nested/deep/dst.txt") || f.fs.has("alice/user/src.txt") {
		t.Fatalf("嵌套目标移动结果不符 files=%v dirs=%v", f.fs.files, f.fs.dirs)
	}
	if !f.fs.dirs["alice/user/nested"] || !f.fs.dirs["alice/user/nested/deep"] {
		t.Fatalf("应创建嵌套父目录 dirs=%v", f.fs.dirs)
	}
}

func TestExternalRenameForce_ReplacesExistingTarget(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs.put("alice/user/src.txt", "new-body")
	f.fs.put("alice/user/dst.txt", "old-body")

	ok, err := f.svc.ExternalRenameForce(context.Background(), "alice", "ext", "src.txt", "dst.txt", "", false)
	if !ok || httpStatus(t, err) != http.StatusConflict {
		t.Fatalf("force=false 目标存在应 409: ok=%v err=%v", ok, err)
	}
	if !f.fs.has("alice/user/src.txt") {
		t.Fatal("非 force 失败不得移动源")
	}
	ok, err = f.svc.ExternalRenameForce(context.Background(), "alice", "ext", "src.txt", "dst.txt", "", true)
	if !ok || err != nil {
		t.Fatalf("force=true 覆盖失败: ok=%v err=%v", ok, err)
	}
	if got := string(f.fs.files["alice/user/dst.txt"]); got != "new-body" {
		t.Fatalf("目标内容=%q want new-body", got)
	}
	if f.fs.has("alice/user/src.txt") {
		t.Fatal("源应已移走")
	}
}
