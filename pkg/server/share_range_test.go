// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

func accessShareReqWithRange(t *testing.T, h *Handlers, token, rangeHeader string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/s/"+token, nil)
	req.SetPathValue("token", token)
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	rec := httptest.NewRecorder()
	h.shareSvc.HandleAccess(rec, req)
	return rec
}

func TestShare_ExternalEncryptedVolumeSingleRange(t *testing.T) {
	t.Parallel()
	h, be := newShareExternalVolumeHandlers(t)
	plain := make([]byte, 300003)
	for i := range plain {
		plain[i] = byte(i*37 + i/251)
	}
	putVaultFile(t, be, "anonymous", "docs/range.bin", plain)
	code, out := createShareReq(t, h, "anonymous", `{"filename":"docs/range.bin","volume":"vault","ttl":"1h"}`)
	if code != http.StatusOK {
		t.Fatalf("create share = %d %v", code, out)
	}
	token, _ := out["token"].(string)
	if token == "" {
		t.Fatalf("share response missing token: %v", out)
	}
	size := int64(len(plain))

	t.Run("explicit", func(t *testing.T) {
		rec := accessShareReqWithRange(t, h, token, "bytes=10-19")
		if rec.Code != http.StatusPartialContent {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
		}
		if got := rec.Body.Bytes(); !bytes.Equal(got, plain[10:20]) {
			t.Fatalf("body mismatch len=%d", len(got))
		}
		if cr := rec.Header().Get("Content-Range"); cr != fmt.Sprintf("bytes 10-19/%d", size) {
			t.Fatalf("Content-Range = %q", cr)
		}
		if cl := rec.Header().Get("Content-Length"); cl != "10" {
			t.Fatalf("Content-Length = %q, want 10", cl)
		}
		if ar := rec.Header().Get("Accept-Ranges"); ar != "bytes" {
			t.Fatalf("Accept-Ranges = %q, want bytes", ar)
		}
	})

	t.Run("suffix", func(t *testing.T) {
		rec := accessShareReqWithRange(t, h, token, "bytes=-64")
		if rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), plain[len(plain)-64:]) {
			t.Fatalf("suffix range status=%d len=%d", rec.Code, rec.Body.Len())
		}
		if cr := rec.Header().Get("Content-Range"); cr != fmt.Sprintf("bytes %d-%d/%d", size-64, size-1, size) {
			t.Fatalf("Content-Range = %q", cr)
		}
	})

	t.Run("open ended", func(t *testing.T) {
		rec := accessShareReqWithRange(t, h, token, "bytes=100-")
		if rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), plain[100:]) {
			t.Fatalf("open range status=%d len=%d", rec.Code, rec.Body.Len())
		}
	})

	t.Run("unsatisfiable", func(t *testing.T) {
		for _, rng := range []string{fmt.Sprintf("bytes=%d-", size), "bytes=-0"} {
			rec := accessShareReqWithRange(t, h, token, rng)
			if rec.Code != http.StatusRequestedRangeNotSatisfiable {
				t.Fatalf("Range=%q status=%d want 416 body=%q", rng, rec.Code, rec.Body.String())
			}
			if cr := rec.Header().Get("Content-Range"); cr != fmt.Sprintf("bytes */%d", size) {
				t.Fatalf("Range=%q Content-Range=%q", rng, cr)
			}
		}
	})

	t.Run("multi part", func(t *testing.T) {
		rec := accessShareReqWithRange(t, h, token, "bytes=0-9,20-29")
		if rec.Code != http.StatusPartialContent {
			t.Fatalf("multi range status=%d body=%q", rec.Code, rec.Body.String())
		}
		mediaType, params, merr := mime.ParseMediaType(rec.Header().Get("Content-Type"))
		if merr != nil || mediaType != "multipart/byteranges" || params["boundary"] == "" {
			t.Fatalf("Content-Type=%q err=%v", rec.Header().Get("Content-Type"), merr)
		}
		mr := multipart.NewReader(bytes.NewReader(rec.Body.Bytes()), params["boundary"])
		for _, want := range []struct {
			start, end int
			cr         string
		}{{0, 10, fmt.Sprintf("bytes 0-9/%d", size)}, {20, 30, fmt.Sprintf("bytes 20-29/%d", size)}} {
			part, perr := mr.NextPart()
			if perr != nil {
				t.Fatalf("NextPart: %v", perr)
			}
			got, rerr := io.ReadAll(part)
			if rerr != nil {
				t.Fatalf("ReadAll part: %v", rerr)
			}
			if !bytes.Equal(got, plain[want.start:want.end]) {
				t.Fatalf("part body mismatch len=%d", len(got))
			}
			if cr := part.Header.Get("Content-Range"); cr != want.cr {
				t.Fatalf("part Content-Range=%q want %q", cr, want.cr)
			}
		}
		if _, perr := mr.NextPart(); perr != io.EOF {
			t.Fatalf("expected EOF after parts, got %v", perr)
		}
	})
}

