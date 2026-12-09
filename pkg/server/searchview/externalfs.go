// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package searchview

import syncpkg "github.com/cocomhub/sproxy/pkg/sync"

// ExternalFS 取外部卷后端的 FS（本地卷/未就绪 ⇒ nil）。用于文件域访问文件所在卷。
func ExternalFS(set Set, ready bool, volName string) syncpkg.FS {
	if !ready || set == nil || volName == "" || set.HasLocalRoot(volName) {
		return nil
	}
	be := set.External(volName)
	if be == nil {
		return nil
	}
	return be.FS()
}
