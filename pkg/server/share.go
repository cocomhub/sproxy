// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// share.go 是分享域的 **HTTP 面**（创建/访问/列表/撤销）。存储实现已下沉
// pkg/server/share；本文件只做请求解析、源解析与响应写出。

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/iocopy"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/server/share"
)

func (h *Handlers) createShareHandler(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, share.MaxShareBodySize)

	req, ok := h.parseShareCreateRequest(w, r)
	if !ok {
		return
	}
	if req.Filename == "" {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: "filename 不能为空"}, http.StatusBadRequest)
		return
	}
	remotePath, err := pathguard.ValidateFilePath(req.Filename)
	if err != nil {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: errMsgInvalidFilename}, http.StatusBadRequest)
		return
	}

	owner, src, ok := h.resolveShareSource(w, r, remotePath, req.Volume)
	if !ok {
		return
	}
	if !h.validateShareSourceFile(w, src) {
		return
	}
	ttl, ok := resolveShareTTL(w, req.TTL)
	if !ok {
		return
	}

	// 访问口令：只存 scrypt 哈希（明文不落盘、不入审计）。
	pwHash, pwErr := share.HashSharePassword(req.Password)
	if pwErr != nil {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: "口令加密失败"}, http.StatusInternalServerError)
		return
	}
	link, err := h.shareStore.Create(share.Spec{
		Filename: req.Filename, TenantID: src.TenantID, Rel: src.Rel, Volume: src.Volume,
		Owner: ActorFrom(r.Context()),
		TTL:   ttl, MaxDownloads: req.MaxDownloads, OneTime: req.OneTime, ReadOnly: req.ReadOnly,
		WatermarkSeed: req.Watermark, PasswordHash: pwHash,
	})
	if err != nil {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: "创建分享链接失败"}, http.StatusInternalServerError)
		return
	}

	// 分享创建 = 授权变更——发布 share 事件供订阅者感知（fileEvent 载荷只带
	// action/owner/rel/size，**不含 token/password**，无泄露风险）。
	// size = 分享文件大小；rel 去 user/ 前缀（与事件流既有形态一致）。
	h.eventBus().Publish(files.EventShare, owner, strings.TrimPrefix(src.Rel, "user/"), src.Size)

	// 分享创建 = 授权变更（安全敏感）⇒ 必须审计（object 用 token，detail 记文件名）。
	h.RecordAudit(r.Context(), AuditEvent{
		Action: "share_create", ObjectType: "share", Object: link.Token, Result: AuditResultSuccess,
		Detail: "file=" + link.Filename,
	})

	sendJSONResponse(w, share.CreateResponse{
		Success:      true,
		Token:        link.Token,
		Filename:     link.Filename,
		CreatedAt:    link.CreatedAt.Format(time.RFC3339),
		ExpiresAt:    link.ExpiresAt.Format(time.RFC3339),
		MaxDownloads: link.MaxDownloads,
		OneTime:      link.OneTime,
		ReadOnly:     link.ReadOnly,
	}, http.StatusOK)
}

// parseShareCreateRequest 解析分享创建请求体并校验 body 完整性（I-3：读满触发 bodyValidator EOF 哈希校验）。
func (h *Handlers) parseShareCreateRequest(w http.ResponseWriter, r *http.Request) (*shareCreateRequest, bool) {
	var req shareCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: "请求体解析失败"}, http.StatusBadRequest)
		return nil, false
	}
	// I-3：读完全部 body 触发 bodyValidator EOF 哈希校验（Decode 不读到 EOF）。
	if err := drainAndVerifyBody(r); err != nil {
		sendJSONResponse(w, UploadResponse{Success: false, Message: msgBadRequest}, http.StatusBadRequest)
		return nil, false
	}
	return &req, true
}

// resolveShareSource 解析分享创建请求的文件定位：owner 归一化 + **跨卷源定位**
// （本地卷租户根 / 外部卷 FS，含 `secretdata` 加密卷）。
//
// 缺陷修复（2026-10-21）：此前只经 `locateOwnerFile`（**本地卷租户根**）定位 ⇒ 外部卷
// （加密卷/网盘卷/S3）上的文件创建分享恒 404。现在按 `hint`（请求体/查询参数 `volume`）
// 或自动定位（本地卷优先，未命中再扫 owner 视图内外部卷）。
func (h *Handlers) resolveShareSource(w http.ResponseWriter, r *http.Request, remotePath, hint string) (owner string, src *ownerSource, ok bool) {
	owner = normalizeOwner(ownerFromRequest(r))
	tnt0 := h.tenantFor(owner)
	if tnt0 == nil || tnt0.Root() == nil {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: errMsgInvalidPath}, http.StatusBadRequest)
		return "", nil, false
	}
	rel, relOK := tnt0.UserRel(remotePath)
	if !relOK {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: errMsgInvalidPath}, http.StatusBadRequest)
		return "", nil, false
	}
	if hint == "" {
		hint = r.URL.Query().Get("volume")
	}
	resolved, found := h.resolveOwnerSource(r.Context(), owner, rel, hint)
	if !found || resolved == nil {
		// 文件不在 owner 卷视图内（ACL 收紧/卷未装配）⇒ 404 fail-closed（内容不可经 token 流出）。
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: errMsgFileNotFound}, http.StatusNotFound)
		return "", nil, false
	}
	return owner, resolved, true
}

