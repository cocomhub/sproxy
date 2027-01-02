// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// copy_object.go 实现 S3 的 **CopyObject**（`PUT /s3/<bucket>/<key>` 带
// `x-amz-copy-source`）：服务端直接复制，不经过客户端往返。
//
// 为什么必须有：`rclone copy`/`mc cp`/`aws s3 cp s3://a s3://b` 在**同一 remote 内**
// 都优先用它（服务端复制 = 零客户端带宽）；缺失时它们退化为「下载再上传」（大文件即
// 双倍流量 + 双倍时间），`aws s3 cp` 甚至直接报错。
//
// 复用关系：复制语义**全部来自领域层** `files.Service.CopyFile`（卷内 blob 直拷 / 跨卷
// 重加密 / 双账本 / sidecar / 唯一性查重都在里面），本文件只做 HTTP 形态适配。
package s3

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// copySource 是解析后的 `x-amz-copy-source`（桶语义与请求侧一致：首段是已装配卷名即桶）。
type copySource struct {
	Volume string // 源卷名（空 = 默认卷）
	Key    string // 桶内键（用户可见相对路径）
}

// parseCopySource 解析 `x-amz-copy-source`：允许前导 `/`，键部分按 URL 编码解码
// （AWS 规定该头是 URL 编码的路径）。
func (s *Service) parseCopySource(raw, owner string) (copySource, error) {
	if raw == "" {
		return copySource{}, errors.New("s3: x-amz-copy-source 为空")
	}
	dec, err := url.PathUnescape(strings.TrimPrefix(raw, "/"))
	if err != nil {
		return copySource{}, fmt.Errorf("s3: x-amz-copy-source 不是合法 URL 编码: %w", err)
	}
	dec = strings.TrimPrefix(dec, "/")
	if vol, rest, ok := splitS3Bucket(dec); ok && s.d.Volumes != nil {
		if _, exist := s.d.Volumes.ByNameFor(owner, vol); exist {
			if rest == "" {
				return copySource{}, errors.New("s3: x-amz-copy-source 缺少键")
			}
			return copySource{Volume: vol, Key: rest}, nil
		}
	}
	if dec == "" {
		return copySource{}, errors.New("s3: x-amz-copy-source 缺少键")
	}
	return copySource{Key: dec}, nil
}

// s3CopyObject 执行服务端复制并把结果写成 `<CopyObjectResult>`。
//
// dstRel 是目标文件的**租户内相对路径**（含 `user/` 前缀），dstVol 是目标卷名。
func (s *Service) s3CopyObject(w http.ResponseWriter, r *http.Request, tnt *storage.Tenant, dstRel, owner string) {
	src, perr := s.parseCopySource(r.Header.Get("x-amz-copy-source"), owner)
	if perr != nil {
		http.Error(w, perr.Error(), http.StatusBadRequest)
		return
	}
	// 源桶 ACL：命名桶存在但 owner 无权 ⇒ 403（**不回落**默认卷，避免语义漂移/越权）。
	if !s.copySourceVolumeAllowed(owner, src) {
		http.Error(w, "s3: 源卷不可用", http.StatusForbidden)
		return
	}
	srcRel, ok := tnt.UserRel(src.Key)
	if !ok {
		http.Error(w, "s3: x-amz-copy-source 路径非法", http.StatusBadRequest)
		return
	}
	dstVol, _ := r.Context().Value(s3BucketCtxKey{}).(string)
	from := strings.TrimPrefix(srcRel, tnt.UserRoot()+"/")
	to := strings.TrimPrefix(dstRel, tnt.UserRoot()+"/")
	// AWS：源与目标完全相同 ⇒ 400 InvalidRequest（不是「静默成功」）。
	if from == to && s.canonicalVolumeName(src.Volume) == s.canonicalVolumeName(dstVol) {
		http.Error(w, "s3: 源与目标相同", http.StatusBadRequest)
		return
	}
	if s.rejectCopySourcePreconditions(w, r, owner, src, tnt) {
		return
	}
	// 目标条件头（与 PutObject 同语义）：此前 CopyObject 直接绕过 ⇒ 客户端用
	// If-Match 保护并发更新、用 If-None-Match:* 做「不存在才拷贝」都被静默忽略。
	createOnly, condOK := s.checkCopyDestPreconditions(w, r, tnt, dstRel)
	if !condOK {
		return
	}
	res, copyOK := s.runCopyObject(w, r, owner, src, dstVol, from, to, createOnly)
	if !copyOK {
		return
	}
	if etag := s.copySourceETag(r, owner, src, tnt); etag != "" && s.d.Meta != nil {
		if merr := s.d.Meta.WriteMeta(r.Context(), owner, tnt.Root(), dstRel, map[string]any{MetaETagKey: etag}); merr != nil {
			s.d.Logger.Warn("s3: CopyObject 目标落盘源 ETag 失败（HEAD/条件请求将无 ETag）",
				"rel", dstRel, "error", merr)
		}
	}
	s.writeCopyObjectResult(w, r, tnt, dstRel, res)
}

