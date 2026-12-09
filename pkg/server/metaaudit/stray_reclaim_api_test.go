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
	testutil "github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// fakeStrayReclaimer 是 registry.StrayMetaReclaimer 的替身（ExternalBackend 最小实现）。
type fakeStrayReclaimer struct {
	dryRun    bool
	backupDir string
	report    registry.StrayReclaimReport
}

func (f *fakeStrayReclaimer) Close() error   { return nil }
func (f *fakeStrayReclaimer) Type() string   { return "fake" }
func (f *fakeStrayReclaimer) FS() syncpkg.FS { return nil }
func (f *fakeStrayReclaimer) ReclaimStrayMetas(_ context.Context, backupDir string, dryRun bool) (registry.StrayReclaimReport, error) {
	f.dryRun, f.backupDir = dryRun, backupDir
	return f.report, nil
}

// newStraySvc 造一个挂了 fake 后端的审计服务（含审计记录回调）。
func newStraySvc(t *testing.T, be *fakeStrayReclaimer, audited *[]string) *Service {
	t.Helper()
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{"v1": be}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	return New(Deps{
		VolSet: func() *registry.Set { return set },
		RecordAudit: func(_ context.Context, action, object, detail string) {
			if audited != nil {
				*audited = append(*audited, action+" "+object+" "+detail)
			}
		},
	})
}

func postStray(s *Service, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/reclaim-stray", strings.NewReader(body))
	req.SetPathValue("name", "v1")
	rec := httptest.NewRecorder()
	s.StrayReclaimHandler(rec, req)
	return rec
}

// TestStrayReclaimAPI_DefaultDryRun 默认 dry-run（不带 body 也不删东西），并留业务审计。
func TestStrayReclaimAPI_DefaultDryRun(t *testing.T) {
	t.Parallel()
	be := &fakeStrayReclaimer{report: registry.StrayReclaimReport{Candidates: 2}}
	var audited []string
	s := newStraySvc(t, be, &audited)
	rec := postStray(s, "")
	if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
		t.Fatalf("首触应为 202（running）或 200（已完成），实得 %d: %s", rec.Code, rec.Body.String())
	}
	// 异步：后台任务完成后审计才出现 ⇒ 轮询到审计再断言。
	testutil.WaitFor(t, testutil.ScaleTimeout(10*time.Second), func() bool {
		for _, a := range audited {
			if strings.Contains(a, "volume_reclaim_stray") {
				return true
			}
		}
		return false
	}, "后台任务完成后必须留业务审计（action=volume_reclaim_stray）")
	if !be.dryRun || be.backupDir != "" {
		t.Fatalf("默认必须 dry-run 且不带备份目录（dry=%v backup=%q）", be.dryRun, be.backupDir)
	}
}

