// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalsource

// resolve_handler_test.go 覆盖通用 URL 解析 HTTP 面（`GET /api/resolve`，此前 0%）与
// 外部卷候选的 ACL 过滤（`ExternalCandidates` 11.8%）。
//
// 关键契约（「错了不报错」类）：
//   - 解析接口未装配 ⇒ **503**（不 404/200）；
//   - url 空 ⇒ 400；解析失败 ⇒ **502**（上游资源问题，带原因）；
//   - **绝不回 200 + `null`**：`ResolveURL` 返回 (nil,nil) 必须 fail-closed 成 502
//     （旧实现会 200+`null`，客户端 decode 不报错 ⇒ 「成功但字段全空」，故障被掩盖）；
//   - **`ExternalCandidates` 的 ACL**：显式 `?volume=` 也要 `v.Authorize(owner)` 且该卷是
//     外部卷（无后端/未授权 ⇒ 空，404 不泄卷存在性）；无显式卷只返回「已授权 + 外部」的卷。

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/downloader"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// fakeURLResolver 是 URLResolver 替身（可注入结果/错误）。
type fakeURLResolver struct {
	info *downloader.ResolveInfo
	err  error
}

func (f fakeURLResolver) ResolveURL(context.Context, string) (*downloader.ResolveInfo, error) {
	return f.info, f.err
}

// resolveReq 构造 /api/resolve 请求。
func resolveReq(q string) *http.Request {
	return httptest.NewRequest(http.MethodGet, "/api/resolve"+q, nil)
}

// TestHandleResolve_StateMatrix 覆盖 503/400/502/200 与「绝不出 200+null」。
func TestHandleResolve_StateMatrix(t *testing.T) {
	t.Parallel()

	// 1. 未装配解析能力 ⇒ 503。
	rec := httptest.NewRecorder()
	New(Deps{}).HandleResolve(rec, resolveReq("?url=x"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("未装配 URL 解析应 503，got %d（%s）", rec.Code, rec.Body.String())
	}

	// 2. url 空（含纯空白）⇒ 400。
	s := New(Deps{URLResolver: func() URLResolver { return fakeURLResolver{} }})
	for _, q := range []string{"", "?url=", "?url=%20%20"} {
		rec = httptest.NewRecorder()
		s.HandleResolve(rec, resolveReq(q))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("q=%q：空 url 应 400，got %d", q, rec.Code)
		}
	}

	// 3. 解析报错 ⇒ 502 且透出原因。
	sErr := New(Deps{URLResolver: func() URLResolver {
		return fakeURLResolver{err: errors.New("分享不存在")}
	}})
	rec = httptest.NewRecorder()
	sErr.HandleResolve(rec, resolveReq("?url=https://example.com/s/1"))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("解析失败应 502，got %d", rec.Code)
	}
	if !jsonHasError(rec.Body.Bytes(), "分享不存在") {
		t.Fatalf("502 应透出原因，got %s", rec.Body.String())
	}

	// 4. **返回 nil 载荷 ⇒ 502**（绝不 200+null）。
	sNil := New(Deps{URLResolver: func() URLResolver { return fakeURLResolver{info: nil} }})
	rec = httptest.NewRecorder()
	sNil.HandleResolve(rec, resolveReq("?url=https://example.com/s/1"))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("nil 载荷必须 fail-closed 成 502（不得 200+null），got %d（%s）", rec.Code, rec.Body.String())
	}
	if jsonHasError(rec.Body.Bytes(), "空载荷") == false {
		t.Fatalf("502 文案应说明空载荷，got %s", rec.Body.String())
	}

	// 5. 正常载荷 ⇒ 200 + 原样字段。
	info := &downloader.ResolveInfo{URL: "https://example.com/s/1", Kind: "example_share", Filename: "a.bin", Size: 7}
	sOK := New(Deps{URLResolver: func() URLResolver { return fakeURLResolver{info: info} }})
	rec = httptest.NewRecorder()
	sOK.HandleResolve(rec, resolveReq("?url=https://example.com/s/1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("成功应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	var got downloader.ResolveInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("回包 JSON: %v", err)
	}
	if got.Kind != "example_share" || got.Filename != "a.bin" || got.Size != 7 {
		t.Fatalf("回包字段不符：%+v", got)
	}
}

// jsonHasError 报告 JSON 对象的 error 字段是否含指定子串。
func jsonHasError(body []byte, sub string) bool {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return false
	}
	msg, _ := m["error"].(string)
	return msg != "" && (sub == "" || contains(msg, sub))
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// fakeExtBackend 是只暴露 FS 的外部卷后端。
type fakeExtBackend struct{ fs syncpkg.FS }

func (b fakeExtBackend) FS() syncpkg.FS { return b.fs }
func (b fakeExtBackend) Close() error   { return nil }

// TestExternalCandidates_ACL：显式卷与全视图两条分支都只返回「已授权 + 外部」的卷。
func TestExternalCandidates_ACL(t *testing.T) {
	t.Parallel()
	fsLocal := syncpkg.NewLocalFS(t.TempDir(), nil)
	vols := []volume.Volume{
		{Name: "ext-ok", Type: "s3"}, // 外部 + 默认 ACL（开放）
		{Name: "ext-deny", Type: "s3", ACL: volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"bob": {}}}}, // 只授权 bob
		{Name: "local-only", Type: volume.TypeLocal}, // 非外部（无后端）
	}
	set := registry.NewSet(vols, nil, map[string]registry.ExternalBackend{
		"ext-ok":   fakeExtBackend{fs: fsLocal},
		"ext-deny": fakeExtBackend{fs: fsLocal},
	}, nil, "local-only")
	t.Cleanup(func() { _ = set.Close() })

	s := New(Deps{
		VolSet: func() *registry.Set { return set },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	r := httptest.NewRequest(http.MethodGet, "/download?filename=a.bin", nil)

	// 全视图：只返回 ext-ok（ext-deny 未授权、local-only 无后端）。
	got := s.ExternalCandidates(r, "alice", "")
	if len(got) != 1 || got[0].Name != "ext-ok" {
		t.Fatalf("全视图应只返回已授权的外部卷 ext-ok，got %v", got)
	}

	// 显式卷：授权外部卷命中；未授权/非外部/不存在 ⇒ 空（404 不泄存在性）。
	cases := []struct {
		name string
		vol  string
		want int
	}{
		{"显式已授权外部卷", "ext-ok", 1},
		{"显式未授权外部卷", "ext-deny", 0},
		{"显式非外部卷", "local-only", 0},
		{"显式不存在卷", "ghost", 0},
	}
	for _, c := range cases {
		if g := s.ExternalCandidates(r, "alice", c.vol); len(g) != c.want {
			t.Fatalf("%s：应返回 %d 个候选，got %v", c.name, c.want, g)
		}
	}

	// 未装配卷集 ⇒ nil（不 panic）。
	if g := New(Deps{}).ExternalCandidates(r, "alice", ""); len(g) != 0 {
		t.Fatalf("未装配卷集应返回空，got %v", g)
	}
}
