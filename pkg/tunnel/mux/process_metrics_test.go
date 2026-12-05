// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mux_test

import (
	"context"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/tunnel/mux"
	"github.com/cocomhub/sproxy/pkg/tunnel/xfer/xfertest"
)

// TestProcessStreamRejections_AcceptChFull 锁定进程级拒流计数会被 acceptCh 满的
// 拒绝路径累加（/metrics 用它覆盖不在 RouteTable 里的 xfer listener mux）。
func TestProcessStreamRejections_AcceptChFull(t *testing.T) {
	t.Parallel()

	a, b := xfertest.Pipe()
	// acceptCh 只有 1 个槽且本测试不 Accept：第二条 Open 必然走拒绝分支。
	lm := mux.NewWithOpts(b, mux.RoleListener, mux.WithAcceptChSize(1))
	dm := mux.New(a, mux.RoleDialer)
	defer lm.Close()
	defer dm.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	total0, accCh0, maxStr0 := mux.ProcessStreamRejections()

	s1, err := dm.Open(ctx)
	if err != nil {
		t.Fatalf("First Open: %v", err)
	}
	defer s1.Close() // 不 Accept ⇒ 占满 acceptCh
	s2, err := dm.Open(ctx)
	if err != nil {
		t.Fatalf("Second Open: %v", err)
	}
	defer s2.Close()

	if !testutil.WaitForBool(testutil.ScaleTimeout(2*time.Second), func() bool {
		return lm.Metrics().StreamsRejectedAccCh.Load() >= 1
	}) {
		t.Fatal("acceptCh 满的拒绝未发生（单 mux 计数未累加）")
	}

	total1, accCh1, maxStr1 := mux.ProcessStreamRejections()
	if accCh1-accCh0 < 1 {
		t.Fatalf("acceptCh 满计数未累加：before=%d after=%d", accCh0, accCh1)
	}
	if total1-total0 < 1 {
		t.Fatalf("总拒绝计数未累加：before=%d after=%d", total0, total1)
	}
	if maxStr1 < maxStr0 {
		t.Fatalf("maxStreams 计数不应回退：before=%d after=%d", maxStr0, maxStr1)
	}
}
