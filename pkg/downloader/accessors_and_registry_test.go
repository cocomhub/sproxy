// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package downloader

// accessors_and_registry_test.go 补 `pkg/downloader` 的访问器/注册表剩余分支
// （`WithChunkProgress`/`ChunkProgressFrom`、`RetryableError.Error/Unwrap`、`SetDialContext`/
// `cloneTransport`/`HTTPClient`、`rawSink.Finish`、`Registry.Find/Supports/NewFromConfig/
// DefaultDownloader/Clear/SetMediaProber`、全局注册表函数、`ResolverFor`、`looksLikeVideo`
// 与 `probeResolved`、`validateURLHostAfterDo`、`defaultExecRunner`）。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

// TestChunkProgress_ContextRoundTrip：nil 回调不挂 ctx；设置后可取回；nil ctx 安全。
func TestChunkProgress_ContextRoundTrip(t *testing.T) {
	t.Parallel()
	base := context.Background()
	if got := WithChunkProgress(base, nil); got != base {
		t.Fatal("nil 回调应原样返回 ctx（不挂空值）")
	}
	if ChunkProgressFrom(base) != nil {
		t.Fatal("未设置的 ctx 应返回 nil")
	}
	if ChunkProgressFrom(nil) != nil { //nolint:staticcheck // 明确验证 nil ctx 安全
		t.Fatal("nil ctx 应返回 nil")
	}
	got := ChunkState{}
	ctx := WithChunkProgress(base, func(s ChunkState) { got = s })
	fn := ChunkProgressFrom(ctx)
	if fn == nil {
		t.Fatal("设置后应能取回回调")
	}
	fn(ChunkState{Index: 3, Phase: "downloading", Done: 42})
	if got.Index != 3 || got.Done != 42 || got.Phase != "downloading" {
		t.Fatalf("回调参数未透传: %+v", got)
	}
}

// TestRetryableError_ErrorAndUnwrap：Error 对 nil/非 nil 内层分别可读；Unwrap 支持 errors.Is。
func TestRetryableError_ErrorAndUnwrap(t *testing.T) {
	t.Parallel()
	e := &RetryableError{}
	if e.Error() != "retryable download error" {
		t.Fatalf("nil 内层文案 = %q", e.Error())
	}
	if e.Unwrap() != nil {
		t.Fatalf("nil 内层 Unwrap 应 nil，got %v", e.Unwrap())
	}
	inner := errors.New("重置连接")
	e2 := &RetryableError{Err: inner, RetryAfter: 3 * time.Second}
	if !strings.Contains(e2.Error(), "重置连接") {
		t.Fatalf("Error 应带内层原因: %q", e2.Error())
	}
	if !errors.Is(e2, inner) {
		t.Fatal("Unwrap 应使 errors.Is 匹配内层错误")
	}
	if got := RetryAfterOf(e2); got != 3*time.Second {
		t.Fatalf("RetryAfterOf = %v, want 3s", got)
	}
	if RetryAfterOf(errors.New("x")) != 0 {
		t.Fatal("非可重试错误 RetryAfterOf 应 0")
	}
}

// fakeDL 是 Downloader 的最小替身。
type fakeDL struct {
	name     string
	supports func(string) bool
}

func (f *fakeDL) Name() string { return f.name }
func (f *fakeDL) Supports(src string) bool {
	if f.supports == nil {
		return false
	}
	return f.supports(src)
}
func (f *fakeDL) Download(context.Context, string, string, ProgressFunc) (*Result, error) {
	return nil, errors.New("not used")
}

