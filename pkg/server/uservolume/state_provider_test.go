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
	f.svc.SetVolumeStateProvider(func(name string) (string, string) {
		if name == "scanning1" {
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