// validateShareSourceFile 校验分享源文件可读（本地卷拒绝符号链接/目录；外部卷在源定位阶段
// 已 Stat 命中且非目录）。
func (h *Handlers) validateShareSourceFile(w http.ResponseWriter, src *ownerSource) bool {
	if src == nil {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: errMsgFileNotFound}, http.StatusNotFound)
		return false
	}
	if src.Local != nil {
		// 符号链接拒绝 + 存在性校验：Lstat 不跟随链接，一次完成两者。
		fi, lstatErr := src.Local.Lstat(src.Rel)
		if lstatErr != nil {
			if os.IsNotExist(lstatErr) {
				sendJSONResponse(w, share.CreateResponse{Success: false, Message: errMsgFileNotFound}, http.StatusNotFound)
			} else {
				sendJSONResponse(w, share.CreateResponse{Success: false, Message: "无法访问文件"}, http.StatusInternalServerError)
			}
			return false
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			sendJSONResponse(w, share.CreateResponse{Success: false, Message: "不支持分享符号链接"}, http.StatusBadRequest)
			return false
		}
		if fi.IsDir() {
			sendJSONResponse(w, share.CreateResponse{Success: false, Message: "不支持分享目录"}, http.StatusBadRequest)
			return false
		}
		src.Size = fi.Size()
	}
	// 校验可读：立即打开并关闭（分享只存定位，不保留句柄——访问时重新解析，TOCTOU 收敛）。
	f, openErr := src.OpenRead(context.Background())
	if openErr != nil {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: "无法访问文件"}, http.StatusInternalServerError)
		return false
	}
	_ = f.Close()
	return true
}

// resolveShareTTL 解析并限制分享 TTL：缺省 24h，超过 share.MaxShareTTL 取上限，非法返回错误回包。
//
// **接受的写法**（缺陷修复 2026-11-25）：
//   - Go duration：`90m` / `24h` / `168h`；
//   - `d` / `w` 后缀：`7d` / `2w`（Go 不认，人类最常用）；
//   - **纯数字 = 天数**：`7` —— Web UI「有效期」下拉传的就是它；旧实现只认 duration
//     ⇒ `{"ttl":7}` 直接被 JSON 解码拒绝（"请求体解析失败"），v2 创建分享从未成功过。
func resolveShareTTL(w http.ResponseWriter, ttlStr string) (time.Duration, bool) {
	ttl := 24 * time.Hour
	s := strings.TrimSpace(ttlStr)
	if s == "" {
		return ttl, true
	}
	d, ok := parseShareTTL(s)
	if !ok {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: "无效的 TTL 格式（支持 90m/24h/7d/2w/7）"}, http.StatusBadRequest)
		return 0, false
	}
	if d <= 0 {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: "TTL 必须大于 0"}, http.StatusBadRequest)
		return 0, false
	}
	return min(d, share.MaxShareTTL), true
}

// parseShareTTL 把「Go duration / d / w / 纯数字天」统一解析为正时长。
func parseShareTTL(s string) (time.Duration, bool) {
	if d, err := time.ParseDuration(s); err == nil {
		return d, true
	}
	unit := s[len(s)-1]
	body := s[:len(s)-1]
	switch unit {
	case 'd', 'D':
		if n, err := strconv.ParseFloat(body, 64); err == nil {
			return time.Duration(n * float64(24*time.Hour)), true
		}
	case 'w', 'W':
		if n, err := strconv.ParseFloat(body, 64); err == nil {
			return time.Duration(n * float64(7*24*time.Hour)), true
		}
	}
	// 纯数字 = 天（UI 下拉语义）。
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		return time.Duration(n * float64(24*time.Hour)), true
	}
	return 0, false
}

