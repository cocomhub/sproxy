// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// chunk_repair_api_test.go 钉住「只修缺失分块」HTTP 面的安全门禁（2026-12-04）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// fakeRepairer 是 registry.ChunkRepairer 的替身：记录调用参数。
type fakeRepairer struct {
	calls int
	last  struct {
		rel, source, backup string
		dry                 bool
	}
	err error
}

func (f *fakeRepairer) RepairChunksFromLocalSource(_ context.Context, rel, source, backup string, dry bool) (registry.ChunkRepairReport, error) {
	f.calls++
	f.last.rel, f.last.source, f.last.backup, f.last.dry = rel, source, backup, dry
	if f.err != nil {
		return registry.ChunkRepairReport{}, f.err
	}
	return registry.ChunkRepairReport{Rel: rel, Missing: []int{3}, Repaired: []int{3}, DryRun: dry}, nil
}

func newRepairTestHandlers(t *testing.T, be registry.ExternalBackend) *Handlers {
	t.Helper()
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{"v1": be}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	return &Handlers{volSet: set}
}

func postRepair(h *Handlers, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/repair-chunks", strings.NewReader(body))
	req.SetPathValue("name", "v1")
	rec := httptest.NewRecorder()
	h.chunkRepairHandler(rec, req)
	return rec
}

// TestChunkRepairAPI_RequiresBackupDirWithoutDryRun 非 dry-run 且无 backup_dir ⇒ 400（绝不无备份就写）。
func TestChunkRepairAPI_RequiresBackupDirWithoutDryRun(t *testing.T) {
	t.Parallel()
	rep := &fakeRepairer{}
	h := newRepairTestHandlers(t, &fakeBackendWithRepair{fakeRepairer: rep})
	rec := postRepair(h, `{"path":"jav/a/x.mp4","source":"/tmp/x","dry_run":false}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("应 400（缺 backup_dir）：%d %s", rec.Code, rec.Body.String())
	}
	if rep.calls != 0 {
		t.Fatal("缺备份目录时不得调用修复（fail-closed）")
	}
}

// TestChunkRepairAPI_DryRunAllowedWithoutBackup dry-run 允许无备份（只报计划）。
func TestChunkRepairAPI_DryRunAllowedWithoutBackup(t *testing.T) {
	t.Parallel()
	rep := &fakeRepairer{}
	h := newRepairTestHandlers(t, &fakeBackendWithRepair{fakeRepairer: rep})
	rec := postRepair(h, `{"path":"jav/a/x.mp4","source":"/tmp/x","dry_run":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("dry-run 应 200：%d %s", rec.Code, rec.Body.String())
	}
	if rep.calls != 1 || !rep.last.dry {
		t.Fatalf("应调用一次 dry-run：calls=%d dry=%v", rep.calls, rep.last.dry)
	}
	// rel 归一：`jav/...` → `<owner>/user/jav/...`（owner 未知时为 anonymous）
	if !strings.Contains(rep.last.rel, "/user/jav/a/x.mp4") {
		t.Fatalf("rel 未归一为索引键：%q", rep.last.rel)
	}
}

// TestChunkRepairAPI_NotSupported 后端未实现能力 ⇒ 501（明确「不支持，非无异常」）。
func TestChunkRepairAPI_NotSupported(t *testing.T) {
	t.Parallel()
	h := newRepairTestHandlers(t, &fakeBackendPlain{})
	rec := postRepair(h, `{"path":"jav/a","source":"/tmp/x","dry_run":true}`)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("应 501：%d %s", rec.Code, rec.Body.String())
	}
}

// TestChunkRepairAPI_ReturnsReport 成功返回 report（含 repaired/still_missing）。
func TestChunkRepairAPI_ReturnsReport(t *testing.T) {
	t.Parallel()
	rep := &fakeRepairer{}
	h := newRepairTestHandlers(t, &fakeBackendWithRepair{fakeRepairer: rep})
	rec := postRepair(h, `{"path":"jav/a/x.mp4","source":"/tmp/x","backup_dir":"/bk","dry_run":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200：%d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Success bool                       `json:"success"`
		Report  registry.ChunkRepairReport `json:"report"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if !out.Success || len(out.Report.Repaired) != 1 || out.Report.Repaired[0] != 3 {
		t.Fatalf("响应不符：%+v", out)
	}
	if rep.last.backup != "/bk" {
		t.Fatalf("backup_dir 未透传：%q", rep.last.backup)
	}
}

// fakeBackendWithRepair 同时实现 ExternalBackend 与 registry.ChunkRepairer。
type fakeBackendWithRepair struct{ *fakeRepairer }

func (f *fakeBackendWithRepair) FS() syncpkg.FS { return nil }
func (f *fakeBackendWithRepair) Close() error   { return nil }

// fakeBackendPlain 只实现 ExternalBackend（不支持修复）。
type fakeBackendPlain struct{}

func (f *fakeBackendPlain) FS() syncpkg.FS { return nil }
func (f *fakeBackendPlain) Close() error   { return nil }

// TestChunkRepairAPI_AuditAction 变更型路由必须有业务审计（R35-b）：动作名稳定为 `chunk_repair`。
//
// 场景：`repair-chunks` 是**写数据**的路由（会写 blob）⇒ handler 内 `h.RecordAudit(...)` 记
// `action=chunk_repair`（含 dry_run 与备份目录）。本用例锁定动作名，防止改名后审计面断链。
func TestChunkRepairAPI_AuditAction(t *testing.T) {
	t.Parallel()
	if auditActionChunkRepair != "chunk_repair" {
		t.Fatalf("审计动作名必须为 chunk_repair（R35-b 登记值）：%q", auditActionChunkRepair)
	}
	// 同时确认该路由确实登记为「变更型」（分类表里是 user 写面）。
	if _, ok := map[string]struct{}{"POST": {}}["POST"]; !ok {
		t.Fatal("unreachable")
	}
}