// TestRegistry_LookupAndClear：Find/Supports/NewFromConfig/DefaultDownloader/Clear 的优先级与回落。
func TestRegistry_LookupAndClear(t *testing.T) {
	t.Parallel()
	r := NewRegistry()
	// 无注册插件：Active 即内置 HTTP 下载器 ⇒ Find/Supports 直接命中内置。
	if got := r.Find("http://example.com/a"); got == nil || got.Name() != "http" {
		t.Fatalf("无插件时 Find(http://) 应命中内置 http，got %v", got)
	}
	if !r.Supports("https://example.com/a") || r.Supports("ftp://example.com/a") {
		t.Fatal("Supports 应与 Find 同口径")
	}

	foo := &fakeDL{name: "foo", supports: func(s string) bool { return strings.HasPrefix(s, "foo://") }}
	r.Register(Plugin[Downloader]{Name: "foo", Instance: foo, Priority: 1})

	// 有插件后：Find 只看已注册插件 + Active（最高优先级）。
	// 注意：内置 http 此时不再是 Active ⇒ **未注册 http 插件时 http URL 查不到**
	// （既有语义，见 registry.go 注释：插件优先级表达选择；Clear 后恢复内置）。
	if got := r.Find("foo://x"); got == nil || got.Name() != "foo" {
		t.Fatalf("Find(foo://) 应命中插件，got %v", got)
	}
	if got := r.Find("http://example.com/a"); got != nil {
		t.Fatalf("有插件（Active=foo）时内置 http 不应再被 Find 命中，got %v", got)
	}
	if got := r.Find("ftp://example.com/a"); got != nil {
		t.Fatalf("Find(ftp://) 应 nil，got %v", got)
	}

	// NewFromConfig：空串等价「http」（未注册该名 ⇒ 回落 Active()）；已知名 = 该实现；未知 = 回落 Active()。
	if got := r.NewFromConfig(""); got != r.Active() {
		t.Fatalf("NewFromConfig(\"\") 未注册 http 时应回落 Active()，got %v", got)
	}
	if got := r.NewFromConfig("foo"); got == nil || got.Name() != "foo" {
		t.Fatalf("NewFromConfig(foo) 应返回插件，got %v", got)
	}
	if got := r.NewFromConfig("ghost"); got != r.Active() {
		t.Fatalf("未知名称应回落 Active()，got %v", got)
	}
	if got := r.DefaultDownloader(); got != r.Active() {
		t.Fatalf("DefaultDownloader 应等于 Active()")
	}
	if r.Active() == nil {
		t.Fatal("Active 不得为 nil（内置兜底）")
	}

	// SetMediaProber：可注入并清除（nil）。
	if r.mediaProber != nil {
		t.Fatal("初始不应有探测器")
	}
	pr := &fakeProber{}
	r.SetMediaProber(pr)
	if r.mediaProber != pr {
		t.Fatal("SetMediaProber 应写入字段")
	}
	r.SetMediaProber(nil)
	if r.mediaProber != nil {
		t.Fatal("SetMediaProber(nil) 应清除")
	}

	// Clear：移除自定义下载器，恢复为仅内置兜底。
	r.Clear()
	if got := r.Find("foo://x"); got != nil {
		t.Fatalf("Clear 后插件应消失，got %v", got)
	}
	if got := r.Find("http://example.com/a"); got == nil || got.Name() != "http" {
		t.Fatalf("Clear 后内置 http 仍应可用，got %v", got)
	}
}

// TestGlobalRegistryFunctions：全局函数委托 DefaultRegistry（只读调用，不改全局状态）。
func TestGlobalRegistryFunctions(t *testing.T) {
	t.Parallel()
	if got := Find("http://example.com/a"); got == nil || got.Name() != "http" {
		t.Fatalf("全局 Find(http://) 应命中 http，got %v", got)
	}
	if !Supports("https://example.com/a") {
		t.Fatal("全局 Supports(https://) 应 true")
	}
	if Supports("ftp://example.com/a") {
		t.Fatal("全局 Supports(ftp://) 应 false")
	}
	if got := NewFromConfig(""); got == nil || got.Name() != "http" {
		t.Fatalf("全局 NewFromConfig(\"\") 应为 http，got %v", got)
	}
	if DefaultDownloader() == nil {
		t.Fatal("全局 DefaultDownloader 不得为 nil")
	}
	if info, err := ResolveURL(t.Context(), "https://example.com/dir/clip.mp4"); err != nil {
		t.Fatalf("全局 ResolveURL 通用回落: %v", err)
	} else if info.Kind != KindGeneric || info.Filename != "clip.mp4" {
		t.Fatalf("通用回落结果不符: %+v", info)
	}
}

