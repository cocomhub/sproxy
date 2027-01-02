// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// multipart_copy.go 实现 S3 **UploadPartCopy**：
// `PUT /s3/<bucket>/<key>?partNumber=N&uploadId=ID` + `x-amz-copy-source`（可选
// `x-amz-copy-source-range: bytes=first-last`）直接把源对象区间作为分块写入会话。
// 这是大文件服务端复制（rclone / mc / aws s3 cp 的 multipart copy）的核心入口；
// 未实现时客户端要么退化为下载再上传，要么大对象 CopyObject 不可用。

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/size"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// s3UploadPartCopy 处理 UploadPartCopy：解析源与范围、读取源区间、复用 storeS3Part
// 落盘（配额/ETag sidecar 与普通 UploadPart 完全同源），返回 CopyPartResult XML。
func (s *Service) s3UploadPartCopy(w http.ResponseWriter, r *http.Request, owner string, tnt *storage.Tenant, uploadID, partNum, key string) {
	src, perr := s.parseCopySource(r.Header.Get("x-amz-copy-source"), owner)
	if perr != nil {
		http.Error(w, perr.Error(), http.StatusBadRequest)
		return
	}
	dstVol, _ := r.Context().Value(s3BucketCtxKey{}).(string)
	if s.canonicalVolumeName(src.Volume) == s.canonicalVolumeName(dstVol) && src.Key == key {
		http.Error(w, "s3: 源与目标相同", http.StatusBadRequest)
		return
	}
	body, ok := s.readCopyPartSource(w, r, owner, tnt, src)
	if !ok {
		return
	}
	etag, ok := s.storeS3Part(w, tnt, owner, uploadID, partNum, body)
	if !ok {
		return
	}
	w.Header().Set(headerContentType, "application/xml")
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><CopyPartResult><ETag>%s</ETag><LastModified>%s</LastModified></CopyPartResult>`,
		XMLEscapeText(`"`+etag+`"`), time.Now().UTC().Format(time.RFC3339))
}

// readCopyPartSource 校验源 ACL/条件/范围并读取源明文区间；ok=false 表示已回包。
func (s *Service) readCopyPartSource(w http.ResponseWriter, r *http.Request, owner string, tnt *storage.Tenant, src copySource) ([]byte, bool) {
	if src.Volume != "" && s.d.Volumes != nil {
		if v, ok := s.d.Volumes.ByNameFor(owner, src.Volume); ok && !v.Authorize(owner) {
			http.Error(w, "s3: 源卷不可用", http.StatusForbidden)
			return nil, false
		}
	}
	srcRoot, srcRel, ok := s.copyPartSourceLocation(tnt, owner, src)
	if !ok {
		http.Error(w, "s3: 源对象路径非法", http.StatusBadRequest)
		return nil, false
	}
	if s.rejectCopySourcePreconditions(w, r, owner, src, tnt) {
		return nil, false
	}
	totalSize, serr := rootfs.UserVisibleSize(srcRoot, srcRel)
	if serr != nil {
		if os.IsNotExist(serr) {
			http.Error(w, "s3: 源对象不存在", http.StatusNotFound)
			return nil, false
		}
		http.Error(w, "s3: 源对象读取失败", http.StatusInternalServerError)
		return nil, false
	}
	start, length, status := parseCopyPartRange(r.Header.Get("x-amz-copy-source-range"), totalSize)
	if status != 0 {
		http.Error(w, "s3: 源范围非法", status)
		return nil, false
	}
	body, rerr := readCopyPartBytes(srcRoot, srcRel, start, length)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			http.Error(w, "s3: 源对象不存在", http.StatusNotFound)
			return nil, false
		}
		http.Error(w, "s3: 源对象读取失败", http.StatusInternalServerError)
		return nil, false
	}
	return body, true
}

// copyPartSourceLocation 解析源对象所在租户根与 user 桶相对路径（默认卷 / 命名桶）。
func (s *Service) copyPartSourceLocation(tnt *storage.Tenant, owner string, src copySource) (*storage.Root, string, bool) {
	if src.Volume == "" {
		// 与 copySourceLocation 同口径：fallback 租户未装配/无根时 fail-closed（不 panic）。
		if tnt == nil || tnt.Root() == nil {
			return nil, "", false
		}
		rel, ok := tnt.UserRel(src.Key)
		if !ok {
			return nil, "", false
		}
		return tnt.Root(), rel, true
	}
	if s.d.Volumes == nil {
		return nil, "", false
	}
	srcTnt := s.d.Volumes.Tenant(src.Volume, owner, s.d.Logger)
	if srcTnt == nil || srcTnt.Root() == nil {
		return nil, "", false
	}
	rel, ok := srcTnt.UserRel(src.Key)
	if !ok {
		return nil, "", false
	}
	return srcTnt.Root(), rel, true
}

// parseCopyPartRange 解析 x-amz-copy-source-range；返回 0 状态表示成功，否则为 HTTP 状态码。
// 空头 = 整对象；仅接受单区间 bytes=first-last（S3 不支持后缀/多区间）；上限与普通 part 一致。
func parseCopyPartRange(hdr string, totalSize int64) (int64, int64, int) {
	hdr = strings.TrimSpace(hdr)
	if hdr == "" {
		if totalSize > size.DefaultChunkBodyLimit {
			return 0, 0, http.StatusRequestEntityTooLarge
		}
		return 0, totalSize, 0
	}
	if !strings.HasPrefix(hdr, "bytes=") || strings.Contains(hdr, ",") {
		return 0, 0, http.StatusBadRequest
	}
	spec := strings.TrimPrefix(hdr, "bytes=")
	firstS, lastS, found := strings.Cut(spec, "-")
	if !found || firstS == "" || lastS == "" || strings.Contains(lastS, "-") {
		return 0, 0, http.StatusBadRequest
	}
	first, e1 := strconv.ParseInt(firstS, 10, 64)
	last, e2 := strconv.ParseInt(lastS, 10, 64)
	if e1 != nil || e2 != nil || first < 0 || last < first {
		return 0, 0, http.StatusBadRequest
	}
	if first >= totalSize || last >= totalSize {
		return 0, 0, http.StatusRequestedRangeNotSatisfiable
	}
	length := last - first + 1
	if length > size.DefaultChunkBodyLimit {
		return 0, 0, http.StatusRequestEntityTooLarge
	}
	return first, length, 0
}

// readCopyPartBytes 读取源明文的 [start,start+length) 区间（经 rootfs 可见读，兼容加密卷）。
func readCopyPartBytes(root *storage.Root, rel string, start, length int64) ([]byte, error) {
	rc, err := rootfs.OpenUserVisibleRead(root, rel)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	if start > 0 {
		if sk, ok := rc.(io.Seeker); ok {
			if _, serr := sk.Seek(start, io.SeekStart); serr != nil {
				return nil, serr
			}
		} else if _, cerr := io.CopyN(io.Discard, rc, start); cerr != nil {
			return nil, cerr
		}
	}
	if length == 0 {
		return []byte{}, nil
	}
	body, rerr := io.ReadAll(io.LimitReader(rc, length))
	if rerr != nil {
		return nil, rerr
	}
	if int64(len(body)) != length {
		return nil, io.ErrUnexpectedEOF
	}
	return body, nil
}
