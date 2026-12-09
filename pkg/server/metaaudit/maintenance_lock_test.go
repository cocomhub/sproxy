// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// blockingGC 隔离「GC 在跑」的状态（RunGC 等 release）。
type blockingGC struct {
	started chan struct{}
	release chan struct{}
}

func (f *blockingGC) Close() error   { return nil }
func (f *blockingGC) Type() string   { return "fake" }
func (f *blockingGC) FS() syncpkg.FS { return nil }
func (f *blockingGC) RunGC(ctx context.Context) (int, error) {
	close(f.started)
	select {
	case <-f.release:
		return 0, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// TestMaintenanceLock_BlocksOtherJobOnSameVolume 锁定卷级互斥：
// 一个维护作业（GC）在跑时，另一个（回收）必须 **409** 且不启动——否则并发全卷扫描会
// 互相污染判定（一边删块、一边算「哪些块无引用」）。
func TestMaintenanceLock_BlocksOtherJobOnSameVolume(t *testing.T) {
	t.Parallel()
	gc := &blockingGC{started: make(chan struct{}), release: make(chan struct{})}
	reclaimer := &fakeOrphanReclaimer{report: registry.OrphanReclaimReport{Candidates: 1}}
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{
		"v1": multiBackend{gc: gc, orphan: reclaimer},
	}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	s := New(Deps{VolSet: func() *registry.Set { return set }})

	// 启动 GC（异步，RunGC 阻塞在 started 之后）。
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/gc", strings.NewReader("{}"))
	req.SetPathValue("name", "v1")
	rec := httptest.NewRecorder()
	s.GCHandler(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("GC 首触应 202，实得 %d: %s", rec.Code, rec.Body.String())
	}
	testutil.WaitFor(t, testutil.ScaleTimeout(5*time.Second), func() bool {
		select {
		case <-gc.started:
			return true
		default:
			return false
		}
	}, "GC 应已开始执行")

	// 同卷另一个维护作业 ⇒ 409（且不调用后端）。
	req2 := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/reclaim-orphans", strings.NewReader(""))
	req2.SetPathValue("name", "v1")
	rec2 := httptest.NewRecorder()
	s.OrphanReclaimHandler(rec2, req2)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("同卷并发维护应 409，实得 %d: %s", rec2.Code, rec2.Body.String())
	}
	if dry, _ := reclaimer.snapshot(); dry {
		t.Fatal("被拒的请求不得调用后端")
	}

	// 释放 GC ⇒ 之后回收应可用（互斥已释放）。
	close(gc.release)
	testutil.WaitFor(t, testutil.ScaleTimeout(5*time.Second), func() bool {
		req3 := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/reclaim-orphans", strings.NewReader(""))
		req3.SetPathValue("name", "v1")
		rec3 := httptest.NewRecorder()
		s.OrphanReclaimHandler(rec3, req3)
		return rec3.Code == http.StatusAccepted || rec3.Code == http.StatusOK
	}, "GC 完成后回收应可启动（互斥必须释放）")
}

// multiBackend 是同时实现 GC 与孤儿回收的替身。
type multiBackend struct {
	gc     *blockingGC
	orphan *fakeOrphanReclaimer
}

func (b multiBackend) Close() error   { return nil }
func (b multiBackend) Type() string   { return "fake" }
func (b multiBackend) FS() syncpkg.FS { return nil }
func (b multiBackend) RunGC(ctx context.Context) (int, error) {
	return b.gc.RunGC(ctx)
}
func (b multiBackend) ReclaimOrphanChunks(ctx context.Context, dir string, dry bool) (registry.OrphanReclaimReport, error) {
	return b.orphan.ReclaimOrphanChunks(ctx, dir, dry)
}
