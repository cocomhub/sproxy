// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import (
	"bytes"
	"context"
	"io"
	"testing"
)

func TestRangeIntentContextRoundTrip(t *testing.T) {
	t.Parallel()
	want := RangeIntent{Offset: 10, Length: 20, PromoteCache: true, ExactRead: true}
	ctx := WithRangeIntent(context.Background(), want)
	got, ok := RangeIntentFrom(ctx)
	if !ok || got != want {
		t.Fatalf("RangeIntentFrom = (%+v,%v), want (%+v,true)", got, ok, want)
	}
	if _, ok := RangeIntentFrom(context.Background()); ok {
		t.Fatal("无 intent 的 ctx 必须返回 ok=false")
	}
	if ctx == nil {
		t.Fatal("WithRangeIntent 不得返回 nil ctx")
	}
}

// TestRangeSeeker_RangeIntentClipsToRequestedSpan 锁定请求级 Range 边界：
// 即使自适应窗口增长，也只向底层申请请求区间内字节（1MiB 请求 = 256K+512K+256K，
// 不因最后一窗增长到 1MiB 而多读 768KiB），读满请求区间即 EOF。
func TestRangeSeeker_RangeIntentClipsToRequestedSpan(t *testing.T) {
	t.Parallel()
	content := bytes.Repeat([]byte{0x44}, 2<<20)
	cfs, rel := newRangeSeekerEnv(t, content)
	ctx := WithRangeIntent(context.Background(), RangeIntent{Offset: 1 << 20, Length: 1 << 20, ExactRead: true})
	rs, err := NewRangeSeekerAdaptive(ctx, cfs, rel, int64(len(content)), 256<<10, 4<<20)
	if err != nil {
		t.Fatalf("NewRangeSeekerAdaptive: %v", err)
	}
	defer rs.Close()
	if _, serr := rs.Seek(1<<20, io.SeekStart); serr != nil {
		t.Fatalf("Seek: %v", serr)
	}
	got, rerr := io.ReadAll(rs)
	if rerr != nil {
		t.Fatalf("ReadAll: %v", rerr)
	}
	if !bytes.Equal(got, content[1<<20:]) {
		t.Fatalf("Range intent 读内容不符: len=%d", len(got))
	}
	wantSizes := []int64{256 << 10, 512 << 10, 256 << 10}
	if len(cfs.rangeSizes) != len(wantSizes) {
		t.Fatalf("窗口序列=%v，期望 %v", cfs.rangeSizes, wantSizes)
	}
	for i := range wantSizes {
		if cfs.rangeSizes[i] != wantSizes[i] {
			t.Fatalf("窗口 %d=%d，期望 %d（全序列 %v）", i, cfs.rangeSizes[i], wantSizes[i], cfs.rangeSizes)
		}
	}
}
