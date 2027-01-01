// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backends_test

// presign_gaps_test.go 补 `PresignHandler` / `PresignCompleteHandler` 的剩余分支：
//
//   - Presigner 返回 `ErrUnsupported` ⇒ 405（不是 500）；其它签名错误 ⇒ 500 带原文；
//     两者都要留 error 审计（失败审计按最终状态码统一补）；
//   - complete：**已配置卷但 ACL 拒绝** ⇒ 403；**已配置卷但文件服务未装配** ⇒ 503
//     （不得对 nil `*files.Service` 调方法 → panic）；裸后端 `FS()==nil` ⇒ 500。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/backends"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// errPresignBackend 可配置 `PresignedURL` 的返回错误（用于 405/500 分支）。
type errPresignBackend struct{ err error }

func (b *errPresignBackend) FS() syncpkg.FS { return nil }
func (b *errPresignBackend) Close() error   { return nil }
func (b *errPresignBackend) PresignedURL(context.Context, string, string, int64) (string, error) {
	return "", b.err
}

var (
	presignGapsOnce     sync.Once
	presignUnsupType    = "backends-presign-gaps-unsupported"
	presignErrType      = "backends-presign-gaps-err"
	presignGapsTestType = "backends-presign-gaps-vol"
)

func registerPresignGapTypes(t *testing.T) {
	t.Helper()
	presignGapsOnce.Do(func() {
		registry.RegisterBackend(presignUnsupType, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
			return &errPresignBackend{err: syncpkg.ErrUnsupported}, nil
		})
		registry.RegisterBackend(presignErrType, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
			return &errPresignBackend{err: errors.New("kms down")}, nil
		})
		registry.RegisterBackend(presignGapsTestType, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
			return &plainTestBackend{}, nil
		})
	})
}

// presignGapMux 构造只挂两个 presign 端点的 mux，并收集审计行。
func presignGapMux(t *testing.T, typ string, set *registry.Set) (*http.ServeMux, *[]string) {
	t.Helper()
	var audits []string
	svc := backends.New(backends.Deps{
		VolSet: func() *registry.Set { return set },
		Audit: func(_ context.Context, action, objectType, object, result, detail string) {
			audits = append(audits, action+"|"+result+"|"+object)
		},
	})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/backends/{type}/presign", svc.PresignHandler)
	mux.HandleFunc("POST /api/backends/{type}/presign/complete", svc.PresignCompleteHandler)
	_ = typ
	return mux, &audits
}

// TestPresignHandler_PresignURLErrors：后端签发出 `ErrUnsupported` ⇒ 405；其它错误 ⇒ 500 带原文。
func TestPresignHandler_PresignURLErrors(t *testing.T) {
	t.Parallel()
	registerPresignGapTypes(t)

	post := func(t *testing.T, typ, query string) (int, string, []string) {
		t.Helper()
		mux, audits := presignGapMux(t, typ, nil)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/backends/"+typ+"/presign?"+query, nil)
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String(), *audits
	}

	// ErrUnsupported ⇒ 405（能力缺口，不是内部错误），并留 error 审计。
	code, body, audits := post(t, presignUnsupType, "path=a.txt&method=GET")
	if code != http.StatusMethodNotAllowed || !strings.Contains(body, "不支持预签名直传") {
		t.Fatalf("ErrUnsupported 应 405 + 文案，got %d %s", code, body)
	}
	if len(audits) != 1 || !strings.HasPrefix(audits[0], "backend_presign|error|") {
		t.Fatalf("失败应补 error 审计，got %v", audits)
	}

	// 其它签名错误 ⇒ 500 带原文，且同样留 error 审计。
	code, body, audits = post(t, presignErrType, "path=a.txt&method=GET")
	if code != http.StatusInternalServerError || !strings.Contains(body, "预签名失败: kms down") {
		t.Fatalf("签名错误应 500 + 原文，got %d %s", code, body)
	}
	if len(audits) != 1 || !strings.HasPrefix(audits[0], "backend_presign|error|") {
		t.Fatalf("签名错误应补 error 审计，got %v", audits)
	}
}

// TestPresignComplete_VolumeACLDeniedIs403：类型有已配置卷但 ACL 拒绝该 owner ⇒ 403。
func TestPresignComplete_VolumeACLDeniedIs403(t *testing.T) {
	t.Parallel()
	registerPresignGapTypes(t)
	set := registry.NewSet([]volume.Volume{{
		Name: "v1", Type: presignGapsTestType,
		ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"alice": {}}},
	}}, nil, nil, nil, "v1")
	t.Cleanup(func() { _ = set.Close() })
	mux, audits := presignGapMux(t, presignGapsTestType, set)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost,
		"/api/backends/"+presignGapsTestType+"/presign/complete?path=a.txt&size=1&sha256="+strings.Repeat("a", 64), nil)
	req = req.WithContext(authn.WithActor(req.Context(), "bob"))
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("ACL 拒绝应 403，got %d（%s）", rec.Code, rec.Body.String())
	}
	if len(*audits) != 1 || !strings.HasPrefix((*audits)[0], "backend_presign_complete|error|") {
		t.Fatalf("失败应补 error 审计，got %v", *audits)
	}
}

// TestPresignComplete_MatchedVolumeWithoutFileServiceIs503：已配置卷命中但文件服务未装配
// ⇒ 503（不得对 nil *files.Service 调方法 panic）。
func TestPresignComplete_MatchedVolumeWithoutFileServiceIs503(t *testing.T) {
	t.Parallel()
	registerPresignGapTypes(t)
	set := registry.NewSet([]volume.Volume{{Name: "v1", Type: presignGapsTestType}}, nil, nil, nil, "v1")
	t.Cleanup(func() { _ = set.Close() })
	mux, _ := presignGapMux(t, presignGapsTestType, set)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost,
		"/api/backends/"+presignGapsTestType+"/presign/complete?path=a.txt&size=1&sha256="+strings.Repeat("a", 64), nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "文件服务未装配") {
		t.Fatalf("文件服务未装配应 503 + 文案，got %d（%s）", rec.Code, rec.Body.String())
	}
}

// nilFSBackend 的 FS() 返回 nil（bare 后端 + 无文件视图）。
type nilFSBackend struct{}

func (nilFSBackend) FS() syncpkg.FS { return nil }
func (nilFSBackend) Close() error   { return nil }

// TestPresignComplete_BareBackendNilFSIs500：裸后端 FS()==nil ⇒ 500「后端无文件视图」。
func TestPresignComplete_BareBackendNilFSIs500(t *testing.T) {
	t.Parallel()
	const typ = "backends-presign-gaps-nilfs"
	registry.RegisterBackend(typ, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
		return nilFSBackend{}, nil
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })
	mux, _ := presignGapMux(t, typ, nil)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost,
		"/api/backends/"+typ+"/presign/complete?path=a.txt&size=1&sha256="+strings.Repeat("a", 64), nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "后端无文件视图") {
		t.Fatalf("FS 缺失应 500 + 文案，got %d（%s）", rec.Code, rec.Body.String())
	}
}
