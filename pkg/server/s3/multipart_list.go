// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// multipart_list.go 实现分块上传的**列举入口**：
//
//   - `GET /s3/<bucket>/<key>?uploadId=<id>`：**ListParts**（断点续传必需——客户端要看到
//     「已经上传了哪些 part、ETag 是什么」才能决定续传/重传）；
//   - `GET /s3/<bucket>?uploads`：**ListMultipartUploads**（清理残留会话、`rclone`/`mc`
//     的 `list-multipart-uploads`）。
//
// 缺失时的表现是「断点续传永远从头开始」：客户端拿不到 part 清单，只能整文件重传。
package s3

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage"
)

const (
	// s3ListPartsDefaultMax 是 ListParts 的默认/最大页大小（AWS 上限 1000）。
	s3ListPartsDefaultMax = 1000
	// s3ListUploadsDefaultMax 是 ListMultipartUploads 的默认/最大页大小（AWS 上限 1000）。
	s3ListUploadsDefaultMax = 1000
)

// partInfo 是一个已上传 part 的展示信息。
type partInfo struct {
	Number   int
	ETag     string
	Size     int64
	Modified time.Time
}

// s3ListParts 处理 `GET ?uploadId=`（ListParts）。
func (s *Service) s3ListParts(w http.ResponseWriter, r *http.Request, key string) {
	if !s3MultipartKeyRequired(w, key) {
		return
	}
	owner := s.s3AuthOwner(w, r, nil)
	if owner == "" {
		return
	}
	tnt := s.TenantFor(owner, r)
	if tnt == nil || tnt.Root() == nil {
		http.Error(w, msgS3VolumeUnavailable, http.StatusBadRequest)
		return
	}
	uploadID := r.URL.Query().Get("uploadId")
	metaOwner, metaKey, merr := ReadMultipartMeta(tnt.Root(), uploadID)
	if merr != nil || metaOwner != owner {
		// 会话不存在或**不属于本 owner**：一律 404（不泄露他人会话存在性）。
		http.Error(w, "s3: 分块会话不存在", http.StatusNotFound)
		return
	}
	if key != "" && metaKey != key {
		http.Error(w, "s3: 分块会话与 key 不匹配", http.StatusBadRequest)
		return
	}
	parts, lerr := s.listSessionParts(tnt.Root(), uploadID)
	if lerr != nil {
		http.Error(w, "s3: 列举 part 失败", http.StatusInternalServerError)
		return
	}
	s.writeListPartsResult(w, r, metaKey, uploadID, parts)
}

