// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package trash

import (
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
)

// TestEmptyHandler_RejectsVolumeAndAllConflict：volume 与 all=1 语义冲突（只清该卷 vs
// 清全部卷）必须 400 且不删除任何条目（旧实现只清该卷却回「全部卷回收站已清空」）。
func TestEmptyHandler_RejectsVolumeAndAllConflict(t *testing.T) {
	t.Parallel()
	f := newTrashFixture(t)
	flat := "user/dir/a.txt"
	f.putTrashEntry(t, flat+files.TrashDeletedSuffix())

	code, resp := f.empty(t, "?volume=vol-x&all=1")
	if code != http.StatusBadRequest {
		t.Fatalf("冲突参数必须 400，got %d resp=%+v", code, resp)
	}
	if resp.Success {
		t.Fatalf("冲突参数不得返回 success: %+v", resp)
	}
	got, err := f.root.Stat("trash/" + flat + files.TrashDeletedSuffix())
	if err != nil || got == nil {
		t.Fatalf("冲突参数不得删除回收站条目（stat err=%v）", err)
	}
}
