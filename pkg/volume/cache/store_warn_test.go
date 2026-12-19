// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestWarnDue(t *testing.T) {
	t.Parallel()
	var last atomic.Int64
	base := time.Now().UnixNano()
	if !warnDue(&last, base) {
		t.Fatal("first warning must be allowed")
	}
	if warnDue(&last, base+int64(time.Minute)) {
		t.Fatal("warning within throttle window must be suppressed")
	}
	if !warnDue(&last, base+int64(time.Minute)+1) {
		t.Fatal("warning after throttle window must be allowed")
	}
}
