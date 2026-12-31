// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotefs

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpjson"
)

// remote_block.go 实现写面块级会话端点（roadmap 4.3 P2 跨 FS 块级 v2）：
// A 侧引擎对远端目标做块级差异写时经写面链路调 open/write/close。
// 授权复用 write 面 authorize（同一白名单面）；块语义委派 files.BlockWrite 会话。

// serveBlock 统一走「授权 → 委派 → 审计」三步（与写面 serve 同构）。
func (wh *remoteWriteHandler) serveBlock(w http.ResponseWriter, r *http.Request, op string) {
	tgt, _, ok := wh.authorize(w, r, "write")
	if !ok {
		return
	}
	q := r.URL.Query()
	switch op {
	case "block_open":
		wh.serveBlockOpen(w, r, tgt, q)
	case "block_write":
		wh.serveBlockWrite(w, r, q)
	case "block_close":
		wh.serveBlockClose(w, r, q)
	}
}

// serveBlockOpen 处理 block_open（size 必填、mtime 可选，均严格解析）。
//
// size 解析失败**不得**当 0 继续：size=0 的会话在 close 时把目标文件截成 0 字节（数据丢失）。
func (wh *remoteWriteHandler) serveBlockOpen(w http.ResponseWriter, r *http.Request, tgt *remoteTarget, q url.Values) {
	size, ok := parseBlockIntParam(w, q, "size", true)
	if !ok {
		return
	}
	mtime, ok := parseBlockIntParam(w, q, "mtime", false)
	if !ok {
		return
	}
	id, err := wh.d.Files().OpenBlockWrite(r.Context(), tgt.owner, tgt.path, tgt.vol.Name, size, mtime)
	if err != nil {
		writeRemoteFilesError(w, err)
		return
	}
	httpjson.Send(w, http.StatusOK, map[string]string{"block_id": id})
}

// serveBlockWrite 处理 block_write（offset 必填，严格解析：解析失败当 0 会覆盖块首）。
func (wh *remoteWriteHandler) serveBlockWrite(w http.ResponseWriter, r *http.Request, q url.Values) {
	id := strings.TrimSpace(q.Get("id"))
	offset, ok := parseBlockIntParam(w, q, "offset", true)
	if !ok {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBlockWriteBytes))
	if err != nil {
		writeRemoteFilesError(w, err)
		return
	}
	if err := wh.d.Files().WriteBlock(r.Context(), id, offset, body); err != nil {
		writeRemoteFilesError(w, err)
		return
	}
	httpjson.Send(w, http.StatusOK, map[string]string{"ok": "written"})
}

// serveBlockClose 处理 block_close。
func (wh *remoteWriteHandler) serveBlockClose(w http.ResponseWriter, r *http.Request, q url.Values) {
	id := strings.TrimSpace(q.Get("id"))
	if err := wh.d.Files().CloseBlockWrite(r.Context(), id); err != nil {
		writeRemoteFilesError(w, err)
		return
	}
	httpjson.Send(w, http.StatusOK, map[string]string{"ok": "closed"})
}

// msgBadBlockParam 是块面参数错误的文案（与写面错误回包一致，不泄露内部细节）。
const msgBadBlockParam = "bad request"

// parseBlockIntParam 严格解析块级写面的整型查询参数（非负）。
//
// required=false 时缺失视为 0（如可选的 mtime）；required=true 时缺失即 400。
// 任何解析失败 / 负数一律 400（fail-closed）：块面参数错不能「默认 0 继续」——
// size=0 会让 close 把目标截成 0 字节，offset=0 会把块覆盖到块首。
func parseBlockIntParam(w http.ResponseWriter, q url.Values, name string, required bool) (int64, bool) {
	raw := strings.TrimSpace(q.Get(name))
	if raw == "" {
		if required {
			writeRemoteError(w, http.StatusBadRequest, msgBadBlockParam)
			return 0, false
		}
		return 0, true
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		writeRemoteError(w, http.StatusBadRequest, msgBadBlockParam)
		return 0, false
	}
	return v, true
}

// maxBlockWriteBytes 是单块写 body 上限（默认块 1 MiB；留余量）。
const maxBlockWriteBytes = 8 << 20
