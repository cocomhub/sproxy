// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

// state_provider_test.go：运行时状态（scanning/disabled）在用户卷列表/删除门禁的接线，
// 以及 secretdata 建卷请求 ctx 注入审计 WAL 扫描作用域。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestHandleList_StateProviderScanningAndDeleteRejected 锁启动恢复期间：
// 列表返回 state=scanning（UI 显示扫描中并禁用操作），删除被 409 拒绝。
func TestHandleList_StateProviderScanningAndDeleteRejected(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	body := `{"name":"scanning1","type":"` + f.typ + `"}`
	if code, out := f.post(t, "alice", body); code != http.StatusOK {
		t.Fatalf("前置建卷应 200，got %d（%v）", code, out)
	}
	f.svc.SetVolumeStateProvider(func(owner, name string) (string, string) {
		if owner == "alice" && name == "scanning1" {
			return "scanning", "正在扫描卷目录（后台进行中）"
		}
		return "active", ""
	})
	lr := httptest.NewRequest(http.MethodGet, "/api/volumes/user", nil)
	lr = lr.WithContext(authn.WithActor(lr.Context(), "alice"))
	lrec := httptest.NewRecorder()
	f.svc.HandleList(lrec, lr)
	if lrec.Code != http.StatusOK {
		t.Fatalf("列表应 200，got %d", lrec.Code)
	}
	var resp ListResponse
	if err := json.Unmarshal(lrec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析列表: %v", err)
	}
	if len(resp.Volumes) != 1 || resp.Volumes[0].State != "scanning" {
		t.Fatalf("列表应展示 scanning 状态: %+v", resp.Volumes)
	}
	dr := httptest.NewRequest(http.MethodDelete, "/api/volumes/user?name=scanning1", nil)
	dr = dr.WithContext(authn.WithActor(dr.Context(), "alice"))
	drec := httptest.NewRecorder()
	f.svc.HandleDelete(drec, dr)
	if drec.Code != http.StatusConflict {
		t.Fatalf("扫描中删除应 409，got %d（%s）", drec.Code, drec.Body.String())
	}
}

// TestRuntimeState_OwnerScopedAndClear 锁运行时状态按 (owner, 卷名) 隔离，
// 不同 owner 同名卷互不影响，Clear 同时清 scanning/disabled。
func TestRuntimeState_OwnerScopedAndClear(t *testing.T) {
	t.Parallel()
	var rs RuntimeState
	rs.MarkScanning("alice", "shared")
	if st, _ := rs.State("bob", "shared"); st != "active" {
		t.Fatalf("alice 的扫描态不得泄漏给 bob 同名卷，got %s", st)
	}
	rs.MarkDisabled("bob", "shared", "bob reason")
	if st, reason := rs.State("alice", "shared"); st != "scanning" || reason == "" {
		t.Fatalf("bob 的 disabled 不得覆盖 alice，got %s/%q", st, reason)
	}
	rs.Clear("alice", "shared")
	if st, _ := rs.State("alice", "shared"); st != "active" {
		t.Fatalf("Clear 后 alice 应 active，got %s", st)
	}
	if st, _ := rs.State("bob", "shared"); st != "disabled" {
		t.Fatalf("Clear(alice) 不得清 bob 的状态，got %s", st)
	}
}

