// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backends_test

// presign_test.go —— 后端预签名端点的**领域归属测试**。
//
// 迁移自装配根遗留文件 `pkg/server/backends_presign_test.go`（2026-12-11）：这些用例只经
// `h.ensureBackendsService()` 取到本包 `Service` 再断言 `PresignHandler` 的行为，**没有断言
// 任何装配逻辑**（判据 27：测试归属看它断言的是谁的实现）⇒ 应随领域包走。
//
// 覆盖：type 已注册且支持 Presigner → 200 + 签名 URL（路径收敛到调用者 owner 键空间）；
// type 未注册 → 404；后端不支持 Presigner → 405。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/backends"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

const (
	presignTestType = "backends-presign-test"
	plainTestType   = "backends-plain-test"
)

// presignTestBackend 支持 Presigner（预签名直传）。
type presignTestBackend struct{}

func (presignTestBackend) FS() syncpkg.FS { return nil }
func (presignTestBackend) Close() error   { return nil }
func (presignTestBackend) PresignedURL(_ context.Context, path, method string, _ int64) (string, error) {
	return "https://mock.s3/" + method + "/" + path, nil
}

// plainTestBackend 是**不支持** Presigner 的后端（用于 405 分支）。
type plainTestBackend struct{}

func (plainTestBackend) FS() syncpkg.FS { return nil }
func (plainTestBackend) Close() error   { return nil }

// presignHandler 构造只挂 presign 路由的 mux（PathValue("type") 由 mux 填充）。
func presignHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/backends/{type}/presign", backends.New(backends.Deps{}).PresignHandler)
	return mux
}

// TestPresignHandler_Success 已注册且支持 Presigner ⇒ 200 + 签名 URL。
//
// **关键断言**：预签名路径由服务端收敛到调用者 owner 键空间（`<owner>/user/<rel>`），
// 后端键空间恒为 `Location.FSPath` 形态 —— 未认证请求归一为 `anonymous`。
func TestPresignHandler_Success(t *testing.T) {
	t.Parallel()
	registry.RegisterBackend(presignTestType, func(_ context.Context, v volume.Volume) (registry.ExternalBackend, error) {
		return &presignTestBackend{}, nil
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(presignTestType) })

	req := httptest.NewRequest(http.MethodPost, "/api/backends/"+presignTestType+"/presign?path=dir/a.txt&method=PUT", nil)
	rec := httptest.NewRecorder()
	presignHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200（body=%s）", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "https://mock.s3/PUT/anonymous/user/dir/a.txt") {
		t.Fatalf("响应缺 owner 收敛后的签名 URL: %s", body)
	}
}

// TestPresignHandler_NotFound 未注册的后端类型 ⇒ 404。
func TestPresignHandler_NotFound(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "/api/backends/no-such-type/presign?path=a.txt&method=PUT", nil)
	rec := httptest.NewRecorder()
	presignHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

// TestPresignHandler_Unsupported 后端不支持 Presigner ⇒ 405。
func TestPresignHandler_Unsupported(t *testing.T) {
	t.Parallel()
	registry.RegisterBackend(plainTestType, func(_ context.Context, v volume.Volume) (registry.ExternalBackend, error) {
		return &plainTestBackend{}, nil // 无 PresignedURL 方法
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(plainTestType) })

	req := httptest.NewRequest(http.MethodPost, "/api/backends/"+plainTestType+"/presign?path=a.txt&method=PUT", nil)
	rec := httptest.NewRecorder()
	presignHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}
