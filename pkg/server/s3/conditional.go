// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// conditional.go 实现 S3 的**条件写与条件删除**（乐观并发控制）：
//
//   - `PUT` + `If-None-Match: *`：**仅当对象不存在时**创建（并发上传同一键时只有一个成功）；
//   - `PUT` + `If-None-Match: "<etag>"`：当前 ETag 与之相同则拒绝（412）；
//   - `PUT` / `DELETE` + `If-Match: "<etag>"`：当前 ETag 不匹配（或不可知）则拒绝（412）。
//
// 为什么必须：这是 S3 上唯一的**原子并发保护**。缺了它，两个客户端同时写同一键时
// 后写者静默覆盖前写者，而且双方都收到 200 —— 谁也不知道自己覆盖了别人。
//
// 实现方式：
//   - 创建语义用写内核的 `Exclusive`（O_EXCL 新建，**由内核保证原子性**），已存在 ⇒ 412；
//     由于 `Exclusive` 不建 sidecar，成功后像 multipart complete 一样显式补 `WriteMeta`
//     （并带上 `s3_etag`，保证 HEAD/GET 的 ETag 与本次响应一致）。
//   - `If-Match` 走「读 sidecar ETag → 比对 → 再写/删」；ETag 不可知（无 sidecar）时
//     **fail-closed 拒绝**（不能假装匹配——那等于放弃并发保护）。
package s3

import (
	"bytes"
	"errors"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// errPreconditionFailed 是条件请求不满足时的哨兵（调用方据此回 412）。
var errPreconditionFailed = errors.New("s3: 前置条件不满足")

// checkIfMatch 校验 `If-Match`（当前 ETag 必须等于其中之一）。空头 ⇒ 不约束。
func (s *Service) checkIfMatch(r *http.Request, tnt *storage.Tenant, rel string) error {
	want := strings.TrimSpace(r.Header.Get("If-Match"))
	if want == "" {
		return nil
	}
	current := s.s3ObjectETag(r.Context(), tnt.Root(), rel)
	if ifMatchNotSatisfied(want, current) {
		// 当前对象没有可信 ETag ⇒ 无法证明匹配 ⇒ 拒绝（否则条件写退化为无条件写）。
		return errPreconditionFailed
	}
	return nil
}

// normalizeETagWeak 按 RFC 7232 弱比较归一 ETag：剥 W/ 前缀与引号。
// 仅用于 If-None-Match（弱比较）；If-Match 必须强比较（弱校验器永不匹配）。
func normalizeETagWeak(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "W/")
	return strings.Trim(s, `"`)
}

// ifMatchNotSatisfied 判断 If-Match 列表是否不匹配当前 ETag（* 匹配任意可信 ETag）。
// current 为空（无 sidecar/未知）时 fail-closed：无法证明匹配 ⇒ 不满足。
func ifMatchNotSatisfied(header, current string) bool {
	header = strings.TrimSpace(header)
	if header == "" {
		return false
	}
	if current == "" {
		return true
	}
	for cand := range strings.SplitSeq(header, ",") {
		tok := strings.TrimSpace(cand)
		if tok == "*" || NormalizeETag(tok) == NormalizeETag(current) {
			return false
		}
	}
	return true
}

// checkIfNoneMatch 校验 `If-None-Match`（当前 ETag 不得等于其中之一；`*` 表示「必须不存在」）。
//
// 返回 (mustCreateOnly, error)：`*` 时调用方应走 O_EXCL 创建路径。
func (s *Service) checkIfNoneMatch(r *http.Request, tnt *storage.Tenant, rel string) (bool, error) {
	raw := strings.TrimSpace(r.Header.Get("If-None-Match"))
	if raw == "" {
		return false, nil
	}
	current := s.s3ObjectETag(r.Context(), tnt.Root(), rel)
	exists := s.s3ObjectExists(tnt.Root(), rel)
	if headerHasWildcard(raw) {
		if exists {
			return false, errPreconditionFailed
		}
		return true, nil // 必须走原子创建路径
	}
	if current == "" {
		// 对象存在但无可信 ETag：无法证明「当前 ETag 不等于请求值」⇒ fail-closed 412
		// （与 If-Match 同口径；否则未知 ETag 会被当成不匹配而并发覆盖既有对象）。
		if exists {
			return false, errPreconditionFailed
		}
		return false, nil
	}
	for cand := range strings.SplitSeq(raw, ",") {
		if normalizeETagWeak(strings.TrimSpace(cand)) == normalizeETagWeak(current) {
			return false, errPreconditionFailed
		}
	}
	return false, nil
}

