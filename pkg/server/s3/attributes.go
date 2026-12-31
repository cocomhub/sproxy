// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// attributes.go 实现 S3 **GetObjectAttributes**（`GET /s3/<bucket>/<key>?attributes`）：
// 按 `x-amz-object-attributes` 请求字段返回 ETag / ObjectSize / StorageClass / ObjectParts。
// 这是 aws sdk / aws s3api get-object-attributes 的协议入口；缺失时请求会落到普通 GET
// 返回对象体（与期望 XML 不符）。

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// parseRequestedAttributes 解析 `x-amz-object-attributes` 逗号列表（必填，未知字段 400）。
func parseRequestedAttributes(header string) (map[string]bool, error) {
	raw := strings.TrimSpace(header)
	if raw == "" {
		return nil, errors.New("s3: 缺少 x-amz-object-attributes")
	}
	out := map[string]bool{}
	for tok := range strings.SplitSeq(raw, ",") {
		field := strings.TrimSpace(tok)
		switch field {
		case "ETag", "Checksum", "ObjectParts", "StorageClass", "ObjectSize":
			out[field] = true
		default:
			return nil, fmt.Errorf("s3: 不支持的属性 %q", field)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("s3: 缺少 x-amz-object-attributes")
	}
	return out, nil
}

// copyPartsCount 从复合 ETag（`<md5>-<n>`）提取分块数；非复合 ETag 返回 0。
func copyPartsCount(etag string) int {
	raw := strings.Trim(strings.TrimSpace(etag), `"`)
	i := strings.LastIndexByte(raw, '-')
	if i <= 0 || i == len(raw)-1 {
		return 0
	}
	n, err := strconv.Atoi(raw[i+1:])
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// writeObjectChecksumAttr 写 GetObjectAttributes 的 Checksum 子元素（sidecar SHA-256 可用时）。
func (s *Service) writeObjectChecksumAttr(b *strings.Builder, r *http.Request, root *storage.Root, rel string) {
	if s.d.MetaChecksum == nil {
		return
	}
	sum, cerr := s.d.MetaChecksum(r.Context(), root, rel)
	if cerr != nil && s.d.Logger != nil {
		s.d.Logger.Warn("s3: 读取对象 checksum sidecar 失败（Checksum 属性省略）", "rel", rel, "error", cerr)
	}
	if sum != "" {
		b.WriteString(`<Checksum><ChecksumSHA256>` + XMLEscapeText(sum) + `</ChecksumSHA256></Checksum>`)
	}
}

// s3GetObjectAttributes 响应 GetObjectAttributesOutput XML。
func (s *Service) s3GetObjectAttributes(w http.ResponseWriter, r *http.Request, root *storage.Root, rel string) {
	attrs, aerr := parseRequestedAttributes(r.Header.Get("x-amz-object-attributes"))
	if aerr != nil {
		http.Error(w, aerr.Error(), http.StatusBadRequest)
		return
	}
	fi, objOK := s3ObjectStat(root, rel)
	if !objOK {
		http.Error(w, "s3: 文件不存在", http.StatusNotFound)
		return
	}
	size, serr := rootfs.UserVisibleSize(root, rel)
	if serr != nil {
		if os.IsNotExist(serr) {
			http.Error(w, "s3: 文件不存在", http.StatusNotFound)
			return
		}
		http.Error(w, "s3: 属性读取失败", http.StatusInternalServerError)
		return
	}
	modtime := fi.ModTime()
	w.Header().Set("Last-Modified", modtime.UTC().Format(http.TimeFormat))
	etag := s.s3ObjectETag(r.Context(), root, rel)
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	// 条件请求：与 HEAD/GET 同口径（If-Match 已在 dispatch 预检；此处处理
	// If-Unmodified-Since 412 与 If-None-Match/If-Modified-Since 304）。
	if ifUnmodifiedSinceFailed(r, modtime) {
		writePutPreconditionFailed(w)
		return
	}
	if notModified(r, etag, modtime) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	s.writeGetObjectAttributesXML(w, r, root, rel, attrs, etag, size)
}

// writeGetObjectAttributesXML 渲染 GetObjectAttributesOutput XML（按请求属性子集）。
func (s *Service) writeGetObjectAttributesXML(w http.ResponseWriter, r *http.Request, root *storage.Root, rel string,
	attrs map[string]bool, etag string, size int64,
) {
	w.Header().Set(headerContentType, "application/xml")
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><GetObjectAttributesOutput>`)
	if attrs["ETag"] && etag != "" {
		b.WriteString(`<ETag>` + XMLEscapeText(etag) + `</ETag>`)
	}
	if attrs["ObjectSize"] {
		b.WriteString(`<ObjectSize>` + strconv.FormatInt(size, 10) + `</ObjectSize>`)
	}
	if attrs["StorageClass"] {
		b.WriteString(`<StorageClass>STANDARD</StorageClass>`)
	}
	if attrs["Checksum"] {
		s.writeObjectChecksumAttr(&b, r, root, rel)
	}
	if attrs["ObjectParts"] {
		if n := copyPartsCount(etag); n > 0 {
			b.WriteString(`<ObjectParts><TotalPartsCount>` + strconv.Itoa(n) + `</TotalPartsCount><IsTruncated>false</IsTruncated></ObjectParts>`)
		}
	}
	b.WriteString(`</GetObjectAttributesOutput>`)
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, b.String())
}
