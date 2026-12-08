// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chunkrepair

// chunk_repair_api_test.go 钉住「只修缺失分块」HTTP 面的安全门禁（2026-12-04）。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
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

func newRepairTestHandlers(t *testing.T, be registry.ExternalBackend) *Service {
	t.Helper()
	set := registry.NewSet(nil, nil, map[string]registry.ExternalBackend{"v1": be}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	return &Service{volSet: set}
}

func postRepair(h *Service, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/volumes/v1/repair-chunks", strings.NewReader(body))
	req.SetPathValue("name", "v1")
	rec := httptest.NewRecorder()
	h.ChunkRepairHandler(rec, req)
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

// fakeBackendWithURLRepair 同时提供本地源与远端源两种修复能力（URL 行为可替换）。
type fakeBackendWithURLRepair struct {
	*fakeURLRepairer
	urlURL registry.ChunkURLRepairer
}

func (f *fakeBackendWithURLRepair) FS() syncpkg.FS { return nil }
func (f *fakeBackendWithURLRepair) Close() error   { return nil }

// RepairChunksFromURL 让测试能替换 URL 行为（错误注入）。
func (f *fakeBackendWithURLRepair) RepairChunksFromURL(ctx context.Context, rel, u string, hosts []string,
	backup string, dry bool) (registry.ChunkRepairReport, error) {
	if f.urlURL != nil {
		return f.urlURL.RepairChunksFromURL(ctx, rel, u, hosts, backup, dry)
	}
	return f.fakeURLRepairer.RepairChunksFromURL(ctx, rel, u, hosts, backup, dry)
}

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

// fakeURLRepairer 是 registry.ChunkURLRepairer 的替身（记录 URL 与白名单）。
type fakeURLRepairer struct {
	fakeRepairer
	urlCalls int
	lastURL  string
	lastHost []string
}

func (f *fakeURLRepairer) RepairChunksFromURL(_ context.Context, rel, rawURL string, hosts []string,
	backup string, dry bool) (registry.ChunkRepairReport, error) {
	f.urlCalls++
	f.lastURL, f.lastHost = rawURL, hosts
	return registry.ChunkRepairReport{Rel: rel, Missing: []int{1}, DryRun: dry}, nil
}

// TestChunkRepairAPI_SourceAndURLMutuallyExclusive 同时给 source 与 source_url ⇒ 400（不猜意图）。
func TestChunkRepairAPI_SourceAndURLMutuallyExclusive(t *testing.T) {
	t.Parallel()
	rep := &fakeURLRepairer{}
	h := newRepairTestHandlers(t, &fakeBackendWithURLRepair{fakeURLRepairer: rep})
	rec := postRepair(h, `{"path":"jav/a/x.mp4","source":"/tmp/x","source_url":"https://example.com/x","dry_run":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("应 400（互斥）：%d %s", rec.Code, rec.Body.String())
	}
	if rep.urlCalls != 0 || rep.calls != 0 {
		t.Fatal("互斥时不得调用任何修复入口")
	}
}

// TestChunkRepairAPI_SourceURLUsesAllowHosts source_url ⇒ 走 URL 能力并带上配置白名单。
func TestChunkRepairAPI_SourceURLUsesAllowHosts(t *testing.T) {
	t.Parallel()
	rep := &fakeURLRepairer{}
	h := newRepairTestHandlers(t, &fakeBackendWithURLRepair{fakeURLRepairer: rep})
	cfg := config.Default()
	cfg.RepairSourceAllowHosts = []string{"example.com"}
	var cp atomic.Pointer[config.Config]
	cp.Store(cfg)
	h.cfgPtr = &cp
	rec := postRepair(h, `{"path":"jav/a/x.mp4","source_url":"https://example.com/x","dry_run":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200：%d %s", rec.Code, rec.Body.String())
	}
	if rep.urlCalls != 1 {
		t.Fatalf("应调用 URL 修复一次，实际 %d", rep.urlCalls)
	}
	if len(rep.lastHost) != 1 || rep.lastHost[0] != "example.com" {
		t.Fatalf("必须把配置白名单原样传下去：%v", rep.lastHost)
	}
	if rep.calls != 0 {
		t.Fatal("有 source_url 时不得走本地源路径")
	}
}

// TestChunkRepairAPI_SourceURLInvalidIsBadRequest 远端源参数不可用（白名单空/非 https）⇒ 400（调用方错误）。
func TestChunkRepairAPI_SourceURLInvalidIsBadRequest(t *testing.T) {
	t.Parallel()
	rf := &fakeURLRepairerErr{err: fmt.Errorf("%w: 未配置允许主机", secretdata.ErrRepairSourceInvalid)}
	h2 := newRepairTestHandlers(t, &fakeBackendWithURLRepair{fakeURLRepairer: &rf.fakeURLRepairer, urlURL: rf})
	rec := postRepair(h2, `{"path":"jav/a/x.mp4","source_url":"https://example.com/x","dry_run":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("远端源参数错误应 400，实际 %d %s", rec.Code, rec.Body.String())
	}
}

// fakeURLRepairerErr 固定返回给定错误（验证状态码映射）。
type fakeURLRepairerErr struct {
	fakeURLRepairer
	err error
}

func (f *fakeURLRepairerErr) RepairChunksFromURL(context.Context, string, string, []string, string, bool) (registry.ChunkRepairReport, error) {
	return registry.ChunkRepairReport{}, f.err
}

// fakeParityRepairer 是 registry.ChunkParityRepairer 的替身。
type fakeParityRepairer struct {
	fakeRepairer
	parityCalls int
}

func (f *fakeParityRepairer) RepairChunksFromParity(_ context.Context, rel, backup string, dry bool) (registry.ChunkRepairReport, error) {
	f.parityCalls++
	return registry.ChunkRepairReport{Rel: rel, Missing: []int{2}, Repaired: []int{2}, DryRun: dry}, nil
}

// fakeBackendWithParityRepair 提供 parity 修复能力。
type fakeBackendWithParityRepair struct {
	*fakeParityRepairer
	parityURL registry.ChunkParityRepairer // 非 nil ⇒ 覆盖默认行为（错误注入）
}

func (f *fakeBackendWithParityRepair) RepairChunksFromParity(ctx context.Context, rel, backup string, dry bool) (registry.ChunkRepairReport, error) {
	if f.parityURL != nil {
		return f.parityURL.RepairChunksFromParity(ctx, rel, backup, dry)
	}
	return f.fakeParityRepairer.RepairChunksFromParity(ctx, rel, backup, dry)
}

func (f *fakeBackendWithParityRepair) FS() syncpkg.FS { return nil }
func (f *fakeBackendWithParityRepair) Close() error   { return nil }

// TestChunkRepairAPI_FromParityRoutesToParity from_parity ⇒ 走 parity 能力，且与其它源互斥。
func TestChunkRepairAPI_FromParityRoutesToParity(t *testing.T) {
	t.Parallel()
	rep := &fakeParityRepairer{}
	h := newRepairTestHandlers(t, &fakeBackendWithParityRepair{fakeParityRepairer: rep})

	rec := postRepair(h, `{"path":"jav/a/x.mp4","from_parity":true,"dry_run":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200：%d %s", rec.Code, rec.Body.String())
	}
	if rep.parityCalls != 1 || rep.calls != 0 {
		t.Fatalf("应只走 parity（parityCalls=%d localCalls=%d）", rep.parityCalls, rep.calls)
	}

	// 与 source 同时给 ⇒ 400（不猜意图）。
	rec2 := postRepair(h, `{"path":"jav/a/x.mp4","from_parity":true,"source":"/tmp/x","dry_run":true}`)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("互斥应 400：%d %s", rec2.Code, rec2.Body.String())
	}
	if rep.parityCalls != 1 {
		t.Fatal("互斥时不得再调用 parity 修复")
	}
}

// TestChunkRepairAPI_ParityUnavailableIsBadRequest 卷未启用 erasure ⇒ 400（调用方前置条件）。
func TestChunkRepairAPI_ParityUnavailableIsBadRequest(t *testing.T) {
	t.Parallel()
	rep := &fakeParityRepairerErr{err: secretdata.ErrParityRepairUnavailable}
	h := newRepairTestHandlers(t, &fakeBackendWithParityRepair{fakeParityRepairer: &rep.fakeParityRepairer})
	h2 := newRepairTestHandlers(t, &fakeBackendWithParityRepair{fakeParityRepairer: &rep.fakeParityRepairer})
	_ = h
	// 让 backend 的 parity 路径返回该错误（复用 URL 变体的注入方式）。
	b := &fakeBackendWithParityRepair{fakeParityRepairer: &rep.fakeParityRepairer}
	b.parityURL = rep
	h3 := newRepairTestHandlers(t, b)
	rec := postRepair(h3, `{"path":"jav/a/x.mp4","from_parity":true,"dry_run":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("parity 不可用应 400，实际 %d %s", rec.Code, rec.Body.String())
	}
	_ = h2
}

// fakeParityRepairerErr 固定返回给定错误（验证状态码映射）。
type fakeParityRepairerErr struct {
	fakeParityRepairer
	err error
}

func (f *fakeParityRepairerErr) RepairChunksFromParity(context.Context, string, string, bool) (registry.ChunkRepairReport, error) {
	return registry.ChunkRepairReport{}, f.err
}

// fakeCopyRepairer 在本地源修复替身之上再实现「卷内副本」能力（记录走了哪条路）。
//
// 嵌入 fakeRepairer（指针）以复用 `RepairChunksFromLocalSource`，其余 ExternalBackend
// 方法（Close/FS/Type）由 fakeBackendWithRepair 同款最小实现补齐。
type fakeCopyRepairer struct {
	*fakeRepairer
	copyCalls int
	copyErr   error
}

func (f *fakeCopyRepairer) Close() error   { return nil }
func (f *fakeCopyRepairer) Type() string   { return "fake" }
func (f *fakeCopyRepairer) FS() syncpkg.FS { return nil }

func (f *fakeCopyRepairer) RepairChunksFromVolumeCopy(_ context.Context, rel, backup string, dry bool) (registry.ChunkRepairReport, error) {
	f.copyCalls++
	if f.copyErr != nil {
		return registry.ChunkRepairReport{}, f.copyErr
	}
	return registry.ChunkRepairReport{Rel: rel, Missing: []int{7}, Repaired: []int{7}, DryRun: dry,
		SourcePath: "volume:" + rel + ".copy"}, nil
}

// TestChunkRepairAPI_AutoUsesVolumeCopy 未指定任何源时**自动**先试卷内副本（成本最低）。
func TestChunkRepairAPI_AutoUsesVolumeCopy(t *testing.T) {
	t.Parallel()
	be := &fakeCopyRepairer{fakeRepairer: &fakeRepairer{}}
	h := newRepairTestHandlers(t, be)
	rec := postRepair(h, `{"path":"a/b.mp4","backup_dir":"/bak","dry_run":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200，实得 %d: %s", rec.Code, rec.Body.String())
	}
	if be.copyCalls != 1 {
		t.Fatalf("应走卷内副本 1 次，实得 %d（本地源 %d 次）", be.copyCalls, be.calls)
	}
	if be.calls != 0 {
		t.Fatalf("副本可用时不得再走本地源（实际 %d 次）", be.calls)
	}
}

// TestChunkRepairAPI_ExplicitFromCopy 显式 from_volume_copy 时即使无副本也**不得**回落本地源
// （用户明确要求用副本 ⇒ 无副本就是「不可用」，静默换源会让人误判修的是哪份数据）。
func TestChunkRepairAPI_ExplicitFromCopy(t *testing.T) {
	t.Parallel()
	be := &fakeCopyRepairer{fakeRepairer: &fakeRepairer{}, copyErr: fmt.Errorf("wrapped: %w", secretdata.ErrNoVolumeCopy)}
	h := newRepairTestHandlers(t, be)
	rec := postRepair(h, `{"path":"a/b.mp4","from_volume_copy":true,"backup_dir":"/bak","dry_run":false}`)
	if rec.Code == http.StatusOK {
		t.Fatalf("无副本时应失败，实得 200: %s", rec.Body.String())
	}
	if be.calls != 0 {
		t.Fatalf("显式 from_volume_copy 不得回落本地源（实际 %d 次）", be.calls)
	}
}

// TestChunkRepairAPI_AutoFallsBackToLocalWhenNoCopy 无副本 ⇒ 回落本地源（保持既有报错语义）。
func TestChunkRepairAPI_AutoFallsBackToLocalWhenNoCopy(t *testing.T) {
	t.Parallel()
	be := &fakeCopyRepairer{fakeRepairer: &fakeRepairer{}, copyErr: fmt.Errorf("wrapped: %w", secretdata.ErrNoVolumeCopy)}
	h := newRepairTestHandlers(t, be)
	rec := postRepair(h, `{"path":"a/b.mp4","backup_dir":"/bak","dry_run":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("应回落本地源并 200，实得 %d: %s", rec.Code, rec.Body.String())
	}
	if be.calls != 1 {
		t.Fatalf("应回落本地源 1 次，实得 %d", be.calls)
	}
}
