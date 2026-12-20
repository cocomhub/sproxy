// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func accessShareHead(t *testing.T, h *Handlers, token, rangeHeader string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodHead, "/s/"+token, nil)
	req.SetPathValue("token", token)
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	rec := httptest.NewRecorder()
	h.shareSvc.HandleAccess(rec, req)
	return rec
}

func TestShare_HeadDoesNotConsumeAndRangeHeaders(t *testing.T) {
	t.Parallel()
	h, be := newShareExternalVolumeHandlers(t)
	plain := make([]byte, 4096+3)
	for i := range plain {
		plain[i] = byte(i*29 + i/17)
	}
	putVaultFile(t, be, "anonymous", "docs/head.bin", plain)
	code, out := createShareReq(t, h, "anonymous", `{"filename":"docs/head.bin","volume":"vault","ttl":"1h","max_downloads":1}`)
	if code != http.StatusOK {
		t.Fatalf("create share = %d %v", code, out)
	}
	token, _ := out["token"].(string)
	if token == "" {
		t.Fatalf("missing token: %v", out)
	}
	size := int64(len(plain))

	full := accessShareHead(t, h, token, "")
	if full.Code != http.StatusOK || full.Body.Len() != 0 {
		t.Fatalf("HEAD full status=%d body=%d", full.Code, full.Body.Len())
	}
	if cl := full.Header().Get("Content-Length"); cl != fmt.Sprintf("%d", size) {
		t.Fatalf("HEAD Content-Length=%q want %d", cl, size)
	}
	if ar := full.Header().Get("Accept-Ranges"); ar != "bytes" {
		t.Fatalf("HEAD Accept-Ranges=%q want bytes", ar)
	}

	rng := accessShareHead(t, h, token, "bytes=0-99")
	if rng.Code != http.StatusPartialContent || rng.Body.Len() != 0 {
		t.Fatalf("HEAD range status=%d body=%d", rng.Code, rng.Body.Len())
	}
	if cl := rng.Header().Get("Content-Length"); cl != "100" {
		t.Fatalf("HEAD range Content-Length=%q want 100", cl)
	}
	if cr := rng.Header().Get("Content-Range"); cr != fmt.Sprintf("bytes 0-99/%d", size) {
		t.Fatalf("HEAD range Content-Range=%q", cr)
	}

	zero := accessShareHead(t, h, token, "bytes=-0")
	if zero.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("HEAD bytes=-0 status=%d want 416", zero.Code)
	}
	if cr := zero.Header().Get("Content-Range"); cr != fmt.Sprintf("bytes */%d", size) {
		t.Fatalf("HEAD bytes=-0 Content-Range=%q", cr)
	}

	multi := accessShareHead(t, h, token, "bytes=0-9,20-29")
	if multi.Code != http.StatusPartialContent || multi.Body.Len() != 0 {
		t.Fatalf("HEAD multi status=%d body=%d", multi.Code, multi.Body.Len())
	}
	if ct := multi.Header().Get("Content-Type"); !strings.HasPrefix(ct, "multipart/byteranges; boundary=") {
		t.Fatalf("HEAD multi Content-Type=%q", ct)
	}

	// HEAD 不得消耗 max_downloads=1 的访问计数：随后首次 GET 仍须成功。
	req := httptest.NewRequest(http.MethodGet, "/s/"+token, nil)
	req.SetPathValue("token", token)
	rec := httptest.NewRecorder()
	h.shareSvc.HandleAccess(rec, req)
	got, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusOK || !bytes.Equal(got, plain) {
		t.Fatalf("GET after HEAD status=%d len=%d body=%q", rec.Code, len(got), rec.Body.String())
	}
	// 首次 GET 已消费；后续访问应被拒绝。
	req2 := httptest.NewRequest(http.MethodGet, "/s/"+token, nil)
	req2.SetPathValue("token", token)
	rec2 := httptest.NewRecorder()
	h.shareSvc.HandleAccess(rec2, req2)
	if rec2.Code == http.StatusOK {
		t.Fatal("second GET after max_downloads=1 must not succeed")
	}
}
