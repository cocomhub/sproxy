// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalsource

// state_selection_test.go 覆盖下载「A/B/C 态」选择（`externalStateFor` 此前 0%）。
//
// 这是**完整性承诺**的执行点，选错态不会报错但会静默削弱承诺：
//   - 默认（服务端校验开启）的普通外部卷**不得**下发 302 直链 —— 客户端会绕过
//     `VerifyReadSeeker` 直接从后端取字节，服务端「读到的字节已校验」承诺失效；
//   - 只有 ① 显式 `trusted_volume.skip_verify`（可观测地放弃校验）或 ② **出口卷**
//     （302 指向出口节点自身，校验在出口侧完成）才允许直链；
//   - 私密卷 / 强制转发（`egress_forward=1`）恒走服务端转发；
//   - 直链不可得时必须**回落**服务端转发，绝不半截 302。

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/clustercred"
	"github.com/cocomhub/sproxy/pkg/files"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// directFS 在任意 FS 上叠加可选能力 `DirectURL`（返回给定 URL / ok / err）。
type directFS struct {
	syncpkg.FS
	url string
	ok  bool
	err error
}

func (f *directFS) DirectURL(context.Context, string) (string, bool, error) {
	return f.url, f.ok, f.err
}

// newStateFixture 构造只注入「校验开关 / 私密判定」的 Service（其余用默认）。
func newStateFixture(t *testing.T, verifySkipped bool, private bool) *Service {
	t.Helper()
	return New(Deps{
		VerifySkipped:   func() bool { return verifySkipped },
		IsPrivateVolume: func(volume.Volume) bool { return private },
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

// callState 驱动 externalStateFor（非导出，同包可直接调用）。
func callState(s *Service, v volume.Volume, forceForward bool, fsys syncpkg.FS) *files.DownloadPath {
	r := httptest.NewRequest(http.MethodGet, "/download?filename=a.bin", nil)
	e := &syncpkg.Entry{Name: "a.bin", Size: 3}
	return s.externalStateFor(v, forceForward, fsys, r, "alice/user/a.bin", "a.bin",
		NewExternalSource(fsys, "alice/user/a.bin", e, false))
}

// TestExternalStateFor_VerifyOnSuppressesDirectLink：默认（校验开启）⇒ 服务端转发，
// 即使后端支持直链也**不得**下发 302（否则绕过完整性校验）。
func TestExternalStateFor_VerifyOnSuppressesDirectLink(t *testing.T) {
	t.Parallel()
	s := newStateFixture(t, false, false)
	fsys := &directFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), url: "https://cdn.example.com/a.bin", ok: true}

	p := callState(s, volume.Volume{Name: "ext", Type: "s3"}, false, fsys)
	if p == nil {
		t.Fatal("应返回转发路径（不得 nil）")
	}
	if p.RedirectURL != "" {
		t.Fatalf("校验开启时不得下发直链（会绕过 VerifyReadSeeker），got %q", p.RedirectURL)
	}
	if p.Rel != "alice/user/a.bin" || p.Filename != "a.bin" || p.VolumeName != "ext" {
		t.Fatalf("转发路径字段不对: %+v", p)
	}
	// 抑制必须可观测（每卷一次）。
	if _, loaded := s.directLinkWarned.Load("ext"); !loaded {
		t.Fatal("抑制直链必须记录告警（禁静默降级）")
	}
	// 重复调用不再重复告警（LoadOrStore 已置位）。
	_ = callState(s, volume.Volume{Name: "ext", Type: "s3"}, false, fsys)
}

// TestExternalStateFor_SkipVerifyAllowsDirectLink：显式放弃校验 ⇒ 允许 302。
func TestExternalStateFor_SkipVerifyAllowsDirectLink(t *testing.T) {
	t.Parallel()
	s := newStateFixture(t, true, false)
	fsys := &directFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), url: "https://cdn.example.com/a.bin", ok: true}

	p := callState(s, volume.Volume{Name: "ext", Type: "s3"}, false, fsys)
	if p.RedirectURL != "https://cdn.example.com/a.bin" {
		t.Fatalf("skip_verify 时允许直链，got %q", p.RedirectURL)
	}
}

// TestExternalStateFor_EgressAllowsDirectLink：出口卷即使校验开启也允许 302
// （302 指向出口节点自身，校验在出口侧完成）。
func TestExternalStateFor_EgressAllowsDirectLink(t *testing.T) {
	t.Parallel()
	s := newStateFixture(t, false, false)
	fsys := &directFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), url: "https://egress.example.com/a.bin", ok: true}

	p := callState(s, volume.Volume{Name: "eg", Type: clustercred.TypeEgress}, false, fsys)
	if p.RedirectURL != "https://egress.example.com/a.bin" {
		t.Fatalf("出口卷允许直链（校验在出口侧），got %q", p.RedirectURL)
	}
}

// TestExternalStateFor_PrivateOrForceForwardAlwaysForwards：私密卷 / 强制转发 ⇒ 恒转发。
func TestExternalStateFor_PrivateOrForceForwardAlwaysForwards(t *testing.T) {
	t.Parallel()
	fsys := &directFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil), url: "https://cdn.example.com/a.bin", ok: true}

	// 私密卷（即使 skip_verify 允许直链）。
	sPrivate := newStateFixture(t, true, true)
	if p := callState(sPrivate, volume.Volume{Name: "priv", Type: "s3"}, false, fsys); p.RedirectURL != "" {
		t.Fatalf("私密卷必须服务端转发，got %q", p.RedirectURL)
	}
	// 强制转发（egress_forward=1）。
	sOpen := newStateFixture(t, true, false)
	if p := callState(sOpen, volume.Volume{Name: "ext", Type: "s3"}, true, fsys); p.RedirectURL != "" {
		t.Fatalf("forceForward 必须服务端转发，got %q", p.RedirectURL)
	}
}

// TestExternalStateFor_DirectUnavailableFallsBack：直链不可得 ⇒ 回落转发（绝不半截 302）。
func TestExternalStateFor_DirectUnavailableFallsBack(t *testing.T) {
	t.Parallel()
	s := newStateFixture(t, true, false)
	base := syncpkg.NewLocalFS(t.TempDir(), nil)
	cases := []struct {
		name string
		fsys syncpkg.FS
	}{
		{"不支持直链能力", base},
		{"能力返回 ok=false", &directFS{FS: base}},
		{"能力返回错误", &directFS{FS: base, err: context.DeadlineExceeded}},
		{"能力返回空 URL", &directFS{FS: base, ok: true, url: ""}},
	}
	for _, tc := range cases {
		p := callState(s, volume.Volume{Name: "ext", Type: "s3"}, false, tc.fsys)
		if p == nil || p.RedirectURL != "" {
			t.Fatalf("%s：应回落服务端转发，got %+v", tc.name, p)
		}
		if p.Source == nil {
			t.Fatalf("%s：回落时必须带 Source（Stat 走 source 回元信息）", tc.name)
		}
	}
}
