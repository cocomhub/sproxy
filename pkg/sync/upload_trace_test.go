// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestUploadTrace_DefaultMD5FirstPassConverged(t *testing.T) {
	t.Parallel()
	start := time.Unix(100, 0)
	tr := NewUploadTrace("simple", start)
	tr.SetBytes(1024)
	tr.RecordPhase(PhaseIngest, start, start.Add(100*time.Millisecond), 1024)
	tr.RecordPhase(PhaseWrite, start.Add(100*time.Millisecond), start.Add(1100*time.Millisecond), 1024)
	snap := tr.Snapshot(start.Add(1100 * time.Millisecond))
	if snap.Version != 1 || snap.Mode != "simple" || snap.Status != "completed" {
		t.Fatalf("元信息不符: %+v", snap)
	}
	if snap.TotalMS != 1100 || snap.Bytes != 1024 || snap.BwBps <= 0 {
		t.Fatalf("总计不符: total=%d bytes=%d bw=%d", snap.TotalMS, snap.Bytes, snap.BwBps)
	}
	if len(snap.Phases) != 2 || snap.Phases[0].Name != "ingest" || snap.Phases[0].DurMS != 100 || snap.Phases[1].Name != "write" || snap.Phases[1].DurMS != 1000 {
		t.Fatalf("阶段耗时不符: %+v", snap.Phases)
	}
	if snap.MD5.Status != "converged" || snap.MD5.TotalFiles != 1 || snap.MD5.ConvergedFiles != 1 || !snap.MD5.FirstPassConverged {
		t.Fatalf("默认 MD5 应体现首次即收敛: %+v", snap.MD5)
	}
}

func TestUploadTrace_MD5PendingThenCounts(t *testing.T) {
	t.Parallel()
	start := time.Unix(200, 0)
	tr := NewUploadTrace("chunked", start)
	tr.SetBytes(4096)
	tr.SetMD5(UploadMD5Summary{
		Status: "pending", TotalFiles: 1, ConvergedFiles: 0, FirstPassConverged: false,
		TotalBlobs: 3, ConvergedBlobs: 1, PendingBlobs: 2,
	})
	snap := tr.Snapshot(start.Add(2 * time.Second))
	if snap.MD5.Status != "pending" || snap.MD5.ConvergedFiles != 0 || snap.MD5.FirstPassConverged || snap.MD5.TotalBlobs != 3 || snap.MD5.ConvergedBlobs != 1 || snap.MD5.PendingBlobs != 2 {
		t.Fatalf("pending 统计不符: %+v", snap.MD5)
	}
}

func TestUploadTrace_ConcurrentPhaseMergeAndSort(t *testing.T) {
	t.Parallel()
	start := time.Unix(300, 0)
	tr := NewUploadTrace("chunked", start)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := start.Add(time.Duration(i) * 10 * time.Millisecond)
			e := s.Add(50 * time.Millisecond)
			tr.RecordPhase(PhaseEncrypt, s, e, int64((i+1)*100))
			tr.RecordPhase(PhaseRemote, start.Add(100*time.Millisecond), start.Add(400*time.Millisecond), 4096)
		}(i)
	}
	wg.Wait()
	snap := tr.Snapshot(start.Add(500 * time.Millisecond))
	by := map[string]UploadPhaseTiming{}
	for _, p := range snap.Phases {
		by[p.Name] = p
	}
	enc := by["encrypt"]
	if enc.StartMS != 0 || enc.DurMS != 120 { // 0..70+50=120
		t.Fatalf("并发阶段应取最早开始/最晚结束: %+v", enc)
	}
	if enc.Bytes != 800 {
		t.Fatalf("并发阶段 bytes 应取最大值(累计进度)，实际 %d", enc.Bytes)
	}
	if len(snap.Phases) != 2 || snap.Phases[0].Name != "encrypt" || snap.Phases[1].Name != "remote_upload" {
		t.Fatalf("阶段应按开始时间排序: %+v", snap.Phases)
	}
}

func TestUploadTrace_ContextEnsureAndNested(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if tr, ok := UploadTraceFrom(ctx); ok || tr != nil {
		t.Fatal("空 ctx 不应有 trace")
	}
	// 未注入时 Record/Set 为 no-op（不 panic）。
	RecordUploadPhase(ctx, PhaseWrite, time.Now(), time.Now(), 1)
	SetUploadMD5(ctx, UploadMD5Summary{Status: "pending"})
	ctx1, tr1 := EnsureUploadTrace(ctx, "simple")
	if tr1 == nil {
		t.Fatal("Ensure 应创建 trace")
	}
	ctx2, tr2 := EnsureUploadTrace(ctx1, "chunked")
	if tr2 != tr1 {
		t.Fatal("已存在 trace 时 Ensure 不得覆盖")
	}
	if got, ok := UploadTraceFrom(ctx2); !ok || got != tr1 {
		t.Fatal("上下文应保留同一 trace")
	}
	// nil ctx 的 Ensure 也应可安全创建。
	var nilCtx context.Context
	ctxN, trN := EnsureUploadTrace(nilCtx, "simple")
	if trN == nil || ctxN == nil {
		t.Fatal("nil ctx 应创建可用 trace/ctx")
	}
}
