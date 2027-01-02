// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package fileops

// handlers_error_paths_test.go 补齐本轮发现的剩余分支：
//   - 剩余 4 个端点（Download / Stat / LocateByChecksum / LocateVolumes）的未装配 503；
//   - checksum 台账重建的**后台不可用分支**（`ErrChecksumStoreUnavailable` ⇒ 503 而非 500，
//     并留 Warn 日志 + 失败回包）；
//   - `logWarn` 的 nil 安全与输出。

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// TestDispatch_RemainingEndpoints503WhenUnwired 锁定余下 4 个端点未装配时同样 503（不 panic）。
func TestDispatch_RemainingEndpoints503WhenUnwired(t *testing.T) {
	t.Parallel()
	s := newUnwired()
	cases := []struct {
		name string
		fn   func(http.ResponseWriter, *http.Request)
	}{
		{"download", s.Download},
		{"stat", s.Stat},
		{"locateByChecksum", s.LocateByChecksum},
		{"locateVolumes", s.LocateVolumes},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			c.fn(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("未装配应 503，got %d（%s）", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "文件服务未装配") {
				t.Fatalf("503 响应应说明原因，got %q", rec.Body.String())
			}
		})
	}
}

// enabledMetaPolicy 是「meta 能力启用但无台账」的最小 FileMetaPolicy（只为触发
// ErrChecksumStoreUnavailable 分支；方法体都不会被调用到）。
type enabledMetaPolicy struct{}

func (enabledMetaPolicy) Enabled() bool { return true }
func (enabledMetaPolicy) WriteMeta(context.Context, string, *storage.Root, string, map[string]any) error {
	return nil
}
func (enabledMetaPolicy) VerifyDownload(context.Context, *storage.Root, string, files.SeekReadCloser) (files.SeekReadCloser, error) {
	return nil, nil
}
func (enabledMetaPolicy) ReadMetaRaw(context.Context, *storage.Root, string) ([]byte, error) {
	return nil, nil
}
func (enabledMetaPolicy) UpdateMetaExtra(context.Context, string, *storage.Root, string, map[string]any) error {
	return nil
}

// noTenantResolver 恒返回 (nil,false)（本用例不会真正用到租户，只为满足 files.New）。
type noTenantResolver struct{}

func (noTenantResolver) TenantFor(string) *storage.Tenant { return nil }

// TestChecksumRebuild_StoreUnavailableIs503 锁定「meta 启用但台账能力不可用」⇒ **503**
// （不是 500），回包说明失败、**不留成功审计**，并写一条 Warn 日志（logWarn）。
func TestChecksumRebuild_StoreUnavailableIs503(t *testing.T) {
	t.Parallel()
	svc, err := files.New(noTenantResolver{}, files.WithFileMeta(enabledMetaPolicy{}))
	if err != nil {
		t.Fatalf("files.New: %v", err)
	}
	var logBuf bytes.Buffer
	var audits int
	s := New(Deps{
		Files:  func() *files.Service { return svc },
		Logger: slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Audit: func(context.Context, string, string, string, string, string) {
			audits++
		},
	})
	rec := httptest.NewRecorder()
	s.HandleChecksumRebuild(rec, rebuildReq("alice", "", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("台账不可用应 503（不是 500），got %d（%s）", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "重建失败") {
		t.Fatalf("回包应说明重建失败，got %q", rec.Body.String())
	}
	if audits != 0 {
		t.Fatalf("失败路径不得留成功审计，got %d 条", audits)
	}
	if !strings.Contains(logBuf.String(), "checksum 台账重建失败") {
		t.Fatalf("失败必须留 Warn 日志（logWarn），got %q", logBuf.String())
	}
}

// TestLogWarn_NilSafe 锁定 logWarn 的三态：nil 接收者 / 无 Logger（均静默不 panic）/ 有 Logger（输出）。
func TestLogWarn_NilSafe(t *testing.T) {
	t.Parallel()
	var nilSvc *Service
	nilSvc.logWarn("msg", "alice", context.Canceled) // 不 panic
	New(Deps{}).logWarn("msg", "alice", context.Canceled)

	var buf bytes.Buffer
	New(Deps{Logger: slog.New(slog.NewTextHandler(&buf, nil))}).logWarn("台账重建失败", "bob", context.DeadlineExceeded)
	out := buf.String()
	if !strings.Contains(out, "台账重建失败") || !strings.Contains(out, "bob") || !strings.Contains(out, "deadline") {
		t.Fatalf("日志应含消息/owner/错误，got %q", out)
	}
}
