// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package webdavcore_test

import (
	"io"
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/gateway/webdav/webdavcore"
	"github.com/cocomhub/sproxy/pkg/gateway/webdav/webdavtest"
)

func TestWebDAVHandler_ZeroSuffixRange416(t *testing.T) {
	t.Parallel()
	fs := webdavtest.NewMemFS()
	h := webdavcore.NewHandler(fs)
	put := webdavtest.DoRequest(t, h, http.MethodPut, "/f.bin", []byte("0123456789"), nil)
	if put.StatusCode != http.StatusCreated && put.StatusCode != http.StatusNoContent {
		t.Fatalf("PUT status=%d", put.StatusCode)
	}
	put.Body.Close()

	rec := webdavtest.DoRequest(t, h, http.MethodGet, "/f.bin", nil, map[string]string{"Range": "bytes=-0"})
	body, _ := io.ReadAll(rec.Body)
	rec.Body.Close()
	if rec.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("bytes=-0 should 416, got %d body=%q cr=%q", rec.StatusCode, body, rec.Header.Get("Content-Range"))
	}
	if cr := rec.Header.Get("Content-Range"); cr == "bytes 10-9/10" {
		t.Fatalf("must not emit inverted Content-Range: %q", cr)
	}

	ok := webdavtest.DoRequest(t, h, http.MethodGet, "/f.bin", nil, map[string]string{"Range": "bytes=2-5"})
	got, _ := io.ReadAll(ok.Body)
	ok.Body.Close()
	if ok.StatusCode != http.StatusPartialContent || string(got) != "2345" {
		t.Fatalf("normal range status=%d body=%q", ok.StatusCode, got)
	}
}
