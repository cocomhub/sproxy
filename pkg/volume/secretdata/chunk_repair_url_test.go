// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair_url_test.go 钉住远端源的安全与正确性（2026-12-05）：
//   - 默认禁用（允许清单为空）；
//   - 只跑 https（http/其他 scheme 一律拒）；
//   - 必须命中允许清单；
//   - **只走区间读取**（不支持 206 ⇒ 拒绝，不静默整文件下载）；
//   - 远端长度与 meta 不一致 ⇒ 拒绝（防用错源写出错数据）。

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// timeZero 是 ServeContent 的固定 modtime（避免 Last-Modified 干扰断言）。
var timeZero = time.Unix(0, 0)

// TestValidateRemoteSource_Defaults 安全默认清单。
func TestValidateRemoteSource_Defaults(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		url     string
		allow   []string
		wantErr string
	}{
		{"空清单禁用", "https://example.com/f.bin", nil, "未配置允许主机"},
		{"非 https 拒绝", "http://example.com/f.bin", []string{"example.com"}, "必须是 https"},
		{"主机不在清单", "https://evil.example/f.bin", []string{"example.com"}, "不在允许清单"},
		{"命中清单", "https://example.com/f.bin", []string{"example.com"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := validateRemoteSource(c.url, c.allow)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("应通过：%v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("应报 %q，实际 %v", c.wantErr, err)
			}
		})
	}
}

// TestHTTPRangeSource_ReadsExactRanges 区间读取逐字节正确，且不越界。
func TestHTTPRangeSource_ReadsExactRanges(t *testing.T) {
	t.Parallel()
	payload := []byte("0123456789abcdefghij")
	var gotRanges []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRanges = append(gotRanges, r.Header.Get("Range"))
		http.ServeContent(w, r, "f.bin", timeZero, strings.NewReader(string(payload)))
	}))
	t.Cleanup(srv.Close)
	src := &httpRangeSource{client: srv.Client(), url: srv.URL + "/f.bin", size: int64(len(payload))}
	buf := make([]byte, 4)
	if _, err := src.ReadAt(context.Background(), buf, 5); err != nil {
		t.Fatalf("ReadAt: %v", err)
	}
	if string(buf) != "5678" {
		t.Fatalf("读取错误：%q", buf)
	}
	if len(gotRanges) != 1 || !strings.HasPrefix(gotRanges[0], "bytes=5-8") {
		t.Fatalf("必须用单区间 Range 读取，实际 %v", gotRanges)
	}
	if _, err := src.ReadAt(context.Background(), make([]byte, 4), int64(len(payload))-1); err == nil {
		t.Fatal("越界读必须报错（不得静默返回短数据）")
	}
}

// TestProbeRemoteSize_RequiresPartialContent 远端不支持 Range ⇒ 明确拒绝。
func TestProbeRemoteSize_RequiresPartialContent(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK) // 忽略 Range
		_, _ = w.Write([]byte("full-body"))
	}))
	t.Cleanup(srv.Close)
	if _, err := probeRemoteSize(context.Background(), srv.Client(), srv.URL); err == nil ||
		!strings.Contains(err.Error(), "不支持区间读取") {
		t.Fatalf("应拒绝不支持 Range 的源：%v", err)
	}
}

// TestProbeRemoteSize_ParsesTotal probe 能解析 Content-Range 总长度。
func TestProbeRemoteSize_ParsesTotal(t *testing.T) {
	t.Parallel()
	payload := strings.Repeat("x", 1234)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f.bin", timeZero, strings.NewReader(payload))
	}))
	t.Cleanup(srv.Close)
	n, err := probeRemoteSize(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if n != 1234 {
		t.Fatalf("总长度应为 1234，实际 %d", n)
	}
}

