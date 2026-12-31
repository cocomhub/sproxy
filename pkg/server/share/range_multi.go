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
	src *sourceview.Source, ranges []shareByteRange, size int64, first io.ReadCloser) {
	if s == nil {
		_ = first.Close()
		return
	}
	firstClosed := false
	defer func() {
		if !firstClosed {
			_ = first.Close()
		}
	}()
	out := w
	if fs := s.fileSvc(); fs != nil {
		out = fs.LimitWriter(w, r)
	}
	mw := multipart.NewWriter(out)
	s.setHeaders(w, link)
	w.Header().Set(httpx.HeaderContentType, "multipart/byteranges; boundary="+mw.Boundary())
	w.Header().Set("Content-Disposition", httpx.ContentDispositionInline(filepath.Base(link.Rel)))
	w.Header().Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusPartialContent)
	start := time.Now()
	total := int64(0)
	partContentType := httpx.ContentTypeForName(link.Rel)
	for i, rng := range ranges {
		var f io.ReadCloser
		if i == 0 {
			f = first
			firstClosed = true // 所有权交给 writeMultiRangePart（其 defer 必关）
		} else {
			var oerr error
			f, oerr = src.OpenRangeRead(r.Context(), rng.Start, rng.Length)
			if oerr != nil {
				s.warnMultiRange(token, "区间打开失败", oerr)
				return
			}
		}
		n, werr := writeMultiRangePart(mw, r, rng, size, f, partContentType)
		if werr != nil {
			s.warnMultiRange(token, "区间写出失败", werr)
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

// writeMultiRangePart 写出单个 multipart 分段（创建段头 + 拷贝区间 + 校验短读）；f 必被关闭。
func writeMultiRangePart(mw *multipart.Writer, r *http.Request, rng shareByteRange, size int64, f io.ReadCloser, contentType string) (int64, error) {
	defer func() { _ = f.Close() }()
	if contentType == "" {
		contentType = httpx.ContentTypeOctetStream
	}
	part, perr := mw.CreatePart(textproto.MIMEHeader{
		"Content-Type":  {contentType},
		"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", rng.Start, rng.End, size)},
	})
	if perr != nil {
		return 0, fmt.Errorf("创建分段失败: %w", perr)
	}
	n, cerr := iocopy.CopyWithContext(r.Context(), part, io.LimitReader(f, rng.Length))
	if cerr != nil {
		return 0, fmt.Errorf("区间流式传输中断: %w", cerr)
	}
	if n != rng.Length {
		return 0, fmt.Errorf("区间响应短读: got=%d want=%d", n, rng.Length)
	}
	return n, nil
}

func (s *Service) warnMultiRange(token, msg string, err error) {
	if s != nil && s.logger != nil {
		s.logger.Warn("分享文件多区间响应失败："+msg, "token", token, "error", err)
	}
}
