// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

// create_async_test.go 覆盖用户卷**异步创建**（`POST /api/volumes/user?async=true` +
// `GET /api/volumes/user/status`）：
//   - 202 立即返回：远程加密卷首次扫描可长达数分钟，不能被 HTTP 超时误判；
//   - 扫描完成前卷不落盘、不进卷集（fail-closed 原子语义，读面不会看到不完整视图）；
//   - 同 (owner,name) 单飞：并发/重复 async 请求共享同一任务，不重复扫描；
//   - 扫描失败 ⇒ 不落盘 + 状态端点给出 error/status_code，可重试；
//   - 状态端点 owner 隔离（不能窥探其它 owner 的创建任务）。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// registerAsyncBackend 注册本用例专属后端类型（唯一名 + 清理），供异步创建测试注入行为。
//
// 同时登记静态 schema：否则 `registry.BackendSchema` 会为读表单 schema 先构造一次后端，
// 测试里「构造即阻塞」的工厂会在 CheckUserVolumeSlotFree 阶段就被误调用。
func registerAsyncBackend(t *testing.T, fn func(ctx context.Context, v volume.Volume) (registry.ExternalBackend, error)) string {
	t.Helper()
	typ := createFlowTypePrefix + "async-" + strings.NewReplacer("/", "-", "_", "-", " ", "-").Replace(t.Name())
	registry.RegisterBackend(typ, fn)
	registry.RegisterBackendSchema(typ, []registry.FieldSchema{{Key: "unused", Type: "text"}})
	t.Cleanup(func() {
		registry.UnregisterBackendForTest(typ)
		registry.UnregisterBackendSchemaForTest(typ)
	})
	return typ
}