// TestHTTPRangeSource_WindowsLargeReads 大区间必须**分窗**请求（2026-12-06 真机）：
// 单请求 151 MB 会被单次超时打断（实测「要 151223564，得 34119669: deadline exceeded」）。
func TestHTTPRangeSource_WindowsLargeReads(t *testing.T) {
	t.Parallel()
	const total = repairReadWindow*2 + 12345
	payload := bytes.Repeat([]byte("Z"), total)
	var ranges []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		http.ServeContent(w, r, "big.bin", timeZero, bytes.NewReader(payload))
	}))
	t.Cleanup(srv.Close)

	src := &httpRangeSource{client: srv.Client(), url: srv.URL + "/big.bin", size: total}
	buf := make([]byte, total)
	if _, err := src.ReadAt(context.Background(), buf, 0); err != nil {
		t.Fatalf("ReadAt: %v", err)
	}
	if !bytes.Equal(buf, payload) {
		t.Fatal("分窗读取内容不一致")
	}
	// 3 个窗口 ⇒ 3 个 Range 请求（而不是 1 个巨请求）。
	if len(ranges) != 3 {
		t.Fatalf("应分 3 窗请求，实际 %d 个：%v", len(ranges), ranges)
	}
	for _, rg := range ranges {
		if len(rg) == 0 {
			t.Fatal("每个窗口都必须带 Range 头")
		}
	}
}

// TestHTTPRangeSource_RefreshesWhenStillTruncated 截断严重到**拆分也无用**时 ⇒ 换新链接续读。
//
// 真机依据（2026-12-07）：pikpak 直链对单响应有上限（4 MiB 只回 3,422,701 字节）；
// 本轮先自适应减半（1–3 MiB 完整），只有**减到下限仍被截断**才判定链接级问题、换链。
func TestHTTPRangeSource_RefreshesWhenStillTruncated(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("Q"), repairReadWindow*2)
	var calls int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		start, end := parseRange(t, r.Header.Get("Range"))
		want := end - start + 1
		// 第一版链接：无论多大都只给一半（拆分也救不了）⇒ 触发换链。
		if r.URL.Query().Get("v") != "2" {
			if want > 1024 {
				want /= 2
			}
			w.Header().Set("Content-Range", "bytes "+strconv.Itoa(start)+"-"+
				strconv.Itoa(start+want-1)+"/"+strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[start : start+want])
			return
		}
		http.ServeContent(w, r, "f.bin", timeZero, bytes.NewReader(payload))
	}))
	t.Cleanup(srv.Close)

	refreshed := 0
	src := &httpRangeSource{client: srv.Client(), url: srv.URL + "/f.bin", size: int64(len(payload)),
		refresh: func(context.Context) (string, error) {
			refreshed++
			return srv.URL + "/f.bin?v=2", nil
		}}
	buf := make([]byte, len(payload))
	if _, err := src.ReadAt(context.Background(), buf, 0); err != nil {
		t.Fatalf("ReadAt: %v", err)
	}
	if !bytes.Equal(buf, payload) {
		t.Fatal("换链续读后内容不一致")
	}
	if refreshed == 0 {
		t.Fatalf("拆分无效时必须换链（calls=%d）", calls)
	}
}

// TestHTTPRangeSource_NoRefreshNoRetry 无 refresh（显式 --source-url）⇒ 错误直接上抛。
func TestHTTPRangeSource_NoRefreshNoRetry(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-0/100")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("short")) // 短给
	}))
	t.Cleanup(srv.Close)
	src := &httpRangeSource{client: srv.Client(), url: srv.URL + "/f.bin", size: 100}
	if _, err := src.ReadAt(context.Background(), make([]byte, 32), 0); err == nil {
		t.Fatal("无 refresh 时应报错（不静默重试）")
	}
}

