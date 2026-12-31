// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/server/sourceview"
)

// serveShareHead 返回分享资源的 HEAD 头信息（不读取内容、不消耗访问计数）。
// 支持单区间 Range 的 206/416 头与多区间 multipart Content-Type 头。
func (s *Service) serveShareHead(w http.ResponseWriter, r *http.Request, src *sourceview.Source, link *Link, modtime time.Time) {
	size, err := shareSourceSize(src)
	if err != nil {
		http.Error(w, "文件状态读取失败", http.StatusInternalServerError)
		return
	}
	s.setHeaders(w, link)
	if !modtime.IsZero() {
		w.Header().Set("Last-Modified", modtime.UTC().Format(http.TimeFormat))
	}
	w.Header().Set(httpx.HeaderContentType, httpx.ContentTypeForName(link.Rel))
	w.Header().Set("Content-Disposition", httpx.ContentDispositionInline(filepath.Base(link.Rel)))
	w.Header().Set("Accept-Ranges", "bytes")
	if strings.TrimSpace(r.Header.Get("Range")) != "" && shareIfRangeAllowsRange(r, modtime) {
		ranges, present, rerr := resolveShareRanges(r.Header.Get("Range"), size)
		if rerr != nil {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if present && len(ranges) == 1 {
			rng := ranges[0]
			w.Header().Set("Content-Length", strconv.FormatInt(rng.Length, 10))
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rng.Start, rng.End, size))
			w.WriteHeader(http.StatusPartialContent)
			return
		}
		if present && len(ranges) > 1 {
			mw := multipart.NewWriter(io.Discard)
			boundary := mw.Boundary()
			_ = mw.Close()
			w.Header().Set(httpx.HeaderContentType, "multipart/byteranges; boundary="+boundary)
			w.WriteHeader(http.StatusPartialContent)
			return
		}
	}
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
}