// listSessionParts 枚举会话的 part（按 PartNumber 升序），ETag 取 sidecar（缺失则重算）。
func (s *Service) listSessionParts(root *storage.Root, uploadID string) ([]partInfo, error) {
	entries, err := root.ReadDir("chunk")
	if err != nil {
		return nil, err
	}
	prefix := MultipartPartPrefix + uploadID + storage.PartSuffix
	out := make([]partInfo, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		numStr := strings.TrimPrefix(name, prefix)
		num, perr := strconv.Atoi(numStr)
		if perr != nil || num <= 0 {
			continue // `.meta` 等非 part 条目
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		out = append(out, partInfo{
			Number:   num,
			ETag:     s.partETagOf(root, uploadID, numStr, storage.ChunkPrefix+name),
			Size:     info.Size(),
			Modified: info.ModTime(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

// parseS3NonNegIntParam 解析显式分页整数参数：非整数/负数返回错误（调用方映射 400）。
func parseS3NonNegIntParam(raw, name string) (int, error) {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("s3: 非法 %s: %q", name, raw)
	}
	return n, nil
}

// writeListPartsResult 渲染 `<ListPartsResult>`（含 part-number-marker / max-parts 分页）。
func (s *Service) writeListPartsResult(w http.ResponseWriter, r *http.Request, key, uploadID string, parts []partInfo) {
	maxParts := s3ListPartsDefaultMax
	if raw := r.URL.Query().Get("max-parts"); raw != "" {
		n, err := parseS3NonNegIntParam(raw, "max-parts")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if n > 0 {
			maxParts = n
		}
	}
	if maxParts > s3ListPartsDefaultMax {
		maxParts = s3ListPartsDefaultMax
	}
	marker := 0
	if raw := r.URL.Query().Get("part-number-marker"); raw != "" {
		n, err := parseS3NonNegIntParam(raw, "part-number-marker")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if n > 0 {
			marker = n
		}
	}
	// marker 之后（严格大于）开始。
	start := sort.Search(len(parts), func(i int) bool { return parts[i].Number > marker })
	end := min(start+maxParts, len(parts))
	truncated := end < len(parts)

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListPartsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	fmt.Fprintf(&b, `<Bucket>%s</Bucket><Key>%s</Key><UploadId>%s</UploadId>`,
		XMLEscapeText(bucketNameOf(r)), XMLEscapeText(key), XMLEscapeText(uploadID))
	fmt.Fprintf(&b, `<PartNumberMarker>%d</PartNumberMarker><MaxParts>%d</MaxParts><IsTruncated>%t</IsTruncated>`,
		marker, maxParts, truncated)
	if truncated && end > start {
		fmt.Fprintf(&b, `<NextPartNumberMarker>%d</NextPartNumberMarker>`, parts[end-1].Number)
	}
	for _, p := range parts[start:end] {
		fmt.Fprintf(&b, `<Part><PartNumber>%d</PartNumber><ETag>&quot;%s&quot;</ETag><Size>%d</Size><LastModified>%s</LastModified></Part>`,
			p.Number, XMLEscapeText(p.ETag), p.Size, p.Modified.UTC().Format("2006-01-02T15:04:05.000Z"))
	}
	b.WriteString(`</ListPartsResult>`)
	w.Header().Set(headerContentType, "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, b.String())
}

// uploadInfo 是一个在途分块会话的展示信息。
type uploadInfo struct {
	UploadID  string
	Key       string
	Initiated time.Time
}

// s3ListMultipartUploads 处理 `GET /s3/<bucket>?uploads`（ListMultipartUploads）。
func (s *Service) s3ListMultipartUploads(w http.ResponseWriter, r *http.Request) {
	owner := s.s3AuthOwner(w, r, nil)
	if owner == "" {
		return
	}
	tnt := s.TenantFor(owner, r)
	if tnt == nil || tnt.Root() == nil {
		http.Error(w, msgS3VolumeUnavailable, http.StatusBadRequest)
		return
	}
	uploads := s.listOwnerUploads(tnt.Root(), owner)
	prefix := r.URL.Query().Get("prefix")
	filtered := make([]uploadInfo, 0, len(uploads))
	for _, u := range uploads {
		if prefix != "" && !strings.HasPrefix(u.Key, prefix) {
			continue
		}
		filtered = append(filtered, u)
	}
	s.writeListUploadsResult(w, r, filtered)
}

// listOwnerUploads 枚举**本 owner** 的在途会话（按 key + uploadID 排序），忽略他人会话。
func (s *Service) listOwnerUploads(root *storage.Root, owner string) []uploadInfo {
	entries, err := root.ReadDir("chunk")
	if err != nil {
		return nil
	}
	out := make([]uploadInfo, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, MultipartPartPrefix) || !strings.HasSuffix(name, ".meta") {
			continue
		}
		uploadID := strings.TrimSuffix(strings.TrimPrefix(name, MultipartPartPrefix), ".meta")
		metaOwner, key, merr := ReadMultipartMeta(root, uploadID)
		if merr != nil || metaOwner != owner {
			continue
		}
		info, ierr := e.Info()
		modified := time.Time{}
		if ierr == nil {
			modified = info.ModTime()
		}
		out = append(out, uploadInfo{UploadID: uploadID, Key: key, Initiated: modified})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		return out[i].UploadID < out[j].UploadID
	})
	return out
}

// listUploadsStart 按 (Key, UploadID) 复合游标定位续页起点（AWS ListMultipartUploads）。
// 仅有 key-marker 时严格从「键更大」开始（不重复同键已返回页；旧行为）；同时给出
// upload-id-marker 时可继续同键的后续会话，否则同键多会话跨页会被整段跳过。
func listUploadsStart(uploads []uploadInfo, keyMarker, uploadIDMarker string) int {
	return sort.Search(len(uploads), func(i int) bool {
		if uploads[i].Key != keyMarker {
			return uploads[i].Key > keyMarker
		}
		if uploadIDMarker == "" {
			return false // 仅 key-marker：跳过同键（严格大于），保持既有续页语义
		}
		return uploads[i].UploadID > uploadIDMarker
	})
}

// writeListUploadsResult 渲染 `<ListMultipartUploadsResult>`。
func (s *Service) writeListUploadsResult(w http.ResponseWriter, r *http.Request, uploads []uploadInfo) {
	maxUploads := s3ListUploadsDefaultMax
	if raw := r.URL.Query().Get("max-uploads"); raw != "" {
		n, err := parseS3NonNegIntParam(raw, "max-uploads")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if n > 0 {
			maxUploads = n
		}
	}
	if maxUploads > s3ListUploadsDefaultMax {
		maxUploads = s3ListUploadsDefaultMax
	}
	keyMarker := r.URL.Query().Get("key-marker")
	uploadIDMarker := r.URL.Query().Get("upload-id-marker")
	start := listUploadsStart(uploads, keyMarker, uploadIDMarker)
	end := min(start+maxUploads, len(uploads))
	truncated := end < len(uploads)

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListMultipartUploadsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	fmt.Fprintf(&b, `<Bucket>%s</Bucket><KeyMarker>%s</KeyMarker><UploadIdMarker>%s</UploadIdMarker><MaxUploads>%d</MaxUploads><IsTruncated>%t</IsTruncated>`,
		XMLEscapeText(bucketNameOf(r)), XMLEscapeText(keyMarker), XMLEscapeText(uploadIDMarker), maxUploads, truncated)
	if truncated && end > start {
		last := uploads[end-1]
		fmt.Fprintf(&b, `<NextKeyMarker>%s</NextKeyMarker><NextUploadIdMarker>%s</NextUploadIdMarker>`,
			XMLEscapeText(last.Key), XMLEscapeText(last.UploadID))
	}
	for _, u := range uploads[start:end] {
		fmt.Fprintf(&b, `<Upload><Key>%s</Key><UploadId>%s</UploadId><Initiated>%s</Initiated></Upload>`,
			XMLEscapeText(u.Key), XMLEscapeText(u.UploadID), u.Initiated.UTC().Format("2006-01-02T15:04:05.000Z"))
	}
	b.WriteString(`</ListMultipartUploadsResult>`)
	w.Header().Set(headerContentType, "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, b.String())
}