// accessShareHandler 处理 GET /s/{token}，直接流式传输文件内容。
func (h *Handlers) accessShareHandler(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if token == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}

	src, link, ok := h.resolveShareAccess(w, r, token)
	if !ok {
		return
	}

	// 派生内容（?transform=thumb&watermark=<seed>）：与 /download 共用同一实现。
	// 旧实现直接 io.Copy 原文件 ⇒ 文档声称的缩略图/水印在分享面从未生效（实测缺陷 2026-11-25）。
	if r.URL.Query().Get("transform") != "" {
		// 分享级响应头（只读/水印/来源策略）在派生响应上同样必须可见，否则客户端无法
		// 得知该分享带水印（旧实现只在原始流式分支设置）。
		h.setShareHeaders(w, link)
		if dp, dpOK := h.shareDownloadPath(src, link, r); dpOK && h.fileService().ServeTransform(w, r, dp) {
			return
		}
		// 外部卷/无租户根：派生只支持本地卷 → 明确 501（不得静默回原文件）。
		sendJSONResponse(w, UploadResponse{Success: false, Message: "分享派生内容仅支持本地卷文件"}, http.StatusNotImplemented)
		return
	}

	// 直接流式传输文件，不暴露文件路径。
	// 加密卷走**用户可见**入口（透明解密）并报**明文**长度——raw Open 会把密文原样下发
	// （评审 P0：分享面静默损坏），密文长度当 Content-Length 还会导致客户端 unexpected EOF。
	// 外部卷（含 secretdata）经 ownerSource.OpenRead（卷 FS 层透明解密），本地卷经
	// openUserVisibleRead —— 两者都是「用户可见」语义（缺陷修复 2026-10-21）。
	f, err := src.OpenRead(r.Context())
	if err != nil {
		http.Error(w, "文件读取失败", http.StatusInternalServerError)
		return
	}
	defer f.Close()

	size := src.Size
	if src.Local != nil {
		// 本地卷以**用户可见长度**为准（加密卷逻辑长度 ≠ 文件系统物理长度）。
		if s2, serr := rootfs.UserVisibleSize(src.Local, src.Rel); serr == nil {
			size = s2
		} else {
			http.Error(w, "文件状态读取失败", http.StatusInternalServerError)
			return
		}
	}
	if size < 0 {
		size = 0
	}

	h.streamShareFile(w, r, token, link, f, size)
}

// resolveShareAccess 校验分享链接有效性并消费（Peek → 源定位 → 文件存在 → Consume）。
// 返回源定位（卷感知）与消费后的 link；失败时已回包，ok=false。
func (h *Handlers) resolveShareAccess(w http.ResponseWriter, r *http.Request, token string) (*ownerSource, *share.Link, bool) {
	// Peek：先查看链接是否存在且文件有效，不修改状态
	link := h.shareStore.Peek(token)
	if link == nil {
		sendJSONResponse(w, UploadResponse{Success: false, Message: msgShareInvalid}, http.StatusNotFound)
		return nil, nil, false
	}
	// 访问口令（分享密码）：有口令保护时必须提供且正确，**未通过不得消费计数**。
	// 口令从 `?password=` 或 `X-Share-Password` 头读取（后者避免落入访问日志/Referer）。
	if !share.VerifySharePassword(link.PasswordHash, sharePasswordFromRequest(r)) {
		sendJSONResponse(w, UploadResponse{Success: false, Message: "分享口令错误或缺失"}, http.StatusUnauthorized)
		return nil, nil, false
	}
	// 纵深防御：Rel 是存储字段，拒绝越桶引用其它功能桶。
	if !strings.HasPrefix(link.Rel, "user/") {
		sendJSONResponse(w, UploadResponse{Success: false, Message: msgShareInvalid}, http.StatusNotFound)
		return nil, nil, false
	}
	src, found := h.resolveShareAccessSource(r, link)
	if !found || src == nil {
		// 源文件已不可见（被删/移走/卷被 ACL 收紧）⇒ 410 fail-closed。
		sendJSONResponse(w, UploadResponse{Success: false, Message: "分享文件已不存在"}, http.StatusGone)
		return nil, nil, false
	}
	// Consume：再消费（递增计数、一次性删除）
	link = h.shareStore.Consume(token)
	if link == nil {
		sendJSONResponse(w, UploadResponse{Success: false, Message: "分享链接已被消费"}, http.StatusConflict)
		return nil, nil, false
	}
	return src, link, true
}

// sharePasswordFromRequest 取访问口令：优先 `X-Share-Password` 头（不进 URL/日志），
// 其次 `?password=`（兼容文档既有约定与浏览器直达）。
func sharePasswordFromRequest(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("X-Share-Password")); v != "" {
		return v
	}
	return strings.TrimSpace(r.URL.Query().Get("password"))
}