// TestShare_InvalidRangeDoesNotConsumeQuota 锁定：非法/不可满足 Range（416）不得消耗
// max_downloads / one_time。旧实现先 Consume 后校验 Range ⇒ 一次 416 探测就烧掉额度，
// 甚至把 one_time 链接直接删掉，随后正常下载失败。
func TestShare_InvalidRangeDoesNotConsumeQuota(t *testing.T) {
	t.Parallel()
	url, _ := newTestServerWithAllRoutes(t, nil)
	body := []byte("range quota shared content")
	uploadFile(t, url, "range-quota.txt", body, map[string]string{
		"X-File-Checksum": sha256hex(body),
	})

	client := &http.Client{Transport: netutil.IsolatedTransport()}
	t.Cleanup(client.CloseIdleConnections)

	createToken := func(t *testing.T, payload string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, url+"/api/shares", strings.NewReader(payload))
		if err != nil {
			t.Fatalf("构造创建分享请求失败: %v", err)
		}
		req.Header.Set("Content-Type", contentTypeJSON)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("创建分享请求失败: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("创建分享 status=%d", resp.StatusCode)
		}
		var out map[string]any
		if derr := json.NewDecoder(resp.Body).Decode(&out); derr != nil {
			t.Fatalf("解析创建分享响应失败: %v", derr)
		}
		token, _ := out["token"].(string)
		if token == "" {
			t.Fatalf("创建分享响应缺 token: %v", out)
		}
		return token
	}

	access := func(t *testing.T, token, rangeHeader string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, url+"/s/"+token, nil)
		if err != nil {
			t.Fatalf("构造访问请求失败: %v", err)
		}
		if rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("访问分享请求失败: %v", err)
		}
		defer resp.Body.Close()
		data, rerr := io.ReadAll(resp.Body)
		if rerr != nil {
			t.Fatalf("读取响应失败: %v", rerr)
		}
		return resp, data
	}

	tests := []struct {
		name         string
		createBody   string
		secondStatus int
	}{
		{"one_time", `{"filename":"range-quota.txt","one_time":true,"ttl":"1h"}`, http.StatusNotFound},
		{"max_downloads", `{"filename":"range-quota.txt","max_downloads":1,"ttl":"1h"}`, http.StatusConflict},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			token := createToken(t, tc.createBody)

			badResp, _ := access(t, token, "bytes=-0")
			if badResp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
				t.Fatalf("非法 Range status=%d want 416", badResp.StatusCode)
			}

			okResp, got := access(t, token, "")
			if okResp.StatusCode != http.StatusOK || !bytes.Equal(got, body) {
				t.Fatalf("416 后正常下载应成功: status=%d body=%q", okResp.StatusCode, string(got))
			}

			nextResp, _ := access(t, token, "")
			if nextResp.StatusCode != tc.secondStatus {
				t.Fatalf("第二次正常访问 status=%d want %d", nextResp.StatusCode, tc.secondStatus)
			}
			// 已用尽/已删除的链接即便带非法 Range 也必须先报链接状态（409/404），
			// 不得因 Range 校验先后顺序误报 416。
			afterBad, _ := access(t, token, "bytes=-0")
			if afterBad.StatusCode != tc.secondStatus {
				t.Fatalf("失效链接 + 非法 Range status=%d want %d", afterBad.StatusCode, tc.secondStatus)
			}
			// HEAD 不消耗额度，但也不得绕过失效/用过链接的有效性检查。
			headReq, herr := http.NewRequest(http.MethodHead, url+"/s/"+token, nil)
			if herr != nil {
				t.Fatalf("构造 HEAD 请求失败: %v", herr)
			}
			headResp, herr := client.Do(headReq)
			if herr != nil {
				t.Fatalf("HEAD 请求失败: %v", herr)
			}
			headResp.Body.Close()
			if headResp.StatusCode != tc.secondStatus {
				t.Fatalf("失效链接 HEAD status=%d want %d", headResp.StatusCode, tc.secondStatus)
			}
		})
	}
}
