// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// conditional.go 给 WebDAV 面补上**条件请求**（RFC 7232）与**强 ETag**。
//
// 缺口（2026-12-04 审计）：
//   - `golang.org/x/net/webdav` 的 PUT **不处理** `If-Match` / `If-None-Match`
//     （上游源码里是明确的 TODO）⇒ 两个客户端同时写同一文件时后写者**静默覆盖**前写者；
//     客户端从 PROPFIND 拿到 ETag 后用 `If-Match` 提交的做法完全失效。
//   - ETag 默认由 `mtime+size` 派生（上游 `findETag` 的启发式）⇒ 同大小且同 mtime 的不同内容
//     得到同一个 ETag，`If-Match`/`304` 会**误判为同一版本**。
//
// 实现：
//   - `webdavFileInfo` 实现上游的 `webdav.ETager`：有内容校验和时返回**强 ETag**（来自
//     `sync.Entry.Checksum`），没有则回退上游启发式（保持零回归）。
//   - `conditionalHandler` 包装 `webdav.Handler`：对**不安全方法**（PUT/DELETE/COPY/MOVE/
//     PROPPATCH）先校验 `If-Match` / `If-None-Match` / `If-Unmodified-Since`，不满足 ⇒ 412，
//     满足或未携带则原样交给上游 handler（锁、路径、响应形状都仍由上游负责）。
package webdavcore

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"golang.org/x/net/webdav"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/sync"
)

// ErrPreconditionFailed 是本包的条件请求失败哨兵（测试与调用方断言用）。
var ErrPreconditionFailed = errors.New("webdav: 前置条件不满足")

// conditionalHandler 在委托上游 handler 之前校验条件请求头。
type conditionalHandler struct {
	next http.Handler
	fs   sync.FS
}

func (h conditionalHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r = normalizeRangeRequest(r)
	if isUnsafeMethod(r.Method) && hasPreconditions(r.Header) {
		if err := h.checkPreconditions(r); err != nil {
			http.Error(w, "412 前置条件不满足（If-Match / If-None-Match / If-Unmodified-Since）",
				http.StatusPreconditionFailed)
			return
		}
	}
	if r.Method == "MOVE" || r.Method == "COPY" {
		h.serveMoveCopy(w, r)
		return
	}
	h.next.ServeHTTP(w, r)
}

// normalizeRangeRequest 归一 GET/HEAD 的零长度后缀 Range（bytes=-0 → 不可满足 ⇒ 416）。
func normalizeRangeRequest(r *http.Request) *http.Request {
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || r.Header.Get("Range") == "" {
		return r
	}
	hdr := r.Header.Get("Range")
	norm := httpx.NormalizeRangeHeaderForSize(hdr, 1<<63-1)
	if norm == hdr {
		return r
	}
	r = r.Clone(r.Context())
	r.Header.Set("Range", norm)
	return r
}

// serveMoveCopy 做 MOVE/COPY 预检并按需直接回包（404/409）。
func (h conditionalHandler) serveMoveCopy(w http.ResponseWriter, r *http.Request) {
	switch h.checkMoveCopy(r) {
	case http.StatusNotFound:
		http.Error(w, "404 源不存在", http.StatusNotFound)
		return
	case http.StatusConflict:
		http.Error(w, "409 目标父集合不存在", http.StatusConflict)
		return
	case http.StatusForbidden:
		http.Error(w, "403 目标非法（不得为源自身、源集合子树或源祖先/根）", http.StatusForbidden)
		return
	}
	h.next.ServeHTTP(w, r)
}

// checkMoveCopy 做 MOVE/COPY 的 RFC 4918 前置修正与校验（返回 0 表示继续）：
//   - `Overwrite` 缺省 = T（RFC 4918 §9.8.4/§10.6；上游 x/net MOVE 把缺省当 false ⇒ 误 412）；
//   - 源不存在 ⇒ 404（上游 moveFiles 把 Rename 错误一律 403，客户端无法区分）；
//   - 目标父集合不存在 ⇒ 409（上游 MOVE 同样落 403）。
func (h conditionalHandler) checkMoveCopy(r *http.Request) int {
	if strings.TrimSpace(r.Header.Get("Overwrite")) == "" {
		r.Header.Set("Overwrite", "T")
	}
	entry, err := h.fs.Stat(r.Context(), cleanRel(r.URL.Path))
	if (err == nil && entry == nil) || os.IsNotExist(err) {
		return http.StatusNotFound
	}
	if err != nil {
		return 0 // 其它错误交上游按原语义处理
	}
	dest := strings.TrimSpace(r.Header.Get("Destination"))
	if dest == "" {
		return 0
	}
	u, perr := url.Parse(dest)
	if perr != nil {
		return 0
	}
	srcRel := cleanRel(r.URL.Path)
	dstRel := cleanRel(u.Path)
	// 目标为源自身/源子树（RFC 4918 §9.8.5/§9.9.4；上游 x/net copyFiles 未防护 TODO）或
	// 源祖先（Overwrite 缺省 T 时上游先 RemoveAll(dst) 会把源一起删掉）⇒ 预检 403。
	if copyMoveTargetRejected(entry, srcRel, dstRel) {
		return http.StatusForbidden
	}
	parent := path.Dir(dstRel)
	if parent == "." || parent == "" || parent == "/" {
		return 0
	}
	pe, perr := h.fs.Stat(r.Context(), parent)
	if perr != nil {
		if os.IsNotExist(perr) {
			return http.StatusConflict
		}
		return 0
	}
	if pe == nil || !pe.IsDir {
		return http.StatusConflict
	}
	return 0
}