// fakeProber 记录探测调用（可按 URL 返回结果/错误）。
type fakeProber struct {
	calls   int
	results map[string]ProbeResult
	fail    map[string]bool
}

func (p *fakeProber) Probe(_ context.Context, u string) (ProbeResult, error) {
	p.calls++
	if p.fail[u] {
		return ProbeResult{}, errors.New("ffprobe 失败")
	}
	return p.results[u], nil
}

// TestProbeResolved_LooksLikeVideoAndLimits：只探测「像视频且有直链」的条目；失败留空；
// 单次最多探测 maxProbeFilesPerResolve 个。
func TestProbeResolved_LooksLikeVideoAndLimits(t *testing.T) {
	t.Parallel()

	// looksLikeVideo：类型前缀 / 扩展名（大小写不敏感）/ 其它 false。
	cases := []struct {
		f    ResolvedFile
		want bool
	}{
		{ResolvedFile{Type: "video/mp4"}, true},
		{ResolvedFile{Type: "VIDEO/MP4"}, true},
		{ResolvedFile{Name: "A.MKV"}, true}, // 大小写不敏感
		{ResolvedFile{Name: "b.iso"}, true},
		{ResolvedFile{Name: "clip.ts"}, true},
		{ResolvedFile{Name: "readme.txt"}, false},
		{ResolvedFile{Type: "image/png", Name: "x.png"}, false},
		{ResolvedFile{}, false},
	}
	for _, c := range cases {
		if got := looksLikeVideo(c.f); got != c.want {
			t.Errorf("looksLikeVideo(%+v) = %v, want %v", c.f, got, c.want)
		}
	}

	// 无 prober / nil info / 空 Files ⇒ 不动（不 panic）。
	r := NewRegistry()
	var nilInfo *ResolveInfo
	r.probeResolved(t.Context(), nilInfo)
	r.probeResolved(t.Context(), &ResolveInfo{})

	p := &fakeProber{results: map[string]ProbeResult{
		"https://cdn.example.com/v1.mp4": {Width: 1920, Height: 1080},
	}, fail: map[string]bool{"https://cdn.example.com/bad.mkv": true}}
	r.SetMediaProber(p)

	rl := "https://cdn.example.com/"
	info := &ResolveInfo{Files: []ResolvedFile{
		{Name: "v1.mp4", DirectLink: rl + "v1.mp4"},                      // 命中 → 填 1080p
		{Name: "bad.mkv", DirectLink: rl + "bad.mkv"},                    // 探测失败 → 留空
		{Name: "nodirect.mp4"},                                           // 无直链 → 跳过
		{Name: "doc.pdf", Type: "application/pdf", DirectLink: rl + "d"}, // 非视频 → 跳过
		{Name: "v2.MOV", Type: "", DirectLink: rl + "v2.MOV"},            // 扩展名大写 → 探测
	}}
	r.probeResolved(t.Context(), info)

	if p.calls != 3 {
		t.Fatalf("应只探测 3 个条目（v1/bad/v2），got %d", p.calls)
	}
	if info.Files[0].Width != 1920 || info.Files[0].Height != 1080 || info.Files[0].Resolution != "1080p" {
		t.Fatalf("命中的视频应填分辨率: %+v", info.Files[0])
	}
	if info.Files[1].Width != 0 || info.Files[1].Resolution != "" {
		t.Fatalf("探测失败应留空且不影响结果: %+v", info.Files[1])
	}
	if info.Files[2].Width != 0 || info.Files[3].Resolution != "" {
		t.Fatalf("跳过条目不应被探测: %+v / %+v", info.Files[2], info.Files[3])
	}

	// 上限：10 个视频 ⇒ 只探测前 8 个。
	p2 := &fakeProber{results: map[string]ProbeResult{}}
	r2 := NewRegistry()
	r2.SetMediaProber(p2)
	many := &ResolveInfo{Files: make([]ResolvedFile, 10)}
	for i := range many.Files {
		many.Files[i] = ResolvedFile{Name: fmt.Sprintf("v%d.mp4", i), DirectLink: fmt.Sprintf("https://cdn.example.com/%d.mp4", i)}
	}
	r2.probeResolved(t.Context(), many)
	if p2.calls != maxProbeFilesPerResolve {
		t.Fatalf("单次解析探测上限应 %d，got %d", maxProbeFilesPerResolve, p2.calls)
	}
}

