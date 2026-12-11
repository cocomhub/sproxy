// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume_test

import (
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
	if out := uservolume.EnsureDefaultSecretSnapshotPath(root, "alice", "vault", volume.TypeSecretdata, nil, false); out != nil {
		t.Fatalf("非本地 target 不得注入：%v", out)
	}
	other := map[string]any{"target": "main/s"}
	if out := uservolume.EnsureDefaultSecretSnapshotPath(root, "alice", "plain", "baidupcs", other, true); len(out) != 1 || out["target"] != "main/s" {
		t.Fatalf("非 secretdata 不得注入：%v", out)
	}
}
