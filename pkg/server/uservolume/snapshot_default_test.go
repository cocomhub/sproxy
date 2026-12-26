// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestEnsureDefaultSecretSnapshotPath 锁定默认快照路径：仅 secretdata 且未显式配置时注入；
// 显式路径/其它类型保持不变。
func TestEnsureDefaultSecretSnapshotPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	got := uservolume.EnsureDefaultSecretSnapshotPath(root, "alice", "vault", volume.TypeSecretdata, nil, true)
	want := filepath.Join(root, "alice", "meta", "cache", "secret-index", "vault.snap")
	if got["index_snapshot_path"] != want {
		t.Fatalf("snapshot path=%v，want %s", got["index_snapshot_path"], want)
	}
	explicit := map[string]any{"index_snapshot_path": "/x/y.snap"}
	if out := uservolume.EnsureDefaultSecretSnapshotPath(root, "alice", "vault", volume.TypeSecretdata, explicit, true); out["index_snapshot_path"] != "/x/y.snap" {
		t.Fatalf("显式路径不得覆盖：%v", out)
	}
	if out := uservolume.EnsureDefaultSecretSnapshotPath(root, "alice", "vault", volume.TypeSecretdata, nil, false); out == nil || out["scan_checkpoint_path"] != want+".scan" {
		t.Fatalf("远端 target 仅应注入续扫检查点路径（不默认信任完整快照）：%v", out)
	} else if _, hasSnap := out["index_snapshot_path"]; hasSnap {
		t.Fatalf("远端 target 默认不得注入 index_snapshot_path：%v", out)
	}
	other := map[string]any{"target": "main/s"}
	if out := uservolume.EnsureDefaultSecretSnapshotPath(root, "alice", "plain", "baidupcs", other, true); len(out) != 1 || out["target"] != "main/s" {
		t.Fatalf("非 secretdata 不得注入：%v", out)
	}
}

// TestRemoveDefaultSecretSnapshot_CleansScanCheckpoint 锁删除用户卷时同时回收默认快照
// 与未完成扫描的 `.scan` 检查点（同名重建不得继承旧进度）。
func TestRemoveDefaultSecretSnapshot_CleansScanCheckpoint(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p := filepath.Join(root, "alice", "meta", "cache", "secret-index", "vault.snap")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	for _, f := range []string{p, p + ".scan"} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", f, err)
		}
	}
	if err := uservolume.RemoveDefaultSecretSnapshot(root, "alice", "vault", volume.TypeSecretdata, nil, false); err != nil {
		t.Fatalf("RemoveDefaultSecretSnapshot: %v", err)
	}
	for _, f := range []string{p, p + ".scan"} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("应删除 %s（err=%v）", f, err)
		}
	}
}
