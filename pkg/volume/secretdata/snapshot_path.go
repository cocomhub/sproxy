// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import "path/filepath"

// DefaultIndexSnapshotPath 返回用户卷的默认索引快照路径（加密卷本地快照，重启免全量扫描）。
//
// 放在用户卷 store 根下（节点本地），而不是外部卷内：快照是**节点私有加速层**，写进远端卷
// 会污染卷布局/额外远端读写；加密由 writeIndexSnapshot 内部完成，本路径只决定落点。
func DefaultIndexSnapshotPath(storageRoot, owner, name string) string {
	return filepath.Join(storageRoot, owner, "meta", "cache", "secret-index", name+".snap")
}