// copySourceVolumeAllowed 判断 CopyObject 源命名桶是否 owner 可用（无命名桶/默认卷放行）。
func (s *Service) copySourceVolumeAllowed(owner string, src copySource) bool {
	if src.Volume == "" || s.d.Volumes == nil {
		return true
	}
	v, ok := s.d.Volumes.ByNameFor(owner, src.Volume)
	return !ok || v.Authorize(owner)
}

// runCopyObject 执行复制并把失败映射为 S3 响应；返回 ok=false 表示已写回错误。
// createOnly（If-None-Match:* 且目标不存在）以 Force=false 复刻「不存在才创建」：并发下
// CopyFile 回 409 ⇒ 映射 412（与 PutObject 已存在 ⇒ 412 同口径）。
func (s *Service) runCopyObject(w http.ResponseWriter, r *http.Request, owner string, src copySource,
	dstVol, from, to string, createOnly bool) (files.CopyFileResult, bool) {
	res, cerr := s.d.FileService().CopyFile(r.Context(), files.CopyFileInput{
		Owner: owner, From: from, To: to,
		FromVol: src.Volume, ToVol: dstVol,
		Force: !createOnly, // 无 If-None-Match:* 时默认覆盖目标（S3 CopyObject 语义）
	})
	if cerr == nil {
		return res, true
	}
	if createOnly && isConflictError(cerr) {
		writePutPreconditionFailed(w)
		return res, false
	}
	s.s3WriteError(w, cerr, "s3: 复制失败")
	return res, false
}

// checkCopyDestPreconditions 校验 CopyObject 目标条件头（与 PutObject 同语义）。
// 返回 (createOnly, ok)：createOnly=true 表示 If-None-Match:* 且目标当前不存在（调用方须
// 以 Force=false 复制并在冲突时映射 412）；ok=false 表示已回 412。
func (s *Service) checkCopyDestPreconditions(w http.ResponseWriter, r *http.Request, tnt *storage.Tenant, dstRel string) (bool, bool) {
	createOnly, nerr := s.checkIfNoneMatch(r, tnt, dstRel)
	if nerr != nil {
		writePutPreconditionFailed(w)
		return false, false
	}
	if merr := s.checkIfMatch(r, tnt, dstRel); merr != nil {
		writePutPreconditionFailed(w)
		return false, false
	}
	return createOnly, true
}

// copySourceETag 读源对象的 s3_etag（默认卷或命名桶的源租户根）；
// CopyObject 默认元数据 COPY 语义下目标继承源校验器，保证复制响应/随后 HEAD 一致。
func (s *Service) copySourceETag(r *http.Request, owner string, src copySource, fallbackTnt *storage.Tenant) string {
	root, rel := s.copySourceLocation(owner, src, fallbackTnt)
	if root == nil {
		return ""
	}
	return s.s3ObjectETag(r.Context(), root, rel)
}

// writeCopyObjectResult 输出 `<CopyObjectResult>`：ETag（可用时）+ LastModified。
//
// ETag 取自与 HEAD 相同的读取路径（sidecar `s3_etag`，未记录则省略）——**同一事实源**，
// 否则「复制返回的校验器」与「随后 HEAD 的校验器」会不一致。
func (s *Service) writeCopyObjectResult(w http.ResponseWriter, r *http.Request, tnt *storage.Tenant, dstRel string, res files.CopyFileResult) {
	etag := s.s3ObjectETag(r.Context(), tnt.Root(), dstRel)
	var lm string
	if fi, err := tnt.Root().Stat(dstRel); err == nil && fi != nil {
		lm = fi.ModTime().UTC().Format(time.RFC3339)
	}
	var out strings.Builder
	out.WriteString(`<?xml version="1.0" encoding="UTF-8"?><CopyObjectResult>`)
	if etag != "" {
		out.WriteString(`<ETag>` + XMLEscapeText(etag) + `</ETag>`)
	}
	if lm != "" {
		out.WriteString(`<LastModified>` + lm + `</LastModified>`)
	}
	out.WriteString(`</CopyObjectResult>`)
	w.Header().Set(headerContentType, "application/xml")
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, out.String())
	_ = res // 复制的校验值（SHA-256）已落在目标 sidecar，HTTP 面按 S3 只回 ETag/时间
}