// copyMoveTargetRejected 判断 COPY/MOVE 目标是否必须拒绝（403）：
//
//  1. 源为集合时的自身或自身子树（RFC 4918 §9.8.5/§9.9.4；上游 copyFiles 自复制会递归到
//     1000 层后 500 并在源内留脏目录）；
//  2. 目标是源自身或源的祖先（含根）：上游 Overwrite=T（缺省）时先 RemoveAll(dst)，而源就在
//     dst 里 ⇒ 源被先删，随后 Rename/Open 源失败（403）——响应看似拒绝但数据已丢失。
func copyMoveTargetRejected(entry *sync.Entry, srcRel, dstRel string) bool {
	if entry != nil && entry.IsDir {
		if dstRel == srcRel || srcRel == "" || strings.HasPrefix(dstRel, srcRel+"/") {
			return true
		}
	}
	if dstRel == srcRel {
		return true
	}
	return dstRel == "" || strings.HasPrefix(srcRel, dstRel+"/")
}

// isUnsafeMethod 判断方法是否可能修改资源（条件请求只对这些方法有意义）。
func isUnsafeMethod(method string) bool {
	switch method {
	case http.MethodPut, http.MethodDelete, http.MethodPost, "COPY", "MOVE", "PROPPATCH", "MKCOL":
		return true
	}
	return false
}

// hasPreconditions 判断请求是否携带本包装关心的条件头。
func hasPreconditions(h http.Header) bool {
	return h.Get("If-Match") != "" || h.Get("If-None-Match") != "" || h.Get("If-Unmodified-Since") != ""
}

// checkPreconditions 按 RFC 7232 §6 优先级校验条件头；返回 ErrPreconditionFailed 表示应回 412。
//
// 语义（与 HTTP 一致）：
//   - `If-Match: *` 要求资源**存在**；`If-Match: "<etag>"` 要求当前 ETag 匹配（不匹配/不可知 ⇒ 失败）；
//   - `If-Match` 存在时**忽略** `If-Unmodified-Since`（RFC 7232 §3.4/§6）；
//   - `If-Unmodified-Since` 要求当前 mtime **不晚于**该时间（在 `If-None-Match` 之前求值）；
//   - `If-None-Match: *` 要求资源**不存在**；`"<etag>"` 要求当前 ETag 不匹配。
func (h conditionalHandler) checkPreconditions(r *http.Request) error {
	entry, err := h.fs.Stat(r.Context(), cleanRel(r.URL.Path))
	if err != nil && !os.IsNotExist(err) {
		// 存在性探测失败（非 NotExist）⇒ 状态未知，条件写 fail-closed（412）：
		// 旧实现把任意 Stat 错误都当「不存在」，If-None-Match:* / IUS 被放行，
		// 若上游随后 Stat 成功就会覆盖既有内容。
		return ErrPreconditionFailed
	}
	exists := err == nil && entry != nil
	current := ""
	if exists {
		current = etagOfEntry(entry)
	}
	if err := checkIfMatch(r, exists, current); err != nil {
		return err
	}
	if strings.TrimSpace(r.Header.Get("If-Match")) == "" {
		if err := checkIfUnmodifiedSince(r, exists, entry); err != nil {
			return err
		}
	}
	return checkIfNoneMatch(r, exists, current)
}

// checkIfMatch 校验 `If-Match`：要求资源存在且当前 ETag 匹配其中之一（`*` = 任意存在资源）。
func checkIfMatch(r *http.Request, exists bool, current string) error {
	im := strings.TrimSpace(r.Header.Get("If-Match"))
	if im == "" {
		return nil
	}
	if !exists || !etagListMatchesStrong(im, current) {
		return ErrPreconditionFailed
	}
	return nil
}