// postCreate 发一次建卷请求（path 可带 ?async=true）并解析回包。
func postCreate(t *testing.T, svc *Service, owner, path, body string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r = r.WithContext(authn.WithActor(r.Context(), owner))
	rec := httptest.NewRecorder()
	svc.HandleCreate(rec, r)
	out := map[string]any{}
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

// getCreateStatus 查询异步创建状态（query 形如 "name=v1"）。
func getCreateStatus(t *testing.T, svc *Service, owner, query string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/volumes/user/status?"+query, nil)
	r = r.WithContext(authn.WithActor(r.Context(), owner))
	rec := httptest.NewRecorder()
	svc.HandleCreateStatus(rec, r)
	out := map[string]any{}
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

// createJobOf 取该 (owner,name) 的作业对象（测试辅助，需与实现同包）。
func createJobOf(t *testing.T, svc *Service, owner, name string) *createJob {
	t.Helper()
	raw, ok := svc.createJobs.Get(createJobKey(owner, name))
	if !ok {
		t.Fatalf("未找到创建作业 %s/%s", owner, name)
	}
	j, ok := raw.(*createJob)
	if !ok {
		t.Fatalf("创建作业类型错误: %T", raw)
	}
	return j
}

// TestHandleCreateAsync_Returns202AndPollsToDone 锁定 202 立即返回、扫描期不暴露半成品、
// 完成后落盘/注册/状态为 running=false。
func TestHandleCreateAsync_Returns202AndPollsToDone(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	typ := registerAsyncBackend(t, func(ctx context.Context, _ volume.Volume) (registry.ExternalBackend, error) {
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return createFlowBackend{fs: syncpkg.NewLocalFS(t.TempDir(), nil)}, nil
	})
	body := `{"name":"async1","type":"` + typ + `"}`
	code, out := postCreate(t, f.svc, "alice", "/api/volumes/user?async=true", body)
	if code != http.StatusAccepted {
		t.Fatalf("异步建卷应立即 202，got %d（%v）", code, out)
	}
	if out["success"] != true || out["name"] != "async1" {
		t.Fatalf("202 回包应含 success/name: %v", out)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("后台创建任务未启动")
	}
	// 扫描完成前：不落盘、不进卷集（read 面拿不到不完整视图）。
	if v, _ := f.svc.userVolumes.Get("alice", "async1"); v != nil {
		t.Fatal("扫描完成前不得写入 store")
	}
	if _, ok := f.set.ByName("async1"); ok {
		t.Fatal("扫描完成前不得注册进卷集")
	}
	sc, sout := getCreateStatus(t, f.svc, "alice", "name=async1")
	if sc != http.StatusOK || sout["running"] != true {
		t.Fatalf("扫描中状态应 running=true，got %d %v", sc, sout)
	}
	close(release)
	if !createJobOf(t, f.svc, "alice", "async1").WaitDone(3 * time.Second) {
		t.Fatal("后台创建任务未在期限内完成")
	}
	sc, sout = getCreateStatus(t, f.svc, "alice", "name=async1")
	if sc != http.StatusOK || sout["running"] != false {
		t.Fatalf("完成后状态应 running=false，got %d %v", sc, sout)
	}
	if _, hasErr := sout["error"]; hasErr {
		t.Fatalf("成功状态不得带 error: %v", sout)
	}
	if got, err := f.svc.userVolumes.Get("alice", "async1"); err != nil || got == nil {
		t.Fatalf("完成后必须落盘: %v / %v", got, err)
	}
	if _, ok := f.set.ByName("async1"); !ok {
		t.Fatal("完成后必须注册进卷集")
	}
}

// TestHandleCreateAsync_DuplicateRequestsSingleFlight 锁同 (owner,name) 的重复请求不重复扫描，
// 且扫描期间同步创建请求被拒绝（防第二个并发构造）。
func TestHandleCreateAsync_DuplicateRequestsSingleFlight(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	var enterOnce sync.Once
	typ := registerAsyncBackend(t, func(ctx context.Context, _ volume.Volume) (registry.ExternalBackend, error) {
		calls.Add(1)
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return createFlowBackend{fs: syncpkg.NewLocalFS(t.TempDir(), nil)}, nil
	})
	body := `{"name":"dup1","type":"` + typ + `"}`
	code1, out1 := postCreate(t, f.svc, "alice", "/api/volumes/user?async=true", body)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("首个后台创建任务未启动")
	}
	code2, out2 := postCreate(t, f.svc, "alice", "/api/volumes/user?async=true", body)
	if code1 != http.StatusAccepted || code2 != http.StatusAccepted {
		t.Fatalf("重复异步请求均应 202，got %d/%d（%v / %v）", code1, code2, out1, out2)
	}
	// 同步请求在后台创建进行中 ⇒ 409（不得并发第二次构造/扫描）。
	code3, out3 := postCreate(t, f.svc, "alice", "/api/volumes/user", body)
	if code3 != http.StatusConflict {
		t.Fatalf("后台创建中同步请求应 409，got %d（%v）", code3, out3)
	}
	// 删除请求在后台创建进行中 ⇒ 409（否则 404 后卷又突然出现）。
	dr := httptest.NewRequest(http.MethodDelete, "/api/volumes/user?name=dup1", nil)
	dr = dr.WithContext(authn.WithActor(dr.Context(), "alice"))
	drec := httptest.NewRecorder()
	f.svc.HandleDelete(drec, dr)
	if drec.Code != http.StatusConflict {
		t.Fatalf("后台创建中删除应 409，got %d（%s）", drec.Code, drec.Body.String())
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("构造/扫描应只发生一次，got %d", got)
	}
	close(release)
	if !createJobOf(t, f.svc, "alice", "dup1").WaitDone(3 * time.Second) {
		t.Fatal("后台创建未完成")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("重复请求不得触发第二次构造，got %d", got)
	}
	if v, _ := f.svc.userVolumes.Get("alice", "dup1"); v == nil {
		t.Fatal("完成后应落盘")
	}
}

// TestHandleCreateAsync_FailureNotPersistedAndRetry 锁「失败不落盘 + 状态错误码 + 可重试」。
func TestHandleCreateAsync_FailureNotPersistedAndRetry(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	var attempt atomic.Int32
	typ := registerAsyncBackend(t, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
		if attempt.Add(1) == 1 {
			return nil, errors.New("backend boom")
		}
		return createFlowBackend{fs: syncpkg.NewLocalFS(t.TempDir(), nil)}, nil
	})
	body := `{"name":"retry1","type":"` + typ + `"}`
	code, out := postCreate(t, f.svc, "alice", "/api/volumes/user?async=true", body)
	if code != http.StatusAccepted {
		t.Fatalf("异步建卷应 202，got %d（%v）", code, out)
	}
	if !createJobOf(t, f.svc, "alice", "retry1").WaitDone(3 * time.Second) {
		t.Fatal("首次任务未完成")
	}
	sc, sout := getCreateStatus(t, f.svc, "alice", "name=retry1")
	if sc != http.StatusOK || sout["running"] != false {
		t.Fatalf("失败后状态应 running=false，got %d %v", sc, sout)
	}
	if e, _ := sout["error"].(string); !strings.Contains(e, "backend boom") {
		t.Fatalf("状态 error 应含后端失败原因，got %v", sout)
	}
	if code, _ := sout["status_code"].(float64); code != http.StatusBadRequest {
		t.Fatalf("后端构造失败 status_code 应 400，got %v", sout)
	}
	if v, _ := f.svc.userVolumes.Get("alice", "retry1"); v != nil {
		t.Fatal("失败不得落盘 user volume")
	}
	if _, ok := f.set.ByName("retry1"); ok {
		t.Fatal("失败不得注册进卷集")
	}
	// 重试：同一个 job key 重新启动。
	code, out = postCreate(t, f.svc, "alice", "/api/volumes/user?async=true", body)
	if code != http.StatusAccepted {
		t.Fatalf("重试应 202，got %d（%v）", code, out)
	}
	if !createJobOf(t, f.svc, "alice", "retry1").WaitDone(3 * time.Second) {
		t.Fatal("重试任务未完成")
	}
	sc, sout = getCreateStatus(t, f.svc, "alice", "name=retry1")
	if sc != http.StatusOK || sout["running"] != false {
		t.Fatalf("重试后状态应 running=false，got %d %v", sc, sout)
	}
	if _, hasErr := sout["error"]; hasErr {
		t.Fatalf("重试成功不得带 error: %v", sout)
	}
	if v, _ := f.svc.userVolumes.Get("alice", "retry1"); v == nil {
		t.Fatal("重试成功后应落盘")
	}
}