// TestStrayReclaimAPI_WriteRequiresBackupDir 写模式无备份目录 ⇒ 400 且**不调用**后端。
func TestStrayReclaimAPI_WriteRequiresBackupDir(t *testing.T) {
	t.Parallel()
	be := &fakeStrayReclaimer{}
	s := newStraySvc(t, be, nil)
	rec := postStray(s, `{"dry_run":false}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("应 400，实得 %d: %s", rec.Code, rec.Body.String())
	}
	if be.backupDir != "" {
		t.Fatalf("无备份目录时不得调用后端（backup=%q）", be.backupDir)
	}
}

// TestStrayReclaimAPI_NotSupported 后端不支持 ⇒ 501（不是 500，也不是静默成功）。
func TestStrayReclaimAPI_NotSupported(t *testing.T) {
	t.Parallel()
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{"v1": plainBackend{}}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	s := New(Deps{VolSet: func() *registry.Set { return set }})
	rec := postStray(s, "")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("应 501，实得 %d: %s", rec.Code, rec.Body.String())
	}
}

// plainBackend 是没有回收能力的后端（ExternalBackend 最小实现）。
type plainBackend struct{}

func (plainBackend) Close() error   { return nil }
func (plainBackend) Type() string   { return "plain" }
func (plainBackend) FS() syncpkg.FS { return nil }

// fakeOrphanReclaimer 是 registry.OrphanChunkReclaimer 的替身。
type fakeOrphanReclaimer struct {
	dryRun    bool
	backupDir string
	report    registry.OrphanReclaimReport
}

func (f *fakeOrphanReclaimer) Close() error   { return nil }
func (f *fakeOrphanReclaimer) Type() string   { return "fake" }
func (f *fakeOrphanReclaimer) FS() syncpkg.FS { return nil }
func (f *fakeOrphanReclaimer) ReclaimOrphanChunks(_ context.Context, backupDir string, dryRun bool) (registry.OrphanReclaimReport, error) {
	f.dryRun, f.backupDir = dryRun, backupDir
	return f.report, nil
}

// TestOrphanReclaimAPI_DefaultDryRunAndAudit 默认 dry-run（不删）+ 留业务审计
// （R35-b 要求变更型路由的动作必须有场景用例）。
func TestOrphanReclaimAPI_DefaultDryRunAndAudit(t *testing.T) {
	t.Parallel()
	be := &fakeOrphanReclaimer{report: registry.OrphanReclaimReport{Candidates: 3}}
	var audited []string
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{"v1": be}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	s := New(Deps{
		VolSet: func() *registry.Set { return set },
		RecordAudit: func(_ context.Context, action, object, detail string) {
			audited = append(audited, action+" "+object+" "+detail)
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/reclaim-orphans", strings.NewReader(""))
	req.SetPathValue("name", "v1")
	rec := httptest.NewRecorder()
	s.OrphanReclaimHandler(rec, req)
	if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
		t.Fatalf("首触应为 202 或 200，实得 %d: %s", rec.Code, rec.Body.String())
	}
	// 后台任务完成后再断言（异步）：默认必须 dry-run、不带目录，并留业务审计。
	testutil.WaitFor(t, testutil.ScaleTimeout(10*time.Second), func() bool {
		for _, a := range audited {
			if strings.Contains(a, "volume_reclaim_orphans") {
				return true
			}
		}
		return false
	}, "后台任务完成后必须留业务审计（action=volume_reclaim_orphans）")
	if !be.dryRun || be.backupDir != "" {
		t.Fatalf("默认必须 dry-run 且不带目录（dry=%v backup=%q）", be.dryRun, be.backupDir)
	}
}

// TestOrphanReclaimAPI_WriteRequiresBackupDir 写模式无目录 ⇒ 400 且不调用后端。
func TestOrphanReclaimAPI_WriteRequiresBackupDir(t *testing.T) {
	t.Parallel()
	be := &fakeOrphanReclaimer{}
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{"v1": be}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	s := New(Deps{VolSet: func() *registry.Set { return set }})
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/reclaim-orphans",
		strings.NewReader(`{"dry_run":false}`))
	req.SetPathValue("name", "v1")
	rec := httptest.NewRecorder()
	s.OrphanReclaimHandler(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("应 400，实得 %d", rec.Code)
	}
	if be.backupDir != "" {
		t.Fatalf("无目录时不得调用后端（backup=%q）", be.backupDir)
	}
}

// fakeGCBackend 是 registry.GarbageCollector 的替身（可阻塞，用于验证"请求不被 GC 拖住"）。
type fakeGCBackend struct {
	deleted int
	block   chan struct{} // 非 nil ⇒ RunGC 等它关闭后才返回
}

func (f *fakeGCBackend) Close() error   { return nil }
func (f *fakeGCBackend) Type() string   { return "fake" }
func (f *fakeGCBackend) FS() syncpkg.FS { return nil }
func (f *fakeGCBackend) RunGC(ctx context.Context) (int, error) {
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	return f.deleted, nil
}

// TestGCHandler_AsyncTriggerThenDone 锁定卷 GC 的**异步语义**：首触 202 running，
// 后台跑完后再次查询 ⇒ 200 done + deleted（真机 1091 容器一次 5 分钟，同步会撞客户端超时）。
func TestGCHandler_AsyncTriggerThenDone(t *testing.T) {
	t.Parallel()
	be := &fakeGCBackend{deleted: 7, block: make(chan struct{})}
	var audited []string
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{"v1": be}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	s := New(Deps{
		VolSet: func() *registry.Set { return set },
		RecordAudit: func(_ context.Context, action, object, detail string) {
			audited = append(audited, action+" "+object+" "+detail)
		},
	})
	// 首次触发：可能已 running（202）或（极快完成时）直接 done（200）。
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/gc", strings.NewReader("{}"))
	req.SetPathValue("name", "v1")
	rec := httptest.NewRecorder()
	s.GCHandler(rec, req)
	// GC 尚未完成（block 未放行）⇒ 请求必须**立即**返回 202（绝不能等 GC 跑完）。
	if rec.Code != http.StatusAccepted {
		t.Fatalf("GC 未完成时首触必须 202（不阻塞请求），实得 %d: %s", rec.Code, rec.Body.String())
	}
	close(be.block) // 放行 GC
	// 等待后台完成：条件轮询（R14 睡眠棘轮要求，不用固定 time.Sleep）。
	var body string
	testutil.WaitFor(t, testutil.ScaleTimeout(10*time.Second), func() bool {
		req2 := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/gc", strings.NewReader("{}"))
		req2.SetPathValue("name", "v1")
		rec2 := httptest.NewRecorder()
		s.GCHandler(rec2, req2)
		body = rec2.Body.String()
		return rec2.Code == http.StatusOK || rec2.Code >= http.StatusInternalServerError
	}, "GC 后台任务应在超时内完成")
	if !strings.Contains(body, `"deleted":7`) {
		t.Fatalf("完成后响应应含删除条数，实得: %s", body)
	}
	if len(audited) != 1 || !strings.Contains(audited[0], "volume_gc") {
		t.Fatalf("必须留业务审计（action=volume_gc），实得 %v", audited)
	}
}
