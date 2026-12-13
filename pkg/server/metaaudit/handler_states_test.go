// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// handler_states_test.go 覆盖元数据审计面的**状态码契约**（`Handler` 此前 13.3%）。
//
// 这条面的判据是「**未支持 ≠ 无异常**」：审计能力缺失时若回 200 + 空报告，运维会以为
// 「元数据健康」，而实际从未检查过。因此每个状态码都有明确含义：
//
//	400 缺卷名 / 未装配卷集（请求或装配问题，不是「卷不存在」）
//	404 卷不存在或无用户视图（不泄露内部细节）
//	501 该卷**不支持**元数据审计（明确「不支持」，不是「无异常」）
//	202 已启动（异步），回 running + started_at
//	503 审计失败（回失败原因，不得伪装成功）
//	200 完成，回 report
//
// 另外「首次请求自动启动」与 `?refresh=1` 强制重跑都要能启动任务。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/issues"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// auditFS 是「实现 / 不实现 MetaAuditor」两种形态的 FS 替身。
type auditFS struct {
	syncpkg.FS
	report  syncpkg.MetaAuditReport
	err     error
	mu      sync.Mutex
	audits  int
	blocked chan struct{} // 非 nil ⇒ 审计阻塞到 close（用于观察 running 态）
}

func (f *auditFS) AuditMeta(ctx context.Context) (syncpkg.MetaAuditReport, error) {
	f.mu.Lock()
	f.audits++
	ch := f.blocked
	f.mu.Unlock()
	if ch != nil {
		<-ch
	}
	return f.report, f.err
}

func (f *auditFS) auditCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.audits
}

// unsupportedAuditFS **声明**了 `AuditMeta`（模拟装饰链的转发声明）但返回
// `ErrUnsupported`（模拟「内层后端没实现」）。
//
// 为什么必须这样构造：`VolumeView` 恒套 trusted 装饰链，而装饰器**静态声明**了
// `AuditMeta` ⇒ `AssertMetaAuditor` 永不为 nil，501 分支只能靠「调用返回 ErrUnsupported」
// 触发（2026-12-13 修：此前该分支不可达，「不支持」被降级成 503 故障）。
type unsupportedAuditFS struct{ syncpkg.FS }

func (f *unsupportedAuditFS) AuditMeta(context.Context) (syncpkg.MetaAuditReport, error) {
	return syncpkg.MetaAuditReport{}, syncpkg.ErrUnsupported
}

// auditVolume 是只暴露 FS 的最小 StorageVolume。
type auditVolume struct {
	name string
	fs   syncpkg.FS
}

func (v *auditVolume) Name() string      { return v.name }
func (v *auditVolume) Kind() volume.Kind { return volume.KindStorage }
func (v *auditVolume) FS() syncpkg.FS    { return v.fs }
func (v *auditVolume) Close() error      { return nil }

// newAuditSvc 构造「一个卷（带给定 FS）」的 Service。
func newAuditSvc(t *testing.T, name string, fsys syncpkg.FS) *Service {
	t.Helper()
	set := registry.NewSet([]volume.Volume{{Name: name, Type: volume.TypeLocal}}, nil, nil, nil, name)
	t.Cleanup(func() { _ = set.Close() })
	if err := set.RegisterStorageVolume(&auditVolume{name: name, fs: fsys}); err != nil {
		t.Fatalf("RegisterStorageVolume: %v", err)
	}
	return New(Deps{VolSet: func() *registry.Set { return set }})
}

// decode 解析回包 JSON。
func decode(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("回包非 JSON: %s", rr.Body.String())
	}
	return body
}

// TestHandler_UnknownVolumeIs404：卷不存在 ⇒ 404（与「未装配」的 400 区分）。
func TestHandler_UnknownVolumeIs404(t *testing.T) {
	t.Parallel()
	s := newAuditSvc(t, "known", &auditFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)})
	rr := doVolReq(t, s.Handler, "missing", "")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("未知卷应 404，got %d（%s）", rr.Code, rr.Body.String())
	}
}