// checkIfNoneMatch 校验 `If-None-Match`：`*` 要求不存在；`"<etag>"` 要求当前 ETag 不匹配。
func checkIfNoneMatch(r *http.Request, exists bool, current string) error {
	inm := strings.TrimSpace(r.Header.Get("If-None-Match"))
	if inm == "" {
		return nil
	}
	for cand := range strings.SplitSeq(inm, ",") {
		if strings.TrimSpace(cand) != "*" {
			continue
		}
		if exists {
			return ErrPreconditionFailed
		}
		return nil
	}
	if current != "" && etagListMatches(inm, current) {
		return ErrPreconditionFailed
	}
	return nil
}

// checkIfUnmodifiedSince 校验 `If-Unmodified-Since`：资源 mtime 不得晚于该时间。
func checkIfUnmodifiedSince(r *http.Request, exists bool, entry *sync.Entry) error {
	ius := r.Header.Get("If-Unmodified-Since")
	if ius == "" || !exists || entry == nil {
		return nil
	}
	t, perr := http.ParseTime(ius)
	if perr != nil {
		return nil // 非法时间按「忽略」处理（RFC 7232 §3.4）
	}
	if time.Unix(0, entry.MTime).Truncate(time.Second).After(t) {
		return ErrPreconditionFailed
	}
	return nil
}

// etagListMatches 判断逗号分隔的 ETag 列表是否匹配当前 ETag（`*` 视为匹配任意存在资源）。
//
// 注意：`etagOfEntry` 对**已存在**的条目恒返回非空值（强 checksum 或 mtime+size 启发式），
// 因此这里不需要「不可知」分支——但同理，无 checksum 时校验器是**弱**的（不同内容若 mtime+size
// 相同会得到同一 ETag）。这一点与上游 `findETag` 一致，属于协议适配的已知取舍。
func etagListMatches(list, current string) bool {
	for cand := range strings.SplitSeq(list, ",") {
		tok := strings.TrimSpace(cand)
		if tok == "" {
			continue
		}
		if normalizeETag(tok) == normalizeETag(current) {
			return true
		}
	}
	return false
}

// etagListMatchesStrong 实现 If-Match 的强比较（RFC 7232 §3.1）：`*` 匹配存在资源；
// 弱校验器（`W/"..."`）永不匹配；其余按实体标签比较。
func etagListMatchesStrong(list, current string) bool {
	for cand := range strings.SplitSeq(list, ",") {
		tok := strings.TrimSpace(cand)
		if tok == "" {
			continue
		}
		if tok == "*" {
			return true
		}
		if strings.HasPrefix(tok, "W/") {
			continue
		}
		if normalizeETag(tok) == normalizeETag(current) {
			return true
		}
	}
	return false
}

// normalizeETag 去掉弱校验前缀与引号，便于比较（客户端常省略引号或被中间层改写）。
func normalizeETag(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "W/")
	return strings.Trim(s, `"`)
}

// etagOfEntry 返回条目的 ETag：有内容校验和 ⇒ 强 ETag（`"<checksum>"`），否则回退
// 上游 `mtime+size` 启发式（保证与 PROPFIND 的 getetag 完全同源）。
func etagOfEntry(e *sync.Entry) string {
	if e == nil {
		return ""
	}
	if e.Checksum != "" {
		return `"` + e.Checksum + `"`
	}
	return legacyETag(e.MTime, e.Size)
}

// legacyETag 复刻上游 `findETag` 的启发式：`"<mtime ns hex><size hex>"`。
func legacyETag(mtimeNano, size int64) string {
	const hexDigits = "0123456789abcdef"
	buf := make([]byte, 0, 20)
	for _, v := range []int64{mtimeNano, size} {
		var tmp [16]byte
		i := len(tmp)
		if v == 0 {
			i--
			tmp[i] = '0'
		}
		for v > 0 {
			i--
			tmp[i] = hexDigits[v&0xf]
			v >>= 4
		}
		buf = append(buf, tmp[i:]...)
	}
	return `"` + string(buf) + `"`
}

// webdavETag 是上游 `webdav.ETager` 的实现：让 PROPFIND 的 `<getetag>` 与条件请求用同一值。
type webdavETag struct{ entry sync.Entry }

// ETag 实现 webdav.ETager。
func (w webdavETag) ETag(context.Context) (string, error) {
	if w.entry.Checksum == "" {
		return "", webdav.ErrNotImplemented // 交回上游启发式（零回归）
	}
	return `"` + w.entry.Checksum + `"`, nil
}
