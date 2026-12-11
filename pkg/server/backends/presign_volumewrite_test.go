// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backends_test

// presign_volumewrite_test.go —— 「**卷上 PUT 直传默认禁**」不变式（#44① (b)）。
//
// 迁移自装配根遗留文件 `pkg/server/backends_presign_volumewrite_test.go`（2026-12-11）：
// 三个用例只经 `h.ensureBackendsService()` 取本包 `Service`，断言的是**本包**
// `PresignHandler` 的守卫判据（判据 27）⇒ 随领域包走。
//
// 缺口背景：`POST /api/backends/{type}/presign?method=PUT` 返回签名 URL 后客户端**直传对象
// 存储**，服务端看不到那次写；`.../presign/complete` 只是事后登记 ⇒ 客户端可以 PUT 后不调
// complete，在卷内留下**未记账对象**（配额永不收敛、无 sidecar/台账）。
// ⇒ 卷上**默认禁** PUT 直传，需按卷显式开 `extra.allow_presign: true`；GET（读）不受限。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/backends"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// presignVolTestType 是本文件**自有**的后端类型（`RegisterBackend` 对重复注册 panic，
// 并行用例各注册一次会互相炸 ⇒ 用独立类型 + sync.Once）。
const presignVolTestType = "backends-presign-vol-test"

var presignVolTestOnce sync.Once

// presignVolWriteSet 构造只含一个卷（type=presignVolTestType）的卷集。
func presignVolWriteSet(extra map[string]any) *registry.Set {
	return registry.NewSet(
		[]volume.Volume{{Name: "v1", Type: presignVolTestType, Extra: extra}},
		nil, nil, nil, "v1",
	)
}

// presignVolWriteMux 构造只挂 presign 端点的 mux（含卷集注入）。
func presignVolWriteMux(t *testing.T, extra map[string]any) *http.ServeMux {
	t.Helper()
	presignVolTestOnce.Do(func() {
		registry.RegisterBackend(presignVolTestType, func(_ context.Context, v volume.Volume) (registry.ExternalBackend, error) {
			return &presignTestBackend{}, nil
		})
	})

	set := presignVolWriteSet(extra)
	svc := backends.New(backends.Deps{VolSet: func() *registry.Set { return set }})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/backends/{type}/presign", svc.PresignHandler)
	return mux
}

// TestPresignHandler_VolumePutDeniedByDefault 卷上 PUT 直传**默认拒绝**（未开 allow_presign）。
func TestPresignHandler_VolumePutDeniedByDefault(t *testing.T) {
	t.Parallel()
	mux := presignVolWriteMux(t, nil)

	req := httptest.NewRequest(http.MethodPost, "/api/backends/"+presignVolTestType+"/presign?path=dir/a.txt&method=PUT", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("卷上 PUT 直传默认必须 403（否则会签发 URL ⇒ 可绕过配额记账），得到 %d", rec.Code)
	}
}

// TestPresignHandler_VolumePutAllowedWithOptIn 显式开 allow_presign ⇒ 放行（默认禁 + 显式豁免）。
func TestPresignHandler_VolumePutAllowedWithOptIn(t *testing.T) {
	t.Parallel()
	mux := presignVolWriteMux(t, map[string]any{"allow_presign": true})

	req := httptest.NewRequest(http.MethodPost, "/api/backends/"+presignVolTestType+"/presign?path=dir/a.txt&method=PUT", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("显式开启后应放行，得到 %d（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestPresignHandler_VolumeGetUnaffected **对照组**：GET（读）不受本守卫影响 —— 本条只针对
// 「服务端看不到的写」；若 GET 也被拒，说明守卫判据选错了位置（丧失区分力）。
func TestPresignHandler_VolumeGetUnaffected(t *testing.T) {
	t.Parallel()
	mux := presignVolWriteMux(t, nil)

	req := httptest.NewRequest(http.MethodPost, "/api/backends/"+presignVolTestType+"/presign?path=dir/a.txt&method=GET", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET 读路径不应受写守卫影响，得到 %d", rec.Code)
	}
}