// TestHandler_UnsupportedIs501NotHealthy：卷不支持审计 ⇒ 501（**不得**回 200 空报告）。
func TestHandler_UnsupportedIs501NotHealthy(t *testing.T) {
	t.Parallel()
	// 用「不实现 MetaAuditor」的 FS（裸 LocalFS）。
	s := newAuditSvc(t, "plain", &unsupportedAuditFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)})
	// 首次请求启动 → 202；等它跑完（返回 ErrUnsupported）→ 501。
	rr := doVolReq(t, s.Handler, "plain", "")
	if rr.Code != http.StatusAccepted && rr.Code != http.StatusNotImplemented {
		t.Fatalf("首次请求应 202（或已快速失败 501），got %d（%s）", rr.Code, rr.Body.String())
	}
	testutil.WaitFor(t, testutil.ScaleTimeout(5*time.Second), func() bool {
		rr = doVolReq(t, s.Handler, "plain", "")
		return rr.Code == http.StatusNotImplemented
	}, "等待「不支持审计」映射为 501")
	body := decode(t, rr)
	if msg, _ := body["message"].(string); msg == "" {
		t.Fatal("501 必须带可读文案")
	}
}

// TestHandler_FirstRequestStartsAndReports：首次请求启动审计；阻塞期间 202 running，
// 放行后 200 + report（且只跑一次 —— 已完成不再自动重跑）。
func TestHandler_FirstRequestStartsAndReports(t *testing.T) {
	t.Parallel()
	blocked := make(chan struct{})
	fsys := &auditFS{
		FS:      syncpkg.NewLocalFS(t.TempDir(), nil),
		report:  syncpkg.MetaAuditReport{Containers: 2, Live: 3},
		blocked: blocked,
	}
	s := newAuditSvc(t, "vault", fsys)

	// 首次请求 ⇒ 202 running（审计被阻塞）。
	rr := doVolReq(t, s.Handler, "vault", "")
	if rr.Code != http.StatusAccepted {
		t.Fatalf("首次请求应 202 running，got %d（%s）", rr.Code, rr.Body.String())
	}
	if body := decode(t, rr); body["state"] != "running" {
		t.Fatalf("state 应为 running，got %v", body["state"])
	}

	// 放行后轮询到 200 done + report（用 testutil.WaitFor：手写 time.Sleep 撞 R14 棘轮）。
	close(blocked)
	var doneBody map[string]any
	testutil.WaitFor(t, testutil.ScaleTimeout(5*time.Second), func() bool {
		rr = doVolReq(t, s.Handler, "vault", "")
		if rr.Code != http.StatusOK {
			return false
		}
		doneBody = decode(t, rr)
		return true
	}, "等待元数据审计完成")
	if doneBody["state"] != "done" {
		t.Fatalf("state 应为 done，got %v", doneBody["state"])
	}
	if doneBody["report"] == nil {
		t.Fatal("完成回包必须带 report")
	}
	// 已完成后再请求**不得**自动重跑（只跑过一次）。
	before := fsys.auditCount()
	_ = doVolReq(t, s.Handler, "vault", "")
	if got := fsys.auditCount(); got != before {
		t.Fatalf("已完成后不得自动重跑（audits %d → %d）", before, got)
	}
}

// TestHandler_RefreshForcesRerun：`?refresh=1` 必须强制重跑。
func TestHandler_RefreshForcesRerun(t *testing.T) {
	t.Parallel()
	fsys := &auditFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	s := newAuditSvc(t, "vault", fsys)

	// 首次：启动并等待完成。
	_ = doVolReq(t, s.Handler, "vault", "")
	waitAudits(t, fsys, 1)

	rr := doVolReq(t, s.Handler, "vault", "refresh=1")
	if rr.Code != http.StatusAccepted && rr.Code != http.StatusOK {
		t.Fatalf("refresh 应启动或立即完成，got %d（%s）", rr.Code, rr.Body.String())
	}
	waitAudits(t, fsys, 2)
}

// waitAudits 有界等待审计次数达到 want。
func waitAudits(t *testing.T, f *auditFS, want int) {
	t.Helper()
	testutil.WaitFor(t, testutil.ScaleTimeout(5*time.Second), func() bool {
		return f.auditCount() >= want
	}, "等待审计次数")
}

// 保留 issues 包引用（同一文件的既有断言风格使用该类型）。
var _ = issues.KindBlobChunkMissing