// TestHandleCreateStatus_ValidationAndOwnerScope 锁参数校验、无任务文案与 owner 隔离。
func TestHandleCreateStatus_ValidationAndOwnerScope(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	if code, _ := getCreateStatus(t, f.svc, "alice", ""); code != http.StatusBadRequest {
		t.Fatalf("缺 name 应 400，got %d", code)
	}
	if code, _ := getCreateStatus(t, f.svc, "alice", "name=..%2Fx"); code != http.StatusBadRequest {
		t.Fatalf("非法卷名应 400，got %d", code)
	}
	// 异步入口的静态校验必须即时 400（不得 202 后拖到后台才报错）。
	if code, out := postCreate(t, f.svc, "alice", "/api/volumes/user?async=true", `{"name":"badtype","type":"no-such-backend"}`); code != http.StatusBadRequest {
		t.Fatalf("异步建卷未注册类型应即时 400，got %d（%v）", code, out)
	}
	code, out := getCreateStatus(t, f.svc, "alice", "name=ghost")
	if code != http.StatusOK || out["running"] != false {
		t.Fatalf("无任务应 200 + running=false，got %d %v", code, out)
	}
	if msg, _ := out["message"].(string); msg == "" {
		t.Fatal("无任务也应给出可读 message")
	}
	// owner 隔离：alice 的后台任务对 bob 不可见。
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	typ := registerAsyncBackend(t, func(ctx context.Context, _ volume.Volume) (registry.ExternalBackend, error) {
		once.Do(func() { close(entered) })
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return createFlowBackend{fs: syncpkg.NewLocalFS(t.TempDir(), nil)}, nil
	})
	body := `{"name":"shared","type":"` + typ + `"}`
	if postCode, postOut := postCreate(t, f.svc, "alice", "/api/volumes/user?async=true", body); postCode != http.StatusAccepted {
		t.Fatalf("alice 异步建卷应 202，got %d（%v）", postCode, postOut)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("alice 任务未启动")
	}
	_, bout := getCreateStatus(t, f.svc, "bob", "name=shared")
	if bout["running"] != false {
		t.Fatalf("bob 不得看到 alice 的创建任务 running=true: %v", bout)
	}
	close(release)
	if !createJobOf(t, f.svc, "alice", "shared").WaitDone(3 * time.Second) {
		t.Fatal("alice 任务未完成")
	}
	// 同步创建的卷存在但无 job 时，状态应提示已存在（便于轮询端恢复）。
	syncCode, syncOut := postCreate(t, f.svc, "alice", "/api/volumes/user?async=false", `{"name":"sync1","type":"`+f.typ+`"}`)
	if syncCode != http.StatusOK || syncOut["success"] != true {
		t.Fatalf("async=false 应保持同步 200：%d %v", syncCode, syncOut)
	}
	if v, _ := f.svc.userVolumes.Get("alice", "sync1"); v == nil {
		t.Fatal("同步建卷应立即落盘")
	}
	code, out = getCreateStatus(t, f.svc, "alice", "name=sync1")
	if code != http.StatusOK || out["running"] != false {
		t.Fatalf("已存在卷且无 job 应 200 running=false，got %d %v", code, out)
	}
	if msg, _ := out["message"].(string); !strings.Contains(msg, "sync1") {
		t.Fatalf("message 应提示该卷已存在，got %v", out)
	}
}
