// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path/filepath"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/internal/iocopy"
	"github.com/cocomhub/sproxy/pkg/server/sourceview"
)

// streamMultiRangeFile 写出分享多区间 `multipart/byteranges` 206 响应。
// 每个区间经 Source.OpenRangeRead 打开，按请求顺序输出；沿用分享头/限速/字节计量。
func (s *Service) streamMultiRangeFile(w http.ResponseWriter, r *http.Request, token string, link *Link,
	src *sourceview.Source, ranges []shareByteRange, size int64) {
	if s == nil {
		return
	}
	out := w
	if fs := s.fileSvc(); fs != nil {
		out = fs.LimitWriter(w, r)
	}
	mw := multipart.NewWriter(out)
	s.setHeaders(w, link)
	w.Header().Set(httpx.HeaderContentType, "multipart/byteranges; boundary="+mw.Boundary())
	w.Header().Set("Content-Disposition", httpx.ContentDisposition(filepath.Base(link.Rel)))
	w.Header().Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusPartialContent)
	start := time.Now()
	total := int64(0)
	for _, rng := range ranges {
		part, perr := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":  {"application/octet-stream"},
			"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", rng.Start, rng.End, size)},
		})
		if perr != nil {
			s.warnMultiRange(token, "创建分段失败", perr)
			return
		}
		f, oerr := src.OpenRangeRead(r.Context(), rng.Start, rng.Length)
		if oerr != nil {
			s.warnMultiRange(token, "区间打开失败", oerr)
			return
		}
		n, cerr := iocopy.CopyWithContext(r.Context(), part, io.LimitReader(f, rng.Length))
		_ = f.Close()
		if cerr != nil {
			s.warnMultiRange(token, "区间流式传输中断", cerr)
			return
		}
		if n != rng.Length {
			s.warnMultiRange(token, "区间响应短读", fmt.Errorf("got=%d want=%d", n, rng.Length))
			return
		}
		total += n
	}
	if cerr := mw.Close(); cerr != nil {
		s.warnMultiRange(token, "结束 boundary 写出失败", cerr)
		return
	}
	s.recordStreamDownload(link.Volume, total, time.Since(start))
}

func (s *Service) warnMultiRange(token, msg string, err error) {
	if s != nil && s.logger != nil {
		s.logger.Warn("分享文件多区间响应失败："+msg, "token", token, "error", err)
	}
}