// headerHasWildcard 判断 If-None-Match 列表里是否有独立 `*` 通配符 token。
// 不能直接 strings.Contains(raw,"*")：引号内 ETag 合法字符允许含 `*`（如 `"abc*def"`），
// 误判通配符会对「不匹配的特定 ETag」错误回 412。
func headerHasWildcard(raw string) bool {
	for cand := range strings.SplitSeq(raw, ",") {
		if strings.TrimSpace(cand) == "*" {
			return true
		}
	}
	return false
}

// s3ObjectExists 判断 bucket 内对象是否存在（目录不算对象）。
func (s *Service) s3ObjectExists(root *storage.Root, rel string) bool {
	fi, err := root.Stat(rel)
	return err == nil && fi != nil && !fi.IsDir()
}

// isConflictError 判断写内核是否因「已存在」返回 409（O_EXCL 语义）。
//
// 判定用 **HTTPError.Status**（类型化字段），不绑文案：`Exclusive` 的已存在错误是
// 写内核的固定 409 分支。
func isConflictError(err error) bool {
	he, ok := errors.AsType[*files.HTTPError](err)
	return ok && he.Status == http.StatusConflict
}

// writePutPreconditionFailed 回 412（PreconditionFailed）。
func writePutPreconditionFailed(w http.ResponseWriter) {
	http.Error(w, "s3: 前置条件不满足（If-Match/If-None-Match/If-Unmodified-Since）", http.StatusPreconditionFailed)
}

// writeObjectWithMeta 写对象并在 `Exclusive` 模式下补 sidecar（含 `s3_etag`）。
//
// 为什么需要：`Exclusive`（O_EXCL）是唯一**原子**的「不存在才创建」原语，但它按归档语义
// **不建 sidecar**；S3 的对象必须有 sidecar（HEAD/GET 的 ETag 与读校验都依赖它）⇒ 成功后
// 显式补写，与 multipart complete 的「到达即建」同一模式。
func (s *Service) writeObjectWithMeta(r *http.Request, owner string, tnt *storage.Tenant, rel string, body []byte, etag string, exclusive bool) error {
	volName, _ := r.Context().Value(s3BucketCtxKey{}).(string)
	remotePath := strings.TrimPrefix(rel, tnt.UserRoot()+"/")
	_, werr := s.d.FileService().WriteTarget(r.Context(), files.WriteTargetInput{
		Owner: owner, RemotePath: remotePath, Volume: volName,
		Verify: false, ClientSize: int64(len(body)), Exclusive: exclusive,
		MetaExtra: map[string]any{MetaETagKey: etag},
	}, bytes.NewReader(body))
	if werr != nil {
		return werr
	}
	if !exclusive {
		return nil // 普通写由写内核落 sidecar
	}
	if s.d.Meta == nil {
		return nil
	}
	if mErr := s.d.Meta.WriteMeta(r.Context(), owner, tnt.Root(), rel, map[string]any{MetaETagKey: etag}); mErr != nil {
		// 与 multipart complete 同口径：meta 失败不阻断成功响应（读侧将不校验）。
		s.d.Logger.Warn("s3: 条件创建后 sidecar 落盘失败（读侧将不校验）", "rel", rel, "error", mErr)
	}
	return nil
}