// TestHTTPRangeSource_ShrinksOnTruncatedResponse 服务端对单响应有上限（真机 3,422,701 字节）⇒
// 必须**自适应减半**读完，而不是直接失败。
func TestHTTPRangeSource_ShrinksOnTruncatedResponse(t *testing.T) {
	t.Parallel()
	const cap0 = 3422701 // 真机实测的单响应上限
	payload := bytes.Repeat([]byte("R"), repairReadWindow*2)
	var requests, maxServed int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		start, end := parseRange(t, r.Header.Get("Range"))
		want := min(end-start+1,
			// 截断（模拟 pikpak 行为）
			cap0)
		if want > maxServed {
			maxServed = want
		}
		w.Header().Set("Content-Range", "bytes "+strconv.Itoa(start)+"-"+
			strconv.Itoa(start+want-1)+"/"+strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : start+want])
	}))
	t.Cleanup(srv.Close)

	src := &httpRangeSource{client: srv.Client(), url: srv.URL + "/f.bin", size: int64(len(payload))}
	buf := make([]byte, len(payload))
	if _, err := src.ReadAt(context.Background(), buf, 0); err != nil {
		t.Fatalf("ReadAt: %v", err)
	}
	if !bytes.Equal(buf, payload) {
		t.Fatal("自适应拆分后内容不一致")
	}
	if requests < 2 {
		t.Fatalf("应发生多次（拆分）请求，实际 %d", requests)
	}
	if maxServed > cap0 {
		t.Fatalf("单响应不得超过服务端上限：%d", maxServed)
	}
}

// parseRange 解析 "bytes=start-end"（用例内最小实现）。
func parseRange(t *testing.T, h string) (int, int) {
	t.Helper()
	spec := strings.TrimPrefix(h, "bytes=")
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		t.Fatalf("非法 Range: %q", h)
	}
	a, err1 := strconv.Atoi(parts[0])
	bb, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		t.Fatalf("非法 Range: %q", h)
	}
	return a, bb
}

// TestHTTPRangeSource_TransportErrorIsUnusable 传输层失败必须归入「源本次不可用」，
// 这样上层才会换链 / 回落账号区（真机 2026-12-07：直链某些 offset 传输失败，
// 原来按数据问题处理 ⇒ 不换链、不回落，只是反复重试同一个坏链接）。
func TestHTTPRangeSource_TransportErrorIsUnusable(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		conn, _, herr := hj.Hijack()
		if herr != nil {
			return
		}
		_ = conn.Close() // 连接被关闭 ⇒ 客户端读体报传输错误
	}))
	t.Cleanup(srv.Close)

	h := &httpRangeSource{client: srv.Client(), url: srv.URL + "/x.bin", size: 4096}
	buf := make([]byte, 128)
	_, err := h.ReadAt(context.Background(), buf, 0)
	if err == nil || !errors.Is(err, ErrRemoteSourceUnusable) {
		t.Fatalf("传输失败应归入 ErrRemoteSourceUnusable：%v", err)
	}
}

// TestProbeTailAvailable 尾部探测：完整源 ⇒ nil；声明完整但实际截断（416）⇒ ErrRemoteSourceTruncated。
// 真机 2026-12-07：免费账号只开放 ~56.9% 数据，越界恒 416；提前探测可避免每轮白读上百 MB。
func TestProbeTailAvailable(t *testing.T) {
	t.Parallel()
	full := bytes.Repeat([]byte("x"), 4096)
	okSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "a.bin", time.Unix(0, 0), bytes.NewReader(full))
	}))
	t.Cleanup(okSrv.Close)
	if err := probeTailAvailable(context.Background(), okSrv.Client(), okSrv.URL+"/a.bin", int64(len(full))); err != nil {
		t.Fatalf("完整源尾部应可读：%v", err)
	}
	// 声明 4096 但只提供 1024：ServeContent 对越界 Range 自动回 416。
	short := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "a.bin", time.Unix(0, 0), bytes.NewReader(full[:1024]))
	}))
	t.Cleanup(short.Close)
	err := probeTailAvailable(context.Background(), short.Client(), short.URL+"/a.bin", int64(len(full)))
	if err == nil || !errors.Is(err, ErrRemoteSourceTruncated) {
		t.Fatalf("截断源应返回 ErrRemoteSourceTruncated：%v", err)
	}
}