// TestService_StateIsolatedByOwnerAndClearedOnRecreate 锁 Service 层：
// 列表/删除按 (owner, name) 区分状态（alice 扫描中不阻塞 bob 同名卷删除），
// 且删除/重建成功会清掉旧 disabled/scanning 残留。
func TestService_StateIsolatedByOwnerAndClearedOnRecreate(t *testing.T) {
	t.Parallel()
	f := newCreateFixture(t)
	var rs RuntimeState
	f.svc.SetVolumeStateProvider(rs.State)
	f.svc.SetVolumeStateClearer(rs.Clear)
	body := `{"name":"shared","type":"` + f.typ + `"}`
	if code, out := f.post(t, "alice", body); code != http.StatusOK {
		t.Fatalf("alice 建卷应 200，got %d（%v）", code, out)
	}
	if code, out := f.post(t, "bob", body); code != http.StatusOK {
		t.Fatalf("bob 同名建卷应 200，got %d（%v）", code, out)
	}
	rs.MarkScanning("alice", "shared")
	// bob 列表：同名卷不得显示 scanning。
	lr := httptest.NewRequest(http.MethodGet, "/api/volumes/user", nil)
	lr = lr.WithContext(authn.WithActor(lr.Context(), "bob"))
	lrec := httptest.NewRecorder()
	f.svc.HandleList(lrec, lr)
	if lrec.Code != http.StatusOK {
		t.Fatalf("bob 列表应 200，got %d", lrec.Code)
	}
	var resp ListResponse
	if err := json.Unmarshal(lrec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析列表: %v", err)
	}
	if len(resp.Volumes) != 1 || resp.Volumes[0].State != "active" {
		t.Fatalf("bob 同名卷应 active（不继承 alice scanning）: %+v", resp.Volumes)
	}
	// bob 删除应成功（旧实现按裸卷名查状态 ⇒ 会被 alice scanning 误拦 409）。
	dr := httptest.NewRequest(http.MethodDelete, "/api/volumes/user?name=shared", nil)
	dr = dr.WithContext(authn.WithActor(dr.Context(), "bob"))
	drec := httptest.NewRecorder()
	f.svc.HandleDelete(drec, dr)
	if drec.Code != http.StatusOK {
		t.Fatalf("bob 删除自己同名卷应 200，got %d（%s）", drec.Code, drec.Body.String())
	}
	// alice 仍扫描中 → 删除仍 409。
	adr := httptest.NewRequest(http.MethodDelete, "/api/volumes/user?name=shared", nil)
	adr = adr.WithContext(authn.WithActor(adr.Context(), "alice"))
	adrec := httptest.NewRecorder()
	f.svc.HandleDelete(adrec, adr)
	if adrec.Code != http.StatusConflict {
		t.Fatalf("alice 扫描中删除应 409，got %d", adrec.Code)
	}
	// 残留 disabled 在删除/重建成功后必须被清掉。
	rs.Clear("alice", "shared")
	rs.MarkDisabled("alice", "shared", "旧失败")
	del := httptest.NewRequest(http.MethodDelete, "/api/volumes/user?name=shared", nil)
	del = del.WithContext(authn.WithActor(del.Context(), "alice"))
	delRec := httptest.NewRecorder()
	f.svc.HandleDelete(delRec, del)
	if delRec.Code != http.StatusOK {
		t.Fatalf("alice 删除 disabled 卷应 200，got %d（%s）", delRec.Code, delRec.Body.String())
	}
	if st, _ := rs.State("alice", "shared"); st != "active" {
		t.Fatalf("删除成功后应清除旧状态，got %s", st)
	}
	rs.MarkDisabled("alice", "shared", "残留旧状态")
	if code, out := f.post(t, "alice", body); code != http.StatusOK {
		t.Fatalf("alice 重建应 200，got %d（%v）", code, out)
	}
	if st, _ := rs.State("alice", "shared"); st != "active" {
		t.Fatalf("重建成功后应清除残留 disabled，got %s", st)
	}
}

// TestWrapScanJournal_SecretdataOnly 锁 secretdata 卷建卷 ctx 注入审计扫描日志，
// 非 secretdata 不注入（避免为普通远程卷制造无意义作用域）。
func TestWrapScanJournal_SecretdataOnly(t *testing.T) {
	t.Parallel()
	AuditService, err := audit.New(audit.Options{Journal: audit.NewMemoryJournal()})
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	s := &Service{}
	s.SetAuditService(AuditService)
	ctx := s.wrapScanJournal(context.Background(), "alice", volume.TypeSecretdata, "vault")
	if volume.ScanJournalFrom(ctx) == nil {
		t.Fatal("secretdata 卷建卷 ctx 必须注入扫描日志")
	}
	if plain := s.wrapScanJournal(context.Background(), "alice", "webdav", "plain"); volume.ScanJournalFrom(plain) != nil {
		t.Fatal("非 secretdata 卷不得注入扫描日志")
	}
}
