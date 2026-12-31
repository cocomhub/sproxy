// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chunkrepair

import (
	"net/http"
	"testing"
)

// TestChunkRepairAPI_RejectsTraversalPath path 必须归一为合法卷内 rel：
// 含 `..` 段的路径 ⇒ 400 且不得调用修复后端（防止跨 owner/越桶索引键）。
func TestChunkRepairAPI_RejectsTraversalPath(t *testing.T) {
	t.Parallel()
	cases := []string{
		`{"path":"../bob/user/x.mp4","source":"/tmp/x","dry_run":true}`,
		`{"path":"user/../../bob/user/x.mp4","source":"/tmp/x","dry_run":true}`,
		`{"path":"jav/a/../b.mp4","source":"/tmp/x","dry_run":true}`,
	}
	for _, body := range cases {
		rep := &fakeRepairer{}
		h := newRepairTestHandlers(t, &fakeBackendWithRepair{fakeRepairer: rep})
		rec := postRepair(h, body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("路径遍历必须 400：body=%s status=%d resp=%s", body, rec.Code, rec.Body.String())
		}
		if rep.calls != 0 {
			t.Fatalf("路径非法不得调用修复后端：body=%s calls=%d", body, rep.calls)
		}
	}
}
