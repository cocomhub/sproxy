// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/server/sourceview"
	"github.com/cocomhub/sproxy/pkg/storage"
)

type shareTestTenantResolver struct{ tnt *storage.Tenant }

func (r shareTestTenantResolver) TenantFor(string) *storage.Tenant { return r.tnt }

// TestServeShareTransform_OpenFailureDoesNotConsumeQuota 锁定派生内容打开源失败（旧实现
// 先 consumeAccess 再 files.ServeTransform → OpenPath 失败返回 false）不得消耗额度，
// 且应回 500 文件读取失败（而非误导的 501 仅支持本地卷）。
func TestServeShareTransform_OpenFailureDoesNotConsumeQuota(t *testing.T) {
	t.Parallel()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	tnt, terr := storage.NewTenant("alice", root)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}
	logger := slog.New(slog.DiscardHandler)
	fsvc, ferr := files.New(shareTestTenantResolver{tnt: tnt}, files.WithLogger(func() *slog.Logger { return logger }))
	if ferr != nil {
		t.Fatalf("files.New: %v", ferr)
	}
	st := NewStore(logger)
	link, cerr := st.Create(Spec{
		Filename: "f.txt", TenantID: "alice", Rel: "user/f.txt", Volume: "v", Owner: "alice",
		TTL: time.Hour, MaxDownloads: 1,
	})
	if cerr != nil {
		t.Fatalf("Create: %v", cerr)
	}
	// 创建租户 user 目录但**不创建** f.txt ⇒ downloadPath 通过（Tenant 有效），OpenPath 必失败。
	if mkerr := root.MkdirAll("alice/user", 0o755); mkerr != nil {
		t.Fatalf("MkdirAll: %v", mkerr)
	}
	svc := &Service{
		store:       st,
		tenantFor:   func(string) *storage.Tenant { return tnt },
		fileService: fsvc,
		logger:      logger,
	}
	src := &sourceview.Source{Volume: "v", TenantID: "alice", Rel: "user/f.txt", Local: root, Size: 5}
	req := httptest.NewRequest(http.MethodGet, "/s/"+link.Token+"?transform=thumb", nil)
	rec := httptest.NewRecorder()

	svc.serveShareTransform(rec, req, link.Token, src, link)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("打开源失败应 500（不是 501 仅本地卷/不得消费后 501）, got %d body=%s", rec.Code, rec.Body.String())
	}
	if got := st.Peek(link.Token); got == nil || got.Downloads != 0 {
		t.Fatalf("打开源失败不得消费访问额度: %+v", got)
	}
}
