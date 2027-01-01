// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

// delete_and_create_gaps_test.go 补齐建卷/删卷/异步状态面的剩余分支：
//   - `HandleCreate`：nil 服务 503、未装配 400、async+未注册类型 400、unlimited+正 capacity 400、
//     后台创建进行中时同步建卷 409；
//   - `HandleCreateStatus`：nil 服务 503、未装配 400；
//   - `HandleDelete`：nil 503 / 未装配 400 / 缺 name 400 / 不存在 404 / 后台创建中 409 /
//     Set 摘除失败 500 且**回滚 store 记录** / 成功路径（forgetSettings + usage 基线 +
//     缓存事实撤销与整卷失效 + 审计）；
//   - `captureErrorMessage` / `statusFromCreateError` 的边界。

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
)

// deleteReq 发一次 DELETE /api/volumes/user?name=...。
func deleteReq(svc *Service, owner, name string) *httptest.ResponseRecorder {
	q := ""
	if name != "" {
		q = "?name=" + name
	}
	r := httptest.NewRequest(http.MethodDelete, "/api/volumes/user"+q, nil)
	r = r.WithContext(authn.WithActor(r.Context(), owner))
	rec := httptest.NewRecorder()
	svc.HandleDelete(rec, r)
	return rec
}

// TestHandleCreate_RemainingBranches：nil/未装配/async 未注册类型/unlimited 冲突/后台创建中 409。
func TestHandleCreate_RemainingBranches(t *testing.T) {
	t.Parallel()

	// nil 服务 ⇒ 503。
	{
		var nilSvc *Service
		code, out := postCreate(t, nilSvc, "alice", "/api/volumes/user", `{"name":"v1","type":"x"}`)
		if code != http.StatusServiceUnavailable {
			t.Fatalf("nil 服务应 503，got %d（%v）", code, out)
		}
		if out["error"] != msgUserVolumeUnavailable {
			t.Fatalf("503 文案不符: %v", out)
		}
	}
	// 未装配 store ⇒ 400。
	{
		code, out := postCreate(t, &Service{}, "alice", "/api/volumes/user", `{"name":"v1","type":"x"}`)
		if code != http.StatusBadRequest || out["error"] != "用户卷功能未装配" {
			t.Fatalf("未装配应 400/用户卷功能未装配，got %d（%v）", code, out)
		}
	}

	f := newCreateFixture(t)
	// async=true 且类型未注册 ⇒ 400「不支持的类型」（即时拒绝，不进后台任务）。
	{
		code, out := postCreate(t, f.svc, "alice", "/api/volumes/user?async=true", `{"name":"v1","type":"no-such-type"}`)
		if code != http.StatusBadRequest || !strings.Contains(out["error"].(string), "不支持的类型") {
			t.Fatalf("async 未注册类型应 400，got %d（%v）", code, out)
		}
	}
	// unlimited 与正数 capacity 同时给出 ⇒ 400。
	{
		code, out := postCreate(t, f.svc, "alice", "/api/volumes/user", `{"name":"v1","type":"`+f.typ+`","capacity":10,"unlimited":true}`)
		if code != http.StatusBadRequest || !strings.Contains(out["error"].(string), "unlimited") {
			t.Fatalf("unlimited+capacity 应 400，got %d（%v）", code, out)
		}
	}

	// 后台创建进行中：同步建卷 409（不得并发重复构造）；删除同一卷也 409。
	j := f.svc.createJobFor("alice", "v1")
	started := make(chan struct{})
	release := make(chan struct{})
	j.Start("blocked-create", func(context.Context) (createJobResult, error) {
		close(started)
		<-release
		return createJobResult{Message: "ok", Status: http.StatusOK}, nil
	}, slog.New(slog.DiscardHandler))
	<-started
	defer close(release)

	code, out := postCreate(t, f.svc, "alice", "/api/volumes/user", `{"name":"v1","type":"`+f.typ+`"}`)
	if code != http.StatusConflict || !strings.Contains(out["error"].(string), "后台创建中") {
		t.Fatalf("后台创建中同步建卷应 409，got %d（%v）", code, out)
	}
	if rec := deleteReq(f.svc, "alice", "v1"); rec.Code != http.StatusConflict {
		t.Fatalf("后台创建中删除应 409，got %d（%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleCreateStatus_NilAndNotConfigured：状态端点 nil 503 / 未装配 400。
func TestHandleCreateStatus_NilAndNotConfigured(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	code, out := getCreateStatus(t, nilSvc, "alice", "name=v1")
	if code != http.StatusServiceUnavailable || out["error"] != msgUserVolumeUnavailable {
		t.Fatalf("nil 服务应 503，got %d（%v）", code, out)
	}
	code, out = getCreateStatus(t, &Service{}, "alice", "name=v1")
	if code != http.StatusBadRequest || out["error"] != "用户卷功能未装配" {
		t.Fatalf("未装配应 400，got %d（%v）", code, out)
	}
}

// TestHandleDelete_ErrorBranchesAndRollback：503 / 400 / 404 / Set 摘除失败 500 + store 回滚。
func TestHandleDelete_ErrorBranchesAndRollback(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	if rec := deleteReq(nilSvc, "alice", "v1"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil 服务应 503，got %d", rec.Code)
	}
	if rec := deleteReq(&Service{}, "alice", "v1"); rec.Code != http.StatusBadRequest {
		t.Fatalf("未装配应 400，got %d", rec.Code)
	}

	f := newCreateFixture(t)
	if rec := deleteReq(f.svc, "alice", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 name 应 400，got %d", rec.Code)
	}
	if rec := deleteReq(f.svc, "alice", "ghost"); rec.Code != http.StatusNotFound {
		t.Fatalf("不存在应 404，got %d", rec.Code)
	}

	// store 有记录但 Set 未登记（摘除必然失败）⇒ 500 且回滚恢复 store 记录（保持一致）。
	orphan := Volume{Name: "orphan", Type: f.typ, Owner: "alice"}
	if err := f.svc.userVolumes.Create("alice", orphan); err != nil {
		t.Fatalf("store.Create: %v", err)
	}
	rec := deleteReq(f.svc, "alice", "orphan")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("Set 摘除失败应 500，got %d（%s）", rec.Code, rec.Body.String())
	}
	got, gerr := f.svc.userVolumes.Get("alice", "orphan")
	if gerr != nil || got == nil {
		t.Fatalf("摘除失败必须回滚 store 记录: %v / %v", got, gerr)
	}
}

// TestHandleDelete_SuccessSideEffects：成功删除 ⇒ forgetSettings / 用量基线落盘 / 缓存撤销与失效 / 审计。
func TestHandleDelete_SuccessSideEffects(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	body := `{"name":"v1","type":"` + f.typ + `"}`
	if code, out := f.post(t, "alice", body); code != http.StatusOK {
		t.Fatalf("前置建卷应 200，got %d（%v）", code, out)
	}

	var forgot string
	f.svc.forgetSettings = func(_ context.Context, owner, name string) { forgot = owner + "/" + name }
	var audits []Record
	f.svc.recordAudit = func(_ context.Context, evt Record) { audits = append(audits, evt) }
	f.svc.volumeUsage = func(volume.Volume, string) (int64, bool) { return 42, true }
	fc := &fakeCacheService{}
	f.svc.caches = fc

	rec := deleteReq(f.svc, "alice", "v1")
	if rec.Code != http.StatusOK {
		t.Fatalf("删除应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	if forgot != "alice/v1" {
		t.Fatalf("forgetSettings 应被调用，got %q", forgot)
	}
	if len(audits) != 1 {
		t.Fatalf("应记一条删除审计，got %d", len(audits))
	}
	ev := audits[0]
	if ev.Action != "user_volume_delete" || ev.ObjectType != "volume" || ev.Object != "v1" || ev.Result != ResultSuccess {
		t.Fatalf("删除审计字段不符: %+v", ev)
	}
	cacheKey := volume.VolumeInstanceKey("alice", "v1")
	gotCalls := fc.take()
	wantCalls := []string{"ForgetVolume|" + cacheKey, "InvalidateVolume|" + cacheKey}
	if len(gotCalls) != len(wantCalls) || gotCalls[0] != wantCalls[0] || gotCalls[1] != wantCalls[1] {
		t.Fatalf("删除后应撤销卷事实并整卷失效: got %v want %v", gotCalls, wantCalls)
	}
	// 删除后记录消失。
	if v, err := f.svc.userVolumes.Get("alice", "v1"); err != nil || v != nil {
		t.Fatalf("删除后 store 记录应消失: %v / %v", v, err)
	}
	// 用量基线已落盘：同名重建（capacity 0）应继承 used=42。
	used := capacity.LoadVolumeUsed(capacity.VolumeLimitPath(f.svc.userVolumes.Root(), "alice", "v1"))
	if used != 42 {
		t.Fatalf("删除应把用量基线落盘（重建继承）: used=%d want 42", used)
	}
}

// cwBuf 构造带 body 的捕获器。
func cwBuf(code int, body string) *captureResponseWriter {
	var b bytes.Buffer
	b.WriteString(body)
	return &captureResponseWriter{code: code, buf: b}
}

// TestCaptureErrorMessageAndStatus：错误文案提取与状态码映射边界。
func TestCaptureErrorMessageAndStatus(t *testing.T) {
	t.Parallel()
	if got := captureErrorMessage(nil); got != "" {
		t.Fatalf("nil 捕获器应返回空串，got %q", got)
	}
	// JSON message 字段。
	if got := captureErrorMessage(cwBuf(http.StatusBadRequest, `{"message":"字段缺失"}`)); got != "字段缺失" {
		t.Fatalf("message 字段提取=%q", got)
	}
	// error 字段优先。
	if got := captureErrorMessage(cwBuf(http.StatusBadRequest, `{"error":"优先","message":"次选"}`)); got != "优先" {
		t.Fatalf("error 字段应优先，got %q", got)
	}
	// 非 JSON 文本 ⇒ 原文 trim。
	if got := captureErrorMessage(cwBuf(http.StatusInternalServerError, "  plain error  ")); got != "plain error" {
		t.Fatalf("非 JSON 文本应原样返回，got %q", got)
	}
	// 空 body ⇒ HTTP 状态文本。
	if got := captureErrorMessage(cwBuf(http.StatusConflict, "")); got != http.StatusText(http.StatusConflict) {
		t.Fatalf("空 body 应回落状态文本，got %q", got)
	}
	// 空 body + 未知 code（无状态文本）⇒ 默认文案。
	if got := captureErrorMessage(cwBuf(0, "")); got != "用户卷创建失败" {
		t.Fatalf("无状态文本应回落默认文案，got %q", got)
	}

	// 状态码映射：createStatusError 取 status；非该错误 / status<=0 ⇒ 500。
	if got := statusFromCreateError(&createStatusError{status: http.StatusConflict, msg: "x"}); got != http.StatusConflict {
		t.Fatalf("statusFromCreateError=%d want 409", got)
	}
	if got := statusFromCreateError(&createStatusError{status: 0, msg: "x"}); got != http.StatusInternalServerError {
		t.Fatalf("status<=0 应 500，got %d", got)
	}
	if got := statusFromCreateError(context.DeadlineExceeded); got != http.StatusInternalServerError {
		t.Fatalf("非 createStatusError 应 500，got %d", got)
	}
}
