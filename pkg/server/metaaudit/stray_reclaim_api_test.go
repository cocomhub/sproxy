// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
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
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200，实得 %d: %s", rec.Code, rec.Body.String())
	}
	if !be.dryRun || be.backupDir != "" {
		t.Fatalf("默认必须 dry-run 且不带备份目录（dry=%v backup=%q）", be.dryRun, be.backupDir)
	}
	if len(audited) != 1 || !strings.Contains(audited[0], "volume_reclaim_stray") {
		t.Fatalf("必须留业务审计（action=volume_reclaim_stray），实得 %v", audited)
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
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200，实得 %d: %s", rec.Code, rec.Body.String())
	}
	if !be.dryRun || be.backupDir != "" {
		t.Fatalf("默认必须 dry-run 且不带目录（dry=%v backup=%q）", be.dryRun, be.backupDir)
	}
	if len(audited) != 1 || !strings.Contains(audited[0], "volume_reclaim_orphans") {
		t.Fatalf("必须留业务审计（action=volume_reclaim_orphans），实得 %v", audited)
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

// fakeGCBackend 是 registry.GarbageCollector 的替身。
type fakeGCBackend struct{ deleted int }

func (f *fakeGCBackend) Close() error                       { return nil }
func (f *fakeGCBackend) Type() string                       { return "fake" }
func (f *fakeGCBackend) FS() syncpkg.FS                     { return nil }
func (f *fakeGCBackend) RunGC(context.Context) (int, error) { return f.deleted, nil }

// TestGCHandler_RunsAndAudits 锁定卷 GC 端点：显式触发 + 留业务审计（R35-b 动作场景证据）。
func TestGCHandler_RunsAndAudits(t *testing.T) {
	t.Parallel()
	be := &fakeGCBackend{deleted: 7}
	var audited []string
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{"v1": be}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	s := New(Deps{
		VolSet: func() *registry.Set { return set },
		RecordAudit: func(_ context.Context, action, object, detail string) {
			audited = append(audited, action+" "+object+" "+detail)
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/gc", strings.NewReader("{}"))
	req.SetPathValue("name", "v1")
	rec := httptest.NewRecorder()
	s.GCHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200，实得 %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"deleted":7`) {
		t.Fatalf("响应应含删除条数，实得: %s", rec.Body.String())
	}
	if len(audited) != 1 || !strings.Contains(audited[0], "volume_gc") {
		t.Fatalf("必须留业务审计（action=volume_gc），实得 %v", audited)
	}
}
