// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

import "testing"

func TestVolumeNodeID_StableWithinProcess(t *testing.T) {
	t.Parallel()
	a, b := volumeNodeID(), volumeNodeID()
	if a == "" || a != b {
		t.Fatalf("节点身份应非空且进程内稳定: %q vs %q", a, b)
	}
}
