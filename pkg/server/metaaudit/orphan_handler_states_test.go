// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// orphan_handler_states_test.go 补 `OrphansHandler` 的 HTTP 状态机（此前 13.8%）：
//
//   - 缺卷名/未装配卷集 ⇒ 400；卷不存在 ⇒ 404；
//   - **不支持孤儿审计 ⇒ 501**（不是 503，也不是「无孤儿」200）——注意 `VolumeView` 恒套
//     装饰链、装饰器**静态声明** `OrphanChunks`（转发），故 `AssertOrphanAuditor` 恒非 nil，
//     501 只能靠「调用返回 `sync.ErrUnsupported`」触发（与 `Handler` 元数据审计同一判据）；
//   - 首次/`refresh=1` ⇒ 202 `running`（带 started_at）；运行中再请求 ⇒ 202；
//   - 完成 ⇒ 200 `done` + `report` + 起止时间；失败 ⇒ 503 `failed` + message。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// orphanFS 是只实现 OrphanAuditor 的 FS 替身（可阻塞/可失败/可计数）。
type orphanFS struct {
	syncpkg.FS
	mu    sync.Mutex
	calls int
	block chan struct{}
	rep   syncpkg.OrphanReport
	err   error
}

func (f *orphanFS) OrphanChunks(ctx context.Context) (syncpkg.OrphanReport, error) {
	f.mu.Lock()
	f.calls++
	ch := f.block
	f.mu.Unlock()
	if ch != nil {
		<-ch
	}
	return f.rep, f.err
}

// setBlock 设置（或清空）阻塞通道：驱动「明确观察到 running 态」的确定性用例
// （立即完成的审计可能在 handler 取 Snapshot 前就结束，202/200 由时序决定）。
func (f *orphanFS) setBlock(ch chan struct{}) {
	f.mu.Lock()
	f.block = ch
	f.mu.Unlock()
}

func (f *orphanFS) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func orphansReq(s *Service, name, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/volumes/"+name+"/orphans?"+query, nil)
	req.SetPathValue("name", name)
	rec := httptest.NewRecorder()
	s.OrphansHandler(rec, req)
	return rec
}

// waitOrphanCalls 等审计调用次数达到 want（统一走 ScaleTimeout 窗口）。
func waitOrphanCalls(t *testing.T, f *orphanFS, want int) {
	t.Helper()
	if !testutil.WaitForBool(testutil.ScaleTimeout(5*time.Second), func() bool { return f.callCount() >= want }) {
		t.Fatalf("等待孤儿审计调用达到 %d 超时（当前 %d）", want, f.callCount())
	}
}

// TestOrphansHandler_UnsupportedIs501Not503：卷不支持孤儿审计必须 501（不是 503「失败」）。
func TestOrphansHandler_UnsupportedIs501Not503(t *testing.T) {
	t.Parallel()
	block := make(chan struct{})
	f := &orphanFS{err: syncpkg.ErrUnsupported, block: block}
	s := newAuditSvc(t, "v1", f)

	// 首次触发（审计阻塞中）⇒ 确定性 202（异步启动）。
	rec := orphansReq(s, "v1", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("首次应 202，got %d（%s）", rec.Code, rec.Body.String())
	}
	waitOrphanCalls(t, f, 1)
	close(block)
	// 等任务结束后再请求 ⇒ 必须 501（unsupported），不是 503。
	var rec2 *httptest.ResponseRecorder
	ok := testutil.WaitForBool(testutil.ScaleTimeout(5*time.Second), func() bool {
		rec2 = orphansReq(s, "v1", "")
		return rec2.Code == http.StatusNotImplemented
	})
	if !ok {
		t.Fatalf("不支持的卷应 501（不支持 ≠ 故障），got %d（%s）", rec2.Code, rec2.Body.String())
	}
}