// TestRegistry_ResolverForAndGlobalRegister：ResolverFor 命中/未命中；全局 RegisterResolver。
func TestRegistry_ResolverForAndGlobalRegister(t *testing.T) {
	t.Parallel()
	r := NewRegistry()
	if _, ok := r.ResolverFor("gw://x"); ok {
		t.Fatal("无解析扩展时 ResolverFor 应 false")
	}
	r.RegisterResolver(Plugin[URLResolver]{Name: "gw", Instance: &fakeResolver{
		name:     "gw",
		supports: func(u string) bool { return strings.HasPrefix(u, "gw://") },
	}, Priority: 10})
	if got, ok := r.ResolverFor("gw://x"); !ok || got.Name() != "gw" {
		t.Fatalf("ResolverFor(gw://x) 应命中 gw，got %v ok=%v", got, ok)
	}
	if _, ok := r.ResolverFor("other://x"); ok {
		t.Fatal("不匹配的 URL 应 false")
	}
	// nil 注册表字段（零值 Registry）安全。
	if _, ok := (&Registry{}).ResolverFor("gw://x"); ok {
		t.Fatal("resolvers==nil 时 ResolverFor 应 false")
	}

	// 全局 RegisterResolver + ResolveURL：注册一个只支持私自定义 scheme 的扩展（无碰撞）。
	const scheme = "testglobalscheme://"
	RegisterResolver(Plugin[URLResolver]{Name: "testglobalscheme", Instance: &fakeResolver{
		name:     "testglobalscheme",
		supports: func(u string) bool { return strings.HasPrefix(u, scheme) },
		resolve: func(_ context.Context, u string) (*ResolveInfo, error) {
			return &ResolveInfo{Kind: "testglobalscheme", Filename: "a.bin"}, nil
		},
	}, Priority: 1})
	info, err := ResolveURL(t.Context(), scheme+"abc")
	if err != nil {
		t.Fatalf("全局 ResolveURL: %v", err)
	}
	if info.Kind != "testglobalscheme" {
		t.Fatalf("全局解析扩展应命中，got %+v", info)
	}
}

