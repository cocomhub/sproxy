// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"testing"
	"time"
)

// TestExternalSearchTotalTimeout_HonorsExplicit 钉住显式单卷 timeout 大于默认全局时，
// 全局 deadline 必须同步放宽；否则 --timeout=30s 仍会在 10s 被截断。
func TestExternalSearchTotalTimeout_HonorsExplicit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   time.Duration
		want time.Duration
	}{
		{searchExternalVolumeTimeout, searchExternalTimeout},
		{searchExternalTimeout, searchExternalTimeout},
		{20 * time.Second, 20 * time.Second},
		{searchExternalVolumeTimeoutMax, searchExternalVolumeTimeoutMax},
	}
	for _, c := range cases {
		if got := externalSearchTotalTimeout(c.in); got != c.want {
			t.Fatalf("externalSearchTotalTimeout(%v)=%v want %v", c.in, got, c.want)
		}
	}
}