// setShareHeaders 设置分享语义响应头（只读/水印/缓存与来源策略），**两个响应分支共用**
// （原始流式 + 派生内容），否则派生响应会丢掉 X-Share-Watermark 等信息。
func (h *Handlers) setShareHeaders(w http.ResponseWriter, link *share.Link) {
	// 分享只读语义可见（roadmap P2）：仅下载的分享响应带 X-Share-ReadOnly 头。
	if link.ReadOnly {
		w.Header().Set("X-Share-ReadOnly", "true")
	}
	// 分享绑定水印（roadmap P2 残余）：创建时指定 watermark → 响应头可见 +
	// 客户端可经 ?transform=thumb&watermark=<seed> 叠加（防截图外流可追溯）。
	if link.WatermarkSeed != "" {
		w.Header().Set("X-Share-Watermark", link.WatermarkSeed)
	}
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// shareDownloadPath 把分享源转换成派生管线需要的下载目标（仅本地卷可用：派生缓存写在租户
// meta 桶，外部卷没有租户根）。不可用时 ok=false。
func (h *Handlers) shareDownloadPath(src *ownerSource, link *share.Link, r *http.Request) (files.DownloadPath, bool) {
	if src == nil || src.Local == nil || link == nil {
		return files.DownloadPath{}, false
	}
	// 用量/限速所需的 actor 由请求上下文提供；这里显式带 owner，保证派生缓存与配额记账归属正确。
	return files.DownloadPath{
		Filename:   filepath.Base(link.Rel),
		VolumeName: link.Volume,
		Tenant:     h.tenantFor(link.TenantID),
		Rel:        link.Rel,
	}, true
}

// resolveShareAccessSource 解析分享源的**卷感知**定位：
//   - `link.Volume` 非空（新记录）⇒ **只在该卷**重新定位（ACL 复核 + 文件存在性）；
//   - 否则（旧记录/无卷语义）⇒ 旧行为：默认/本地卷优先（locateOwnerFile），未命中再按视图扫描。
func (h *Handlers) resolveShareAccessSource(r *http.Request, link *share.Link) (*ownerSource, bool) {
	if link.Volume != "" {
		return h.resolveOwnerSource(r.Context(), link.TenantID, link.Rel, link.Volume)
	}
	if h.volSet == nil {
		// 旧装配路径：唯一根。
		tnt := h.tenantFor(link.TenantID)
		if tnt == nil || tnt.Root() == nil || !strings.HasPrefix(link.Rel, tnt.UserRoot()+"/") {
			return nil, false
		}
		fi, err := tnt.Root().Stat(link.Rel)
		if err != nil || fi.IsDir() {
			return nil, false
		}
		return &ownerSource{TenantID: tnt.ID, Rel: link.Rel, Local: tnt.Root(), Size: fi.Size()}, true
	}
	// 旧记录兼容：本地卷优先，未命中再扫描外部卷（与创建时的自动定位同口径）。
	return h.resolveOwnerSource(r.Context(), link.TenantID, link.Rel, "")
}

// streamShareFile 设置分享响应头并以流式方式传输文件内容（不暴露文件路径）。
func (h *Handlers) streamShareFile(w http.ResponseWriter, r *http.Request, token string, link *share.Link, f io.Reader, size int64) {
	w.Header().Set(headerContentType, contentTypeOctetStream)
	h.setShareHeaders(w, link)
	w.Header().Set("Content-Disposition", formatContentDisposition(filepath.Base(link.Rel)))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", size))
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	if _, err := iocopy.CopyWithContext(r.Context(), w, f); err != nil {
		h.logger.Warn("分享文件流式传输中断", "token", token, "error", err)
	}
}

// shareItem 是 `/api/shares` 的对外投影（列表是运维视图：只暴露「有无口令」，
// **绝不暴露哈希**）。包级声明是为了让 `pageShares` 纯函数可独立单测。
type shareItem struct {
	Token        string `json:"token"`
	Filename     string `json:"filename"`
	Volume       string `json:"volume,omitempty"`
	CreatedAt    string `json:"created_at"`
	ExpiresAt    string `json:"expires_at"`
	MaxDownloads int    `json:"max_downloads"`
	Downloads    int    `json:"downloads"`
	OneTime      bool   `json:"one_time"`
	ReadOnly     bool   `json:"readonly,omitempty"`
	Watermark    string `json:"watermark,omitempty"`
	// PasswordProtected 只暴露「有无口令」，**绝不暴露哈希**。
	PasswordProtected bool `json:"password_protected,omitempty"`
	Expired           bool `json:"expired"`
}

// orderShareLinks 按「创建时间倒序 + token 升序」就地排序并返回同一切片。
//
// 为什么必须排序（2026-12-04 审计）：`share.Store.List` 遍历内存 map ⇒ 每次返回顺序不同，
// UI 每次刷新行都在跳（用户无法连续操作）。token 作 tie-break 保证同秒创建也稳定。
func orderShareLinks(links []*share.Link) []*share.Link {
	sort.SliceStable(links, func(i, j int) bool {
		if !links[i].CreatedAt.Equal(links[j].CreatedAt) {
			return links[i].CreatedAt.After(links[j].CreatedAt)
		}
		return links[i].Token < links[j].Token
	})
	return links
}

// listSharesHandler 处理 GET /api/shares，返回所有分享链接。
func (h *Handlers) listSharesHandler(w http.ResponseWriter, r *http.Request) {
	links := h.shareStore.List(ActorFrom(r.Context()))

	links = orderShareLinks(links)

	now := time.Now()
	items := make([]shareItem, 0, len(links))
	for _, l := range links {
		expired := now.After(l.ExpiresAt) || (l.MaxDownloads > 0 && l.Downloads >= l.MaxDownloads)
		items = append(items, shareItem{
			Token:             l.Token,
			Filename:          l.Filename,
			Volume:            l.Volume,
			CreatedAt:         l.CreatedAt.Format(time.RFC3339),
			ExpiresAt:         l.ExpiresAt.Format(time.RFC3339),
			MaxDownloads:      l.MaxDownloads,
			Downloads:         l.Downloads,
			OneTime:           l.OneTime,
			ReadOnly:          l.ReadOnly,
			Watermark:         l.WatermarkSeed,
			PasswordProtected: l.PasswordHash != "",
			Expired:           expired,
		})
	}

	// **分页与截断**（读面契约，与 /api/versions 同一口径）：分享链接数量没有服务端上限，
	// 一次全量返回既不设限、也让 UI 无法区分「只有这些」与「只给了这些」。
	page, total, truncated, offset := pageShares(items, r.URL.Query().Get("limit"), r.URL.Query().Get("offset"))
	sendJSONResponse(w, map[string]any{
		"shares": page, "total": total, "offset": offset, "limit": len(page), "truncated": truncated,
	}, http.StatusOK)
}

// defaultSharesLimit 是分享列表的默认页大小（可用 `limit` 覆盖，上限 1000）。
const defaultSharesLimit = 200

// pageShares 按 `limit`/`offset` 切页并给出总量与是否截断（纯函数，便于单测）。
func pageShares(all []shareItem, rawLimit, rawOffset string) (page []shareItem, total int, truncated bool, offset int) {
	total = len(all)
	limit := defaultSharesLimit
	if n, err := strconv.Atoi(rawLimit); err == nil && n > 0 {
		limit = n
	}
	if limit > 1000 {
		limit = 1000
	}
	if n, err := strconv.Atoi(rawOffset); err == nil && n > 0 {
		offset = n
	}
	if offset >= total {
		return []shareItem{}, total, false, offset
	}
	end := min(offset+limit, total)
	return all[offset:end], total, end < total, offset
}

// revokeShareHandler 处理 DELETE /api/shares/{token}，撤销指定分享链接。
func (h *Handlers) revokeShareHandler(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if token == "" {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: "token 不能为空"}, http.StatusBadRequest)
		return
	}

	if err := h.shareStore.Revoke(token, ActorFrom(r.Context())); err != nil {
		sendJSONResponse(w, share.CreateResponse{Success: false, Message: err.Error()}, http.StatusNotFound)
		return
	}

	h.RecordAudit(r.Context(), AuditEvent{
		Action: "share_revoke", ObjectType: "share", Object: token, Result: AuditResultSuccess,
	})
	sendJSONResponse(w, share.CreateResponse{Success: true, Message: "分享链接已撤销"}, http.StatusOK)
}

type shareCreateRequest struct {
	Filename string `json:"filename"`
	// Volume 是分享源的卷名（可选）。缺省 = 自动定位（本地卷优先，未命中再扫外部卷）；
	// 多卷存在同名 rel 时应显式指定。外部卷/加密卷（如 secretdata vault）靠它或自动扫描命中。
	Volume       string `json:"volume"`
	TTL          string `json:"ttl"`
	MaxDownloads int    `json:"max_downloads"`
	OneTime      bool   `json:"one_time"`
	ReadOnly     bool   `json:"readonly"`
	Watermark    string `json:"watermark"`
	// Password 是访问口令（明文，仅本请求内使用；服务端只存 scrypt 哈希）。
	Password string `json:"password"`
}
