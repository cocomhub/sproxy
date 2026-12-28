// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// TestServeShareTransform_NilFileServiceNoPanicNoConsume 锁定未装配 files.Service 时
// ?transform= 不得 nil 解引用 panic，且 501 前不得消耗 max_downloads/one_time 额度
// （旧实现直接 s.fileService.ServeTransform，既 panic 又在 consume 之后 ⇒ 额度被烧）。
func TestServeShareTransform_NilFileServiceNoPanicNoConsume(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()
	tnt, err := storage.NewTenant("alice", root)
	if err != nil {
		t.Fatalf("NewTenant: %v", err)
	}
	if mkErr := os.MkdirAll(filepath.Join(dir, "user"), 0o755); mkErr != nil {
		t.Fatalf("mkdir: %v", mkErr)
	}
	if wrErr := os.WriteFile(filepath.Join(dir, "user", "f.txt"), []byte("payload"), 0o644); wrErr != nil {
		t.Fatalf("write: %v", wrErr)
	}
	st := NewStore(slog.New(slog.DiscardHandler))
	link, err := st.Create(Spec{Filename: "f.txt", TenantID: "alice", Rel: "user/f.txt", Owner: "alice", TTL: time.Hour, MaxDownloads: 1})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	svc := &Service{store: st, tenantFor: func(string) *storage.Tenant { return tnt }}

	req := httptest.NewRequest(http.MethodGet, "/s/"+link.Token+"?transform=thumb", nil)
	req.SetPathValue("token", link.Token)
	rec := httptest.NewRecorder()
	svc.HandleAccess(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("未装配 files.Service 的 transform 应 501, got %d body=%s", rec.Code, rec.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodGet, "/s/"+link.Token, nil)
	req2.SetPathValue("token", link.Token)
	rec2 := httptest.NewRecorder()
	svc.HandleAccess(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("501 不得消耗额度：随后正常下载应 200, got %d body=%s", rec2.Code, rec2.Body.String())
	}
	got, _ := io.ReadAll(rec2.Body)
	if string(got) != "payload" || !strings.EqualFold(rec2.Header().Get("Content-Type"), "application/octet-stream") {
		t.Fatalf("正常下载内容/类型异常: body=%q ct=%q", got, rec2.Header().Get("Content-Type"))
	}
}
