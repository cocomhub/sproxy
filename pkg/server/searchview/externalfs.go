// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package searchview

import syncpkg "github.com/cocomhub/sproxy/pkg/sync"

// ExternalFS 按 owner 命名空间取外部卷后端的 FS（本地卷/未就绪 ⇒ nil）。
func ExternalFS(set Set, ready bool, owner, volName string) syncpkg.FS {
	if !ready || set == nil || volName == "" || set.HasLocalRootFor(owner, volName) {
		return nil
	}
	be := set.ExternalFor(owner, volName)
	if be == nil {
		return nil
	}
	return be.FS()
}
