// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backends_test

// presign_complete_test.go 覆盖直传**登记闸门**（`PresignCompleteHandler` /
// `backendPresignCompleteCore` 此前 0%）。
//
// 这是「presign 不是配额旁路」的唯一收口点（2026-10-14 P0）：客户端直传对象存储后必须
// 回来登记 size + sha256，否则对象对 owner 配额与卷容量池完全不可见（且无 sidecar/台账）。
// 判据：
//   - **未注册类型 → 404**，且必须**先于**参数校验（契约：404 不被 400 抢先）；
//   - path 非法/越权 → 403；
//   - size 缺失/非法、sha256 非法、meta-extra 非法 → 400（**不静默跳过登记**）；
//   - 无已配置卷（裸后端）→ 存在性确认：`Stat` 契约为「不存在返回 (nil,nil)」，因此
//     **必须判 e == nil**（旧实现只看 err==nil ⇒ 对象不存在也回 200 = 假确认）；
//   - 失败必须补审计（presign 是用服务端凭据换直传 URL 的高危面）。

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

// completeTypeFor 返回**每个用例独有**的后端类型名。
//
// 为什么不用单个类型 + `sync.Once`：`RegisterBackend` 的工厂是**一次性注册**的，闭包会
// 捕获首个用例的 FS ⇒ 后续用例拿到的是别的用例的对象表（实测：对象存在仍 404）。
const completeTypePrefix = "backends-complete-"

// completeFS 在任意 FS 上覆盖 `Stat`：`objects` 决定命中与否
// （不存在返回 (nil,nil)，与全仓 Stat 契约一致）。**嵌入接口**而非逐方法重写。
type completeFS struct {
	syncpkg.FS
	objects map[string]bool
}

func (f *completeFS) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	if !f.objects[p] {
		return nil, nil // 全仓 Stat 契约：不存在 ⇒ (nil, nil)
	}
	return &syncpkg.Entry{Name: p, Path: p, Size: 1}, nil
}

// completeBackend 暴露 completeFS（不实现 Presigner：本文件只测登记）。
type completeBackend struct{ fs *completeFS }

func (b *completeBackend) FS() syncpkg.FS { return b.fs }
func (b *completeBackend) Close() error   { return nil }

// newCompleteMux 构造只挂 complete 端点的 mux（无卷集 ⇒ 走「裸后端存在性确认」分支）。
// 返回 (mux, 该用例专属的后端类型名)。
func newCompleteMux(t *testing.T, objects map[string]bool, audit *[]string) (*http.ServeMux, string) {
	t.Helper()
	fs := &completeFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), objects: objects}
	typ := completeTypePrefix + strings.NewReplacer("/", "-", "_", "-", " ", "-").Replace(t.Name())
	registry.RegisterBackend(typ, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
		return &completeBackend{fs: fs}, nil
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })
	svc := backends.New(backends.Deps{
		Audit: func(_ context.Context, action, objectType, object, result, detail string) {
			if audit != nil {
				*audit = append(*audit, action+"|"+result+"|"+object)
			}
		},
	})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/backends/{type}/presign/complete", svc.PresignCompleteHandler)
	return mux, typ
}