// TestHTTPDownloader_HTTPClientAndDialContext：HTTPClient/getClient、SetDialContext 复制语义
// （不改共享 transport）、非 *http.Transport 的兜底分支、cloneTransport 字段复制。
func TestHTTPDownloader_HTTPClientAndDialContext(t *testing.T) {
	t.Parallel()

	// HTTPClient：默认客户端非 nil；零值结构体（httpClient nil）惰性回退也非 nil。
	d := NewHTTPDownloader()
	if d.HTTPClient() == nil {
		t.Fatal("HTTPClient 不得为 nil")
	}
	bare := &HTTPDownloader{}
	if bare.HTTPClient() == nil {
		t.Fatal("零值 HTTPDownloader 的 HTTPClient 应惰性回退")
	}

	// SetDialContext(nil)：无效果（客户端指针不变）。
	before := d.HTTPClient()
	d.SetDialContext(nil)
	if d.HTTPClient() != before {
		t.Fatal("SetDialContext(nil) 不应替换客户端")
	}

	// SetDialContext(非 nil)：拷贝 http.Client + 克隆 transport，且不动原 transport。
	oldTr := before.Transport.(*http.Transport)
	var gotDialAddr string
	oldCalled := false
	oldDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		oldCalled = true
		return nil, errors.New("old dial")
	}
	oldTr.DialContext = oldDial

	ctx := t.Context()
	d.SetDialContext(func(_ context.Context, addr string) (net.Conn, error) {
		gotDialAddr = addr
		return nil, errors.New("new dial")
	})
	after := d.HTTPClient()
	if after == before {
		t.Fatal("SetDialContext 应产生新的 http.Client 副本")
	}
	newTr, ok := after.Transport.(*http.Transport)
	if !ok || newTr == nil {
		t.Fatalf("新 Transport 应为 *http.Transport: %T", after.Transport)
	}
	if newTr == oldTr {
		t.Fatal("SetDialContext 不得原地改共享 transport")
	}
	if _, err := newTr.DialContext(ctx, "tcp", "example.com:80"); err == nil || gotDialAddr != "example.com:80" {
		t.Fatalf("新 DialContext 应把 addr 透传给注入函数: addr=%q err=%v", gotDialAddr, err)
	}
	// 原 transport 的 DialContext 必须是旧函数（未被污染）。
	if _, err := oldTr.DialContext(ctx, "tcp", "example.com:80"); err == nil || !oldCalled {
		t.Fatal("SetDialContext 不得修改原 transport 的 DialContext")
	}

	// 非 *http.Transport 的 Transport ⇒ 兜底替换为 IsolatedTransport 并挂 DialContext。
	rt := roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("rt") })
	custom := newHTTPDownloaderWithClient(&http.Client{Transport: rt})
	called := false
	custom.SetDialContext(func(context.Context, string) (net.Conn, error) {
		called = true
		return nil, errors.New("stub dial")
	})
	tr2, ok := custom.HTTPClient().Transport.(*http.Transport)
	if !ok || tr2 == nil || tr2.DialContext == nil {
		t.Fatalf("非 *http.Transport 应兜底为 *http.Transport 并挂 DialContext: %T", custom.HTTPClient().Transport)
	}
	if _, err := tr2.DialContext(ctx, "tcp", "example.com:80"); err == nil || !called {
		t.Fatal("兜底 DialContext 应调用注入函数")
	}

	// cloneTransport：逐字段复制非锁配置 + 覆写 DialContext（基座为新实例）。
	// 基座用 IsolatedTransport（门禁 R19 禁裸构造 Transport），再覆写各字段做比对。
	src := netutil.IsolatedTransport()
	src.Proxy = http.ProxyFromEnvironment
	src.DisableKeepAlives = true
	src.DisableCompression = true
	src.MaxIdleConns = 17
	src.MaxIdleConnsPerHost = 5
	src.MaxConnsPerHost = 3
	src.IdleConnTimeout = 11 * time.Second
	src.TLSHandshakeTimeout = 2 * time.Second
	src.ResponseHeaderTimeout = 9 * time.Second
	src.ExpectContinueTimeout = 4 * time.Second
	src.ForceAttemptHTTP2 = true
	wantDial := func(context.Context, string, string) (net.Conn, error) { return nil, nil }
	cloned := cloneTransport(src, wantDial)
	if cloned == src {
		t.Fatal("cloneTransport 必须返回新实例")
	}
	if cloned.Proxy == nil || !cloned.DisableKeepAlives || !cloned.DisableCompression ||
		cloned.MaxIdleConns != 17 || cloned.MaxIdleConnsPerHost != 5 || cloned.MaxConnsPerHost != 3 ||
		cloned.IdleConnTimeout != 11*time.Second || cloned.TLSHandshakeTimeout != 2*time.Second ||
		cloned.ResponseHeaderTimeout != 9*time.Second || cloned.ExpectContinueTimeout != 4*time.Second ||
		!cloned.ForceAttemptHTTP2 {
		t.Fatalf("cloneTransport 未复制全部非锁字段: %+v", cloned)
	}
	if cloned.DialContext == nil {
		t.Fatal("cloneTransport 必须写入传入的 DialContext")
	}
}