// TestOrphansHandler_RunningDoneFailedRefresh：状态机全链路。
func TestOrphansHandler_RunningDoneFailedRefresh(t *testing.T) {
	t.Parallel()

	// ① 运行中（阻塞）⇒ 202 带 started_at；释放后 ⇒ 200 done + report。
	block := make(chan struct{})
	f := &orphanFS{
		block: block,
		rep:   syncpkg.OrphanReport{Containers: 2, Chunks: []syncpkg.OrphanBlob{{Container: "c1", Name: "n1"}}},
	}
	s := newAuditSvc(t, "v1", f)
	rec := orphansReq(s, "v1", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("首次应 202，got %d", rec.Code)
	}
	// 运行中再次请求 ⇒ 202 且带 started_at。
	recRunning := orphansReq(s, "v1", "")
	if recRunning.Code != http.StatusAccepted {
		t.Fatalf("运行中应 202，got %d", recRunning.Code)
	}
	if body := decode(t, recRunning); body["started_at"] == nil {
		t.Fatalf("运行中回包应带 started_at: %v", body)
	}
	close(block)
	waitOrphanCalls(t, f, 1)

	var doneRec *httptest.ResponseRecorder
	if !testutil.WaitForBool(testutil.ScaleTimeout(5*time.Second), func() bool {
		doneRec = orphansReq(s, "v1", "")
		return doneRec.Code == http.StatusOK
	}) {
		t.Fatalf("完成后应 200，got %d（%s）", doneRec.Code, doneRec.Body.String())
	}
	body := decode(t, doneRec)
	if body["state"] != "done" || body["success"] != true {
		t.Fatalf("完成回包字段不符: %v", body)
	}
	if body["report"] == nil {
		t.Fatalf("完成回包应带 report: %v", body)
	}
	// 缓存：重复请求不再重跑。
	callsBefore := f.callCount()
	if r := orphansReq(s, "v1", ""); r.Code != http.StatusOK {
		t.Fatalf("缓存命中应 200，got %d", r.Code)
	}
	if f.callCount() != callsBefore {
		t.Fatalf("结果缓存命中不得重跑审计: calls %d → %d", callsBefore, f.callCount())
	}
	// refresh=1 ⇒ 强制重跑（202），完成后审计次数 +1。
	// 用新的阻塞通道确保观察到 202（立即返回的审计可能在 handler 取 Snapshot 前已结束 ⇒ 200）。
	nextBlock := make(chan struct{})
	f.setBlock(nextBlock)
	if r := orphansReq(s, "v1", "refresh=1"); r.Code != http.StatusAccepted {
		t.Fatalf("refresh=1 应重新启动 202，got %d", r.Code)
	}
	close(nextBlock)
	waitOrphanCalls(t, f, callsBefore+1)

	// ② 失败 ⇒ 503 failed + message（先阻塞确保首次 202 确定性）。
	failBlock := make(chan struct{})
	f2 := &orphanFS{err: errors.New("索引未就绪"), block: failBlock}
	s2 := newAuditSvc(t, "v2", f2)
	if rec := orphansReq(s2, "v2", ""); rec.Code != http.StatusAccepted {
		t.Fatalf("首次应 202，got %d", rec.Code)
	}
	waitOrphanCalls(t, f2, 1)
	close(failBlock)
	var failRec *httptest.ResponseRecorder
	if !testutil.WaitForBool(testutil.ScaleTimeout(5*time.Second), func() bool {
		failRec = orphansReq(s2, "v2", "")
		return failRec.Code == http.StatusServiceUnavailable
	}) {
		t.Fatalf("失败应 503，got %d（%s）", failRec.Code, failRec.Body.String())
	}
	body = decode(t, failRec)
	if body["state"] != "failed" || body["message"] == nil {
		t.Fatalf("失败回包应带 state=failed + message: %v", body)
	}
}

// TestOrphansHandler_NotFoundAndBadRequest：卷不存在 ⇒ 404；缺卷名 ⇒ 400（既有断言补充）。
func TestOrphansHandler_NotFoundAndBadRequest(t *testing.T) {
	t.Parallel()
	s := newAuditSvc(t, "v1", &orphanFS{})
	if rec := orphansReq(s, "ghost", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("未知卷应 404，got %d（%s）", rec.Code, rec.Body.String())
	}
	if rec := orphansReq(s, "", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("缺卷名应 400，got %d", rec.Code)
	}
}

// TestOrphansHandler_StartedJobAlwaysAccepted 锁定 HTTP 契约（docs/api.md）：
// 「首次调用 / `?refresh=1` ⇒ **202** running」—— 哪怕审计快到在 `Start` 返回前就已跑完。
//
// 缺陷（CI Test Heavy Server(race) 偶发，本地快机器可复现）：handler 在 `job.Start` 之后
// 重新 `Snapshot()` 并只看 `st.Running`；若后台 goroutine 抢在 Snapshot 前完成，
// `Running` 已为 false ⇒ 回 **200**（或失败时 503），与「刚受理的请求应回 202」契约不符。
// 判据改为「本次请求确实启动了任务」而不是「此刻还在跑」。
func TestOrphansHandler_StartedJobAlwaysAccepted(t *testing.T) {
	t.Parallel()
	f := &orphanFS{} // 无阻塞：OrphanChunks 立即返回
	s := newAuditSvc(t, "v1", f)
	for i := range 200 {
		rec := orphansReq(s, "v1", "refresh=1")
		if rec.Code != http.StatusAccepted {
			t.Fatalf("第 %d 次 refresh=1 应 202（刚启动），got %d（%s）", i+1, rec.Code, rec.Body.String())
		}
	}
}

// TestMetaAuditHandler_StartedJobAlwaysAccepted 同一契约在元数据审计端点（`Handler`）上。
func TestMetaAuditHandler_StartedJobAlwaysAccepted(t *testing.T) {
	t.Parallel()
	// 纯 Auditor：AuditMeta 立即返回成功报告（无阻塞）。
	fsys := &instantAuditor{rep: syncpkg.MetaAuditReport{Containers: 1}}
	s := newAuditSvc(t, "v1", fsys)
	for i := range 200 {
		req := httptest.NewRequest(http.MethodGet, "/api/volumes/v1/meta-audit?refresh=1", nil)
		req.SetPathValue("name", "v1")
		rec := httptest.NewRecorder()
		s.Handler(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("第 %d 次 refresh=1 应 202（刚启动），got %d（%s）", i+1, rec.Code, rec.Body.String())
		}
	}
}

// instantAuditor 只实现 AuditMeta（立即返回），用于暴露「启动后瞬间完成」的竞态。
type instantAuditor struct {
	syncpkg.FS
	rep syncpkg.MetaAuditReport
}

func (a *instantAuditor) AuditMeta(context.Context) (syncpkg.MetaAuditReport, error) {
	return a.rep, nil
}
