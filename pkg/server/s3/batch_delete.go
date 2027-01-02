// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// batch_delete.go 实现 S3 的 **DeleteObjects**（`POST /s3/<bucket>?delete`）：
// 一次请求删除最多 1000 个对象，按 S3 语义返回「逐键结果」。
//
// 为什么必须有：`aws s3 rm --recursive`、`rclone purge`、`mc rm --recursive` 的批量删除
// 都直接依赖该接口——缺失时它们不是「慢一点」，而是**整条命令失败**（此前落到
// `s3HandleEmptyKey` 的「key 不能为空」400）。
//
// 语义要点（与 AWS 对齐）：
//   - 响应恒 **200**（除非整个请求不合法：验签失败 / XML 畸形 / 超 1000 键 / 空列表）；
//     单个键的失败走响应体里的 `<Error>`，**不影响**其它键（部分成功是合法结果）；
//   - 删除**不存在的键**算成功（S3 的 DeleteObject 是幂等的），因此不会出现 NotFound 错误项；
//   - `Quiet=true` 时成功项不回 `<Deleted>`（只回错误项），减少响应体积。
package s3

import (
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// maxDeleteObjectsKeys 是单次 DeleteObjects 的键上限（AWS 硬限制 1000）。
const maxDeleteObjectsKeys = 1000

// maxDeleteObjectsBody 是请求体上限：1000 × (键 1 KiB + XML 包装) ≈ 1.1 MiB，取 4 MiB 留余量。
const maxDeleteObjectsBody = 4 << 20

// deleteObjectsRequest 是 `<Delete>` 请求体（只取用到的字段）。
type deleteObjectsRequest struct {
	Quiet   bool `xml:"Quiet"`
	Objects []struct {
		Key string `xml:"Key"`
	} `xml:"Object"`
}

// s3DeleteObjects 处理 `POST /s3/<bucket>?delete`。
func (s *Service) s3DeleteObjects(w http.ResponseWriter, r *http.Request) {
	if !s3RequireAuthHeader(w, r) {
		return
	}
	body, ok := s.readBatchDeleteBody(w, r)
	if !ok {
		return
	}
	owner := s.s3AuthOwner(w, r, body)
	if owner == "" {
		return
	}
	tnt := s.TenantFor(owner, r)
	if tnt == nil || tnt.Root() == nil {
		http.Error(w, msgS3VolumeUnavailable, http.StatusBadRequest)
		return
	}
	if rejectBadContentMD5(w, r, body) {
		return
	}
	var req deleteObjectsRequest
	if err := xml.Unmarshal(body, &req); err != nil {
		http.Error(w, "s3: Delete 请求体不是合法 XML", http.StatusBadRequest)
		return
	}
	if len(req.Objects) == 0 {
		http.Error(w, "s3: Delete 请求体缺少 Object", http.StatusBadRequest)
		return
	}
	if len(req.Objects) > maxDeleteObjectsKeys {
		http.Error(w, "s3: 单次 DeleteObjects 最多 1000 个键", http.StatusBadRequest)
		return
	}
	s.writeDeleteObjectsResult(w, r, tnt, owner, req)
}

// readBatchDeleteBody 读取并校验请求体上限（超限 413，读失败 400）。
func (s *Service) readBatchDeleteBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if r.Body == nil {
		http.Error(w, "s3: Delete 请求体为空", http.StatusBadRequest)
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDeleteObjectsBody))
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "s3: Delete 请求体超过上限", http.StatusRequestEntityTooLarge)
			return nil, false
		}
		http.Error(w, "s3: Delete 请求体读取失败", http.StatusBadRequest)
		return nil, false
	}
	return body, true
}

// writeDeleteObjectsResult 逐键删除并写出 `<DeleteResult>`（恒 200）。
func (s *Service) writeDeleteObjectsResult(w http.ResponseWriter, r *http.Request, tnt *storage.Tenant, owner string, req deleteObjectsRequest) {
	volName, _ := r.Context().Value(s3BucketCtxKey{}).(string)
	var out strings.Builder
	out.WriteString(`<?xml version="1.0" encoding="UTF-8"?><DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	for _, obj := range req.Objects {
		key := obj.Key
		if msg, code, ok := s.deleteOneS3Object(r, tnt, owner, volName, key); !ok {
			out.WriteString(`<Error><Key>` + XMLEscapeText(key) + `</Key><Code>` + XMLEscapeText(code) + `</Code><Message>` +
				XMLEscapeText(msg) + `</Message></Error>`)
			continue
		}
		if !req.Quiet {
			out.WriteString(`<Deleted><Key>` + XMLEscapeText(key) + `</Key></Deleted>`)
		}
	}
	out.WriteString(`</DeleteResult>`)
	w.Header().Set(headerContentType, "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, out.String())
}

// deleteOneS3Object 删除单个键：不可删除（路径非法/删除失败）返回错误三元组，成功返回 ok。
//
// 「不存在」按 S3 语义视为成功（DeleteObject 幂等）：AllowMissing=true 让内核把 absent
// 也当成功；这也是 `aws s3 rm` 对已消失键不报错的原因。
func (s *Service) deleteOneS3Object(r *http.Request, tnt *storage.Tenant, owner, volName, key string) (msg, code string, ok bool) {
	if key == "" {
		return "键为空", "InvalidArgument", false
	}
	rel, relOK := tnt.UserRel(key)
	if !relOK {
		return "路径非法", "InvalidArgument", false
	}
	// S3 键空间扁平：目录前缀不是对象（`dir` 下有 `dir/...` 时）⇒ 删除按幂等成功且绝不删目录
	// 内容（与单对象 DELETE 同判据；否则 DeleteFile 会把它当文件校验失败 → 响应 <Error>）。
	if tnt != nil && tnt.Root() != nil {
		if fi, serr := tnt.Root().Stat(rel); serr == nil && fi != nil && fi.IsDir() {
			return "", "", true
		}
	}
	remotePath := strings.TrimPrefix(rel, tnt.UserRoot()+"/")
	_, derr := s.d.FileService().DeleteFile(r.Context(), files.DeleteFileInput{
		Owner: owner, RemotePath: remotePath, ExplicitVol: volName,
		AllowMissing: true, SkipChecksumVerify: true,
	})
	if derr != nil {
		if he, isHE := derr.(*files.HTTPError); isHE {
			return he.Message, "InternalError", false
		}
		return "删除失败", "InternalError", false
	}
	return "", "", true
}
