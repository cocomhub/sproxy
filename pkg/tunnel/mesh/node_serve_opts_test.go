// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mesh

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestNewRunNodeServeOptions_MaxStreams 锁定 mesh node 的 --max-streams 同时作用于
// 中继与直连两路 ServeOptions（两条 mux 各自有并发流上限）。
func TestNewRunNodeServeOptions_MaxStreams(t *testing.T) {
	t.Parallel()
	relayOpts, directOpts := newRunNodeServeOptions(NodeConfig{MaxStreams: 12}, &TempRegistration{}, testutil.DiscardLogger())
	if len(relayOpts) != 1 || relayOpts[0].MaxConcurrentStreams != 12 {
		t.Fatalf("relayOpts MaxConcurrentStreams want 12, got %+v", relayOpts)
	}
	if len(directOpts) != 1 || directOpts[0].MaxConcurrentStreams != 12 {
		t.Fatalf("directOpts MaxConcurrentStreams want 12, got %+v", directOpts)
	}
	// 0 = 交回 relay.Serve 默认 256（不在装配层硬编码第二份默认值）
	relayOpts0, directOpts0 := newRunNodeServeOptions(NodeConfig{}, &TempRegistration{}, testutil.DiscardLogger())
	if relayOpts0[0].MaxConcurrentStreams != 0 || directOpts0[0].MaxConcurrentStreams != 0 {
		t.Fatalf("0 应透传（由 Serve 默认 256），got relay=%d direct=%d",
			relayOpts0[0].MaxConcurrentStreams, directOpts0[0].MaxConcurrentStreams)
	}
}
