// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import "path/filepath"

// 运行时 extra 键（由 uservolume 默认注入或用户显式配置；不写回 store）。
const (
	// ExtraIndexSnapshotPath 是完整索引快照路径（显式配置/本地 target 默认）⇒ 可信加速快照。
	ExtraIndexSnapshotPath = "index_snapshot_path"
	// ExtraScanCheckpointPath 是仅用于断点续扫的 `.scan` 检查点路径（远端 target 默认注入，
	// 不持久/信任完整索引快照；到期后删除）。
	ExtraScanCheckpointPath = "scan_checkpoint_path"
)

// DefaultIndexSnapshotPath 返回用户卷的默认索引快照路径（加密卷本地快照，重启免全量扫描）。
//
// 放在用户卷 store 根下（节点本地），而不是外部卷内：快照是**节点私有加速层**，写进远端卷
// 会污染卷布局/额外远端读写；加密由 writeIndexSnapshot 内部完成，本路径只决定落点。
func DefaultIndexSnapshotPath(storageRoot, owner, name string) string {
	return filepath.Join(storageRoot, owner, "meta", "cache", "secret-index", name+".snap")
}
