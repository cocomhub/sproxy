// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dedupview

import (
	"os"
	"path/filepath"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

func ownerDedupFS(t *testing.T, owner string) syncpkg.FS {
	t.Helper()
	base := t.TempDir()
	rel := filepath.Join(base, owner, "user", "docs")
	if err := os.MkdirAll(rel, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(rel, n), []byte("same-content"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return syncpkg.NewLocalFS(base, nil)
}

// TestRunScan_SameNameUserVolumeUsesOwnerFS 同名用户卷（alice/vault、bob/vault）的
// dedup scan 必须按 (owner, name) 取外部 FS；旧实现按卷名取 FS ⇒ 404（不扫），或扫错卷。
func TestRunScan_SameNameUserVolumeUsesOwnerFS(t *testing.T) {
	t.Parallel()
	fsA := ownerDedupFS(t, "alice")
	fsB := ownerDedupFS(t, "bob")
	volFor := func(owner, name string) (volume.Volume, bool) {
		if name != "vault" || (owner != "alice" && owner != "bob") {
			return volume.Volume{}, false
		}
		return volume.Volume{Name: "vault", Owner: owner, Type: "ext",
			ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{owner: {}}}}, true
	}
	s := New(Deps{
		VolumeByName: volFor,
		// 模拟旧装配：仅卷名的 ExternalFS 在同名多 owner 歧义下返回 false。
		ExternalFS: func(name string) (syncpkg.FS, bool) { return nil, false },
		ExternalFSFor: func(owner, name string) (syncpkg.FS, bool) {
			if name != "vault" {
				return nil, false
			}
			switch owner {
			case "alice":
				return fsA, true
			case "bob":
				return fsB, true
			}
			return nil, false
		},
	})
	for _, owner := range []string{"alice", "bob"} {
		rep, err := s.runScan(t.Context(), owner, Query{Volume: "vault", Mode: "scan"})
		if err != nil {
			t.Fatalf("%s 同名用户卷 scan 应成功，got err=%v", owner, err)
		}
		if rep == nil || rep.ScannedFiles != 2 || len(rep.Groups) != 1 {
			t.Fatalf("%s scan 报告应为 2 文件 1 重复组，got %+v", owner, rep)
		}
	}
}
