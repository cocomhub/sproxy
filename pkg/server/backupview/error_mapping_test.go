// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backupview

// error_mapping_test.go 覆盖备份面的**错误映射**与**审计口径**（`SendFSError` /
// `RecordAudit` / `Target` 访问器 / Deps 访问器 此前 0%）。
//
// 两条都是「文案/口径」契约，写错不报错但会误导运维：
//   - **状态码必须由哨兵判定，不能按文案**（2026-12-03 修的旧实现用
//     `strings.Contains(err, "不可达")`，文案一改就静默退化成 400 —— 用户会把「远端
//     不可达」当成「请求参数错」去改配置，而真正该做的是等网络恢复）；
//   - **审计口径**：部分失败（`Failed>0`）或截断（`Truncated`）都不得记 success，
//     否则「备份成功」的审计记录与磁盘事实不符。

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/backup"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// newSvc 构造只注入审计 sink 的 Service（本包用 SetDeps 一次性注入，无 Deps/New）。
func newSvc(recordAudit func(ctx context.Context, evt Record)) *Service {
	s := &Service{}
	s.SetDeps(nil, nil, nil, nil, nil, nil, nil, 0, nil, recordAudit)
	return s
}

// sendErr 驱动 SendFSError 并返回状态码 + 回包。
func sendErr(t *testing.T, svc *Service, err error) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	svc.SendFSError(rec, err)
	return rec.Code, rec.Body.String()
}

// TestSendFSError_MapsBySentinelNotByText：502 判据是哨兵/网络错误链，与文案无关。
func TestSendFSError_MapsBySentinelNotByText(t *testing.T) {
	t.Parallel()
	svc := newSvc(nil)

	// ① 本包哨兵 ⇒ 502。
	if code, _ := sendErr(t, svc, fmt.Errorf("拨号失败: %w", ErrTargetUnreachable)); code != http.StatusBadGateway {
		t.Fatalf("ErrTargetUnreachable 应 502，got %d", code)
	}
	// ② 文案含「不可达」但**没有**哨兵 ⇒ 400（证明判据与文案解耦）。
	if code, _ := sendErr(t, svc, errors.New("目标卷不可达（但这不是哨兵）")); code != http.StatusBadRequest {
		t.Fatalf("仅文案相似不得判 502（旧实现按文案判定的回归点），got %d", code)
	}
	// ③ 底层网络错误链 ⇒ 502。
	netErr := &net.OpError{Op: "dial", Err: errors.New("connection refused")}
	if code, _ := sendErr(t, svc, fmt.Errorf("装配备份目标失败: %w", netErr)); code != http.StatusBadGateway {
		t.Fatalf("net.OpError 应 502，got %d", code)
	}
	// ④ 其它装配错误 ⇒ 400。
	if code, _ := sendErr(t, svc, errors.New("配置非法")); code != http.StatusBadRequest {
		t.Fatalf("其它错误应 400，got %d", code)
	}
	// ⑤ 用户主动取消**不算**不可达（不得 502）。
	if code, _ := sendErr(t, svc, fmt.Errorf("取消: %w", context.Canceled)); code != http.StatusBadRequest {
		t.Fatalf("context.Canceled 不得判 502，got %d", code)
	}
}

// TestSendFSError_BodyCarriesMessage：回包必须带原始错误文案（排障需要）+ success=false。
func TestSendFSError_BodyCarriesMessage(t *testing.T) {
	t.Parallel()
	svc := newSvc(nil)
	_, body := sendErr(t, svc, errors.New("具体原因：卷未装配"))
	if !strings.Contains(body, "具体原因：卷未装配") {
		t.Fatalf("回包应携带原始错误文案，got %s", body)
	}
	if !strings.Contains(body, `"success":false`) {
		t.Fatalf("回包必须标 success=false，got %s", body)
	}
}

// TestRecordAudit_PartialOrTruncatedIsError：部分失败 / 截断 ⇒ 审计结果 error。
func TestRecordAudit_PartialOrTruncatedIsError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rep  *backup.Report
		want string
	}{
		{"全部成功", &backup.Report{Files: 2, Bytes: 10}, AuditResultSuccess},
		{"有失败", &backup.Report{Files: 1, Failed: 1}, AuditResultError},
		{"被截断", &backup.Report{Files: 1, Truncated: true}, AuditResultError},
		{"跳过不算失败", &backup.Report{Files: 1, Skipped: 3}, AuditResultSuccess},
	}
	for _, tc := range cases {
		var got Record
		svc := newSvc(func(_ context.Context, evt Record) { got = evt })
		svc.RecordAudit(t.Context(), "vol-a", tc.rep)
		if got.Result != tc.want {
			t.Fatalf("%s：审计结果应 %q，got %q（%+v）", tc.name, tc.want, got.Result, got)
		}
		if got.Action != "backup" || got.ObjectType != "volume" || got.Object != "vol-a" {
			t.Fatalf("%s：审计字段不对: %+v", tc.name, got)
		}
		// Detail 必须可读地带上四个计数（排障靠它判断「为什么算失败」）。
		for _, want := range []string{"target=vol-a", "files=", "bytes=", "skipped=", "failed=", "truncated="} {
			if !strings.Contains(got.Detail, want) {
				t.Fatalf("%s：Detail 缺少 %q，got %q", tc.name, want, got.Detail)
			}
		}
	}
}

// TestRecordAudit_NilSinkIsNoop：未注入审计 sink ⇒ 静默 no-op（不得 panic）。
func TestRecordAudit_NilSinkIsNoop(t *testing.T) {
	t.Parallel()
	svc := newSvc(nil)
	svc.RecordAudit(t.Context(), "vol-a", &backup.Report{Files: 1})
}

// TestTarget_Accessors：Target 的 Data / Manifest 只读访问器返回装配值。
func TestTarget_Accessors(t *testing.T) {
	t.Parallel()
	data := syncpkg.NewLocalFS(t.TempDir(), nil)
	manifest := syncpkg.NewLocalFS(t.TempDir(), nil)
	tgt := Target{data: data, manifest: manifest}
	if tgt.Data() != data {
		t.Fatal("Data() 必须返回数据写面")
	}
	if tgt.Manifest() != manifest {
		t.Fatal("Manifest() 必须返回 manifest 写面")
	}
}

// TestService_DepsAccessorsNilSafe：Deps 函数字段为 nil 时访问器返回零值（不 panic）。
func TestService_DepsAccessorsNilSafe(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	if nilSvc.allowed("alice", "v") {
		t.Fatal("nil Service 的 allowed 必须为 false")
	}
	if nilSvc.tenant("v", "alice") != nil {
		t.Fatal("nil Service 的 tenant 必须为 nil")
	}
	if nilSvc.scopeFor("alice", "backup") != nil {
		t.Fatal("nil Service 的 scopeFor 必须为 nil")
	}
	_ = nilSvc.wrapOpts() // 零值 options，不得 panic

	zero := newSvc(nil)
	if zero.allowed("alice", "v") {
		t.Fatal("未注入 allowed 时必须 fail-closed（false）")
	}
}
