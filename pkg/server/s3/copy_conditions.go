// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// copy_conditions.go 实现 CopyObject / UploadPartCopy 的**源对象条件头**（AWS S3 语义）：
//   - x-amz-copy-source-if-match / if-none-match（源 ETag）；
//   - x-amz-copy-source-if-modified-since / if-unmodified-since（源 Last-Modified）。
// 条件不满足统一 412，且不得创建目标/part（调用方在写操作前校验）。

import (
	"net/http"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// canonicalVolumeName 归一卷名（空 = 默认卷 ⇒ 默认卷名），用于「同一对象」比较：
// 默认桶既可隐式（`/s3/key`）也可显式（`/s3/<默认卷名>/key`），两者必须视为同一卷。
func (s *Service) canonicalVolumeName(vol string) string {
	if vol != "" {
		return vol
	}
	if s.d.Volumes != nil {
		return s.d.Volumes.Default().Name
	}
	return ""
}

// copySourceLocation 解析源对象的租户根与 user 桶相对路径（默认卷 / 命名桶）。
func (s *Service) copySourceLocation(owner string, src copySource, fallbackTnt *storage.Tenant) (*storage.Root, string) {
	if src.Volume == "" {
		if fallbackTnt == nil || fallbackTnt.Root() == nil {
			return nil, ""
		}
		rel, ok := fallbackTnt.UserRel(src.Key)
		if !ok {
			return nil, ""
		}
		return fallbackTnt.Root(), rel
	}
	if s.d.Volumes == nil {
		return nil, ""
	}
	srcTnt := s.d.Volumes.Tenant(src.Volume, owner, s.d.Logger)
	if srcTnt == nil || srcTnt.Root() == nil {
		return nil, ""
	}
	rel, ok := srcTnt.UserRel(src.Key)
	if !ok {
		return nil, ""
	}
	return srcTnt.Root(), rel
}

// rejectCopySourcePreconditions 在写目标/part 前校验源条件头；返回 true 表示已回 412。
func (s *Service) rejectCopySourcePreconditions(w http.ResponseWriter, r *http.Request, owner string, src copySource, fallbackTnt *storage.Tenant) bool {
	srcRoot, srcRel := s.copySourceLocation(owner, src, fallbackTnt)
	if srcRoot == nil {
		return false
	}
	if s.checkCopySourceConditions(r, srcRoot, srcRel) != nil {
		writeCopySourcePreconditionFailed(w)
		return true
	}
	return false
}

// copySourceConditionHeaders 读取四个源条件头（缺失为空）。
func copySourceConditionHeaders(r *http.Request) (im, inm, ims, ius string) {
	return strings.TrimSpace(r.Header.Get("x-amz-copy-source-if-match")),
		strings.TrimSpace(r.Header.Get("x-amz-copy-source-if-none-match")),
		strings.TrimSpace(r.Header.Get("x-amz-copy-source-if-modified-since")),
		strings.TrimSpace(r.Header.Get("x-amz-copy-source-if-unmodified-since"))
}

// checkCopySourceConditions 校验源对象条件头；返回 errPreconditionFailed 表示应回 412。
// 源不存在时不在此拦截（交由后续复制/读取路径返回 404），条件头格式按 RFC 宽松处理。
func (s *Service) checkCopySourceConditions(r *http.Request, srcRoot *storage.Root, srcRel string) error {
	im, inm, ims, ius := copySourceConditionHeaders(r)
	if im == "" && inm == "" && ims == "" && ius == "" {
		return nil
	}
	fi, serr := srcRoot.Stat(srcRel)
	if serr != nil || fi == nil {
		return nil
	}
	etag := s.s3ObjectETag(r.Context(), srcRoot, srcRel)
	if err := checkCopySourceETag(im, inm, etag); err != nil {
		return err
	}
	// AWS S3/RFC 7232 优先级：源 `if-match` 存在时忽略 `if-unmodified-since`
	// （if-match 为真 + 时间条件为假 ⇒ 仍复制成功，不得误拒 412）。
	if im != "" {
		ius = ""
	}
	// RFC 7232 §6：If-None-Match 存在时忽略 If-Modified-Since（同理防误拒）。
	if inm != "" {
		ims = ""
	}
	return checkCopySourceTime(ims, ius, fi.ModTime())
}

// checkCopySourceETag 校验源 ETag 条件（if-match / if-none-match）。
func checkCopySourceETag(im, inm, etag string) error {
	if im != "" && ifMatchNotSatisfied(im, etag) {
		return errPreconditionFailed
	}
	if inm == "" {
		return nil
	}
	if etag == "" {
		return errPreconditionFailed
	}
	for cand := range strings.SplitSeq(inm, ",") {
		tok := strings.TrimSpace(cand)
		if tok == "*" || normalizeETagWeak(tok) == normalizeETagWeak(etag) {
			return errPreconditionFailed
		}
	}
	return nil
}

// checkCopySourceTime 校验源时间条件（if-modified-since / if-unmodified-since）。
func checkCopySourceTime(ims, ius string, modtime time.Time) error {
	if modtime.IsZero() {
		return nil
	}
	mt := modtime.Truncate(time.Second)
	if ims != "" {
		if t, err := http.ParseTime(ims); err == nil && !mt.After(t) {
			return errPreconditionFailed
		}
	}
	if ius != "" {
		if t, err := http.ParseTime(ius); err == nil && mt.After(t) {
			return errPreconditionFailed
		}
	}
	return nil
}

// writeCopySourcePreconditionFailed 回 412（复制源条件不满足）。
func writeCopySourcePreconditionFailed(w http.ResponseWriter) {
	http.Error(w, "s3: 复制源前置条件不满足", http.StatusPreconditionFailed)
}
