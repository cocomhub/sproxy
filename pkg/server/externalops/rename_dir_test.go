// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalops

import (
	"context"
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
)

func TestExternalRenameDir_RenamesTreeAndInvalidates(t *testing.T) {
	t.Parallel()
	f := newDirFixture(t)
	f.fs.mkdir("alice/user/old")
	f.fs.mkdir("alice/user/old/sub")
	f.fs.put("alice/user/old/sub/a.txt", "a")

	handled, err := f.svc.ExternalRenameDir(context.Background(), "alice", "ext", "old", "moved/renamed")
	if !handled || err != nil {
		t.Fatalf("dir rename failed: handled=%v err=%v", handled, err)
	}
	if _, serr := f.fs.Stat(context.Background(), "alice/user/old"); serr == nil {
		t.Fatal("old directory should be gone")
	}
	if e, serr := f.fs.Stat(context.Background(), "alice/user/moved/renamed"); serr != nil || e == nil || !e.IsDir {
		t.Fatalf("new directory missing: e=%+v err=%v", e, serr)
	}
	if e, serr := f.fs.Stat(context.Background(), "alice/user/moved/renamed/sub/a.txt"); serr != nil || e == nil || e.Size != 1 {
		t.Fatalf("moved child missing: e=%+v err=%v", e, serr)
	}
	if len(f.paths) != 2 {
		t.Fatalf("expected source+target invalidation, got %v", f.paths)
	}
	prefix := volume.VolumeInstanceKey("alice", "ext") + "|"
	if f.paths[0] != prefix+"alice/user/old" || f.paths[1] != prefix+"alice/user/moved/renamed" {
		t.Fatalf("invalidations = %v", f.paths)
	}
}

func TestExternalRenameDir_FileNotHandledAndConflicts(t *testing.T) {
	t.Parallel()
	f := newDirFixture(t)
	f.fs.put("alice/user/file.txt", "x")
	f.fs.mkdir("alice/user/d1")
	f.fs.mkdir("alice/user/d2")

	handled, err := f.svc.ExternalRenameDir(context.Background(), "alice", "ext", "file.txt", "moved.txt")
	if handled || err != nil {
		t.Fatalf("file source should fall through: handled=%v err=%v", handled, err)
	}
	handled, err = f.svc.ExternalRenameDir(context.Background(), "alice", "ext", "d1", "d2")
	if !handled || httpStatus(t, err) != http.StatusConflict {
		t.Fatalf("existing target should 409: handled=%v err=%v", handled, err)
	}
	if _, serr := f.fs.Stat(context.Background(), "alice/user/d1"); serr != nil {
		t.Fatal("conflict must not move source")
	}
	handled, err = f.svc.ExternalRenameDir(context.Background(), "alice", "ghost", "d1", "d3")
	if handled || err != nil {
		t.Fatalf("unknown volume should (false,nil): handled=%v err=%v", handled, err)
	}
}

func TestExternalRenameDir_RejectsMoveIntoOwnSubtree(t *testing.T) {
	t.Parallel()
	f := newDirFixture(t)
	f.fs.mkdir("alice/user/old")
	f.fs.mkdir("alice/user/old/sub")
	f.fs.put("alice/user/old/sub/a.txt", "a")

	handled, err := f.svc.ExternalRenameDir(context.Background(), "alice", "ext", "old", "old/newparent/moved")
	if !handled || httpStatus(t, err) != http.StatusBadRequest {
		t.Fatalf("移入自身子树应 handled=true + 400: handled=%v err=%v", handled, err)
	}
	if _, serr := f.fs.Stat(context.Background(), "alice/user/old/newparent"); serr == nil {
		t.Fatal("拒绝前不得创建目标父目录")
	}
	if _, serr := f.fs.Stat(context.Background(), "alice/user/old/sub/a.txt"); serr != nil {
		t.Fatalf("源目录不应被破坏: %v", serr)
	}
}
