// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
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