// postComplete 发一次 complete 请求（query 直接拼在 URL 上）。
func postComplete(t *testing.T, mux *http.ServeMux, typ, query string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/backends/"+typ+"/presign/complete?"+query, nil)
	mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// TestPresignComplete_UnregisteredTypeIs404：未注册类型 ⇒ 404，且**先于**参数校验。
func TestPresignComplete_UnregisteredTypeIs404(t *testing.T) {
	t.Parallel()
	mux, _ := newCompleteMux(t, nil, nil) // 类型名不重要：本用例查的是「未注册类型」
	// 故意不带 size/sha256：若参数校验抢先，就会得到 400。
	code, body := postComplete(t, mux, "no-such-backend-type", "path=a.txt")
	if code != http.StatusNotFound {
		t.Fatalf("未注册类型应 404（不得被 400 抢先），got %d（%s）", code, body)
	}
	if !strings.Contains(body, "未注册") {
		t.Fatalf("文案应点明未注册，got %s", body)
	}
}

// TestPresignComplete_RejectsBadPath：路径非法（穿越/内部桶）⇒ 403。
func TestPresignComplete_RejectsBadPath(t *testing.T) {
	t.Parallel()
	mux, typ := newCompleteMux(t, nil, nil)
	for _, p := range []string{"../escape.txt", "meta/manifest.json"} {
		code, body := postComplete(t, mux, typ, "path="+p+"&size=1&sha256="+strings.Repeat("a", 64))
		if code != http.StatusForbidden {
			t.Fatalf("path=%q 应 403，got %d（%s）", p, code, body)
		}
	}
}

// TestPresignComplete_RequiresSizeAndSHA256：缺 size / sha256 非法 ⇒ 400（不得静默跳过登记）。
func TestPresignComplete_RequiresSizeAndSHA256(t *testing.T) {
	t.Parallel()
	mux, typ := newCompleteMux(t, map[string]bool{"anonymous/user/a.txt": true}, nil)
	sha := strings.Repeat("a", 64)
	cases := []struct{ name, query string }{
		{"缺 size", "path=a.txt&sha256=" + sha},
		{"size 负数", "path=a.txt&size=-1&sha256=" + sha},
		{"size 非数字", "path=a.txt&size=x&sha256=" + sha},
		{"缺 sha256", "path=a.txt&size=1"},
		{"sha256 太短", "path=a.txt&size=1&sha256=abc"},
		{"sha256 非十六进制", "path=a.txt&size=1&sha256=" + strings.Repeat("z", 64)},
	}
	for _, tc := range cases {
		code, body := postComplete(t, mux, typ, tc.query)
		if code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，got %d（%s）", tc.name, code, body)
		}
	}
}

// TestPresignComplete_MissingObjectIs404：无卷分支下对象不存在 ⇒ 404（`Stat` 返回 (nil,nil)
// 也必须判 —— 旧实现只看 err==nil 会假确认 200）。
func TestPresignComplete_MissingObjectIs404(t *testing.T) {
	t.Parallel()
	mux, typ := newCompleteMux(t, map[string]bool{}, nil)
	code, body := postComplete(t, mux, typ,
		"path=a.txt&size=1&sha256="+strings.Repeat("a", 64))
	if code != http.StatusNotFound {
		t.Fatalf("对象不存在应 404（不得假确认 200），got %d（%s）", code, body)
	}
}

// TestPresignComplete_ExistingObjectRegisters：对象存在 ⇒ 200 registered + 成功审计。
func TestPresignComplete_ExistingObjectRegisters(t *testing.T) {
	t.Parallel()
	var audits []string
	mux, typ := newCompleteMux(t, map[string]bool{"anonymous/user/a.txt": true}, &audits)
	code, body := postComplete(t, mux, typ,
		"path=a.txt&size=1&sha256="+strings.Repeat("a", 64))
	if code != http.StatusOK {
		t.Fatalf("对象存在应 200，got %d（%s）", code, body)
	}
	if !strings.Contains(body, "registered") {
		t.Fatalf("回包应含 registered，got %s", body)
	}
	if len(audits) != 1 || !strings.Contains(audits[0], "success") {
		t.Fatalf("成功必须留一条 success 审计，got %v", audits)
	}
}

// TestPresignComplete_FailureIsAudited：失败（≥400）必须补审计（高危面留痕）。
func TestPresignComplete_FailureIsAudited(t *testing.T) {
	t.Parallel()
	var audits []string
	mux, typ := newCompleteMux(t, map[string]bool{}, &audits)
	code, _ := postComplete(t, mux, typ,
		"path=a.txt&size=1&sha256="+strings.Repeat("a", 64))
	if code != http.StatusNotFound {
		t.Fatalf("前置失败：应 404，got %d", code)
	}
	if len(audits) != 1 || !strings.Contains(audits[0], "error") {
		t.Fatalf("失败必须补 error 审计，got %v", audits)
	}
}
