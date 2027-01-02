// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package verify

import (
	"context"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestVerifyPass_VolumeFilterSkipsMissingFromOtherVolume 显式 volume 过滤时，台账中属于
// 其它卷的条目（即使当前文件不可定位）不得算进目标卷的 total/missing（旧实现只在 Locate
// 命中后比对卷名，未命中会误计为目标卷缺失）。
func TestVerifyPass_VolumeFilterSkipsMissingFromOtherVolume(t *testing.T) {
	t.Parallel()
	f := newTenantFixture(t, "alice", nil)
	f.cs.SetInVolume("vol-a", "user/missing.txt", "deadbeef")
	d := f.deps()
	d.Locate = func(string, string) (volume.Resolution, bool) { return volume.Resolution{}, false }

	rep := New(d).VerifyOnce(context.Background(), "vol-b", "alice")
	if rep.Total != 0 || len(rep.Missing) != 0 {
		t.Fatalf("vol-b 巡检不应计入 vol-a 的缺失条目: rep=%+v", rep)
	}
}