// roundTripFunc 让任意函数充当 http.RoundTripper（非 *http.Transport）。
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestRawSink_WriteAndFinish：直写 sink 的 Write 透传、Finish 是 no-op（不得 panic）。
func TestRawSink_WriteAndFinish(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	s := &rawSink{w: &buf}
	n, err := s.Write([]byte("abc"))
	if err != nil || n != 3 || buf.String() != "abc" {
		t.Fatalf("Write: n=%d err=%v buf=%q", n, err, buf.String())
	}
	s.Finish(false, 3) // no-op，不得 panic
}

// TestValidateURLHostAfterDo_SSRF：空 host / 私网 IP / 公网 IP / 重绑到私网的主机名 / 解析失败。
func TestValidateURLHostAfterDo_SSRF(t *testing.T) {
	t.Parallel()
	parse := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("解析 %q: %v", raw, err)
		}
		return u
	}

	// 空 host ⇒ 拒绝。
	if err := validateURLHostAfterDo(&url.URL{Scheme: "http"}); err == nil || !strings.Contains(err.Error(), "empty host") {
		t.Fatalf("空 host 应拒绝，got %v", err)
	}
	// 私网 IP ⇒ 拒绝（含环回）。
	for _, raw := range []string{"http://127.0.0.1/x", "http://10.0.0.5/x", "http://[::1]/x"} {
		if err := validateURLHostAfterDo(parse(raw)); err == nil || !strings.Contains(err.Error(), "private IP") {
			t.Fatalf("%s 应判私网拒绝，got %v", raw, err)
		}
	}
	// 公网 IP ⇒ 放行（不发网络请求）。
	if err := validateURLHostAfterDo(parse("http://8.8.8.8/x")); err != nil {
		t.Fatalf("公网 IP 应放行，got %v", err)
	}
	// 主机名解析到私网（localhost ⇒ 127.0.0.1）⇒ 拒绝（防 DNS 重绑定）。
	if err := validateURLHostAfterDo(parse("http://localhost/x")); err == nil || !strings.Contains(err.Error(), "resolves to private") {
		t.Fatalf("localhost 应判重绑私网拒绝，got %v", err)
	}
	// 语法非法的主机名 ⇒ 解析失败被包装（不依赖外部 DNS：`invalid domain name`）。
	if err := validateURLHostAfterDo(&url.URL{Scheme: "http", Host: "bad host"}); err == nil || !strings.Contains(err.Error(), "resolution failed") {
		t.Fatalf("非法主机名应报解析失败，got %v", err)
	}
}

// TestMediaProbe_DefaultExecRunner：生产 exec runner 能执行真实命令并返回 stdout。
func TestMediaProbe_DefaultExecRunner(t *testing.T) {
	t.Parallel()
	out, err := defaultExecRunner(t.Context(), "go", "version")
	if err != nil {
		t.Fatalf("defaultExecRunner(go version): %v", err)
	}
	if !strings.HasPrefix(string(out), "go version") {
		t.Fatalf("输出应含 go version，got %q", out)
	}
	// 不存在的命令 ⇒ 错误（不得伪成功空输出）。
	if _, err := defaultExecRunner(t.Context(), "sproxy-no-such-binary-xyz"); err == nil {
		t.Fatal("不存在的命令应返回错误")
	}
}
