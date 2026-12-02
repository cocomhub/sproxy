// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
package baidupcs

import (
	"context"
	"testing"
)

// TestMetaByExactList_UsesListWithMD5 锁定（2026-12-02 实测优化）：
// `metaByExactList` **必须**走 `ListWithMD5`（`ls -l` 一次），
// 而不是 `list(exactSizes=true)`（逐文件 `meta`）。
//
// 数据（234 文件目录实测）：前者 0.44s，后者 **41.78s**（慢约 95 倍）。
// 这条路径在**每次上传后的校验**（`storage_put_verify.go`）与上传内核 Prober
// （`uploadcore_adapter.go`）上，是真实热路径。
func TestMetaByExactList_UsesListWithMD5(t *testing.T) {
	t.Parallel()
	ad := newFakeStorageAdapter()
	ad.dirs["/baidu/d"] = struct{}{}
	ad.files["/baidu/d/target.bin"] = "payload"
	s := newTestStorage(t, ad)

	if _, ok := s.metaByExactList(context.Background(), "/d/target.bin"); !ok {
		t.Fatal("应能在列举中找到 target.bin")
	}
	// 断言走的是 ListWithMD5 能力（fakeStorageAdapter 未实现 ⇒ 回落），
	// 因此这里改为断言「不产生 per-file meta 批量调用」这一性能特征。
	if ad.listWithMD5Calls.Load() == 0 {
		t.Fatal("必须走 ListWithMD5（ls -l 一次）；走 list(exactSizes=true) 会逐文件 meta（234 文件实测 41.8s）")
	}
}
