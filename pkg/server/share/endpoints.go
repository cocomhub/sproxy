// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// go 是分享域的 **HTTP 面**（创建/访问/列表/撤销）。存储实现已下沉
// pkg/server/share；本文件只做请求解析、源解析与响应写出。

package share

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/sourceview"
	"github.com/cocomhub/sproxy/pkg/storage"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/internal/httpx"

	"github.com/cocomhub/sproxy/internal/iocopy"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/rootfs"
)

func (s *Service) HandleCreate(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, resp{Success: false, Message: msgShareInvalid}, http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxShareBodySize)

	req, ok := s.parseCreateRequest(w, r)
	if !ok {
		return
	}
	if req.Filename == "" {
		sendJSON(w, CreateResponse{Success: false, Message: "filename 不能为空"}, http.StatusBadRequest)
		return
	}
	if req.MaxDownloads < 0 {
		sendJSON(w, CreateResponse{Success: false, Message: "max_downloads 不能为负数"}, http.StatusBadRequest)
		return
	}
	remotePath, err := pathguard.ValidateFilePath(req.Filename)
	if err != nil {
		sendJSON(w, CreateResponse{Success: false, Message: errMsgInvalidFilename}, http.StatusBadRequest)
		return
	}

	owner, src, ok := s.resolveSource(w, r, remotePath, req.Volume)
	if !ok {
		return
	}
	if !s.validateSourceFile(r.Context(), w, src) {
		return
	}
	ttl, ok := resolveShareTTL(w, string(req.TTL))
	if !ok {
		return
	}

	// 访问口令：只存 scrypt 哈希（明文不落盘、不入审计）。
	pwHash, pwErr := HashSharePassword(req.Password)
	if pwErr != nil {
		sendJSON(w, CreateResponse{Success: false, Message: "口令加密失败"}, http.StatusInternalServerError)
		return
	}
	link, err := s.shares().Create(Spec{
		Filename: req.Filename, TenantID: src.TenantID, Rel: src.Rel, Volume: src.Volume,
		Owner: authn.ActorFrom(r.Context()),
		TTL:   ttl, MaxDownloads: req.MaxDownloads, OneTime: req.OneTime, ReadOnly: req.ReadOnly,
		WatermarkSeed: req.Watermark, PasswordHash: pwHash,
	})
	if err != nil {
		sendJSON(w, CreateResponse{Success: false, Message: "创建分享链接失败"}, http.StatusInternalServerError)
		return
	}

	// 分享创建 = 授权变更——发布 share 事件供订阅者感知（fileEvent 载荷只带
	// action/owner/rel/size，**不含 token/password**，无泄露风险）。
	// size = 分享文件大小；rel 去 user/ 前缀（与事件流既有形态一致）。
	if s.emitEvent != nil {
		s.emitEvent(r.Context(), owner, strings.TrimPrefix(src.Rel, "user/"), string(files.EventShare), src.Size)
	}

	// 分享创建 = 授权变更（安全敏感）⇒ 必须审计（object 用 token，detail 记文件名）。
	s.audit(r.Context(), Record{
		Action: "share_create", ObjectType: "share", Object: link.Token, Result: ResultSuccess,
		Detail: "file=" + link.Filename,
	})

	sendJSON(w, CreateResponse{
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
func (s *Service) parseCreateRequest(w http.ResponseWriter, r *http.Request) (*shareCreateRequest, bool) {
	if s == nil {
		return nil, false
	}
	var req shareCreateRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // 未知字段不得静默忽略（创建分享入口）
	if err := dec.Decode(&req); err != nil {
		sendJSON(w, CreateResponse{Success: false, Message: "请求体解析失败"}, http.StatusBadRequest)
		return nil, false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		sendJSON(w, CreateResponse{Success: false, Message: "请求体含多余内容"}, http.StatusBadRequest)
		return nil, false
	}
	// I-3：读完全部 body 触发 bodyValidator EOF 哈希校验（Decode 不读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		sendJSON(w, resp{Success: false, Message: msgBadRequest}, http.StatusBadRequest)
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
func (s *Service) resolveSource(w http.ResponseWriter, r *http.Request, remotePath, hint string) (owner string, src *sourceview.Source, ok bool) {
	if s == nil {
		sendJSON(w, resp{Success: false, Message: msgShareInvalid}, http.StatusServiceUnavailable)
		return "", nil, false
	}
	owner = storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	tnt0 := s.tenant(owner)
	if tnt0 == nil || tnt0.Root() == nil {
		sendJSON(w, CreateResponse{Success: false, Message: errMsgInvalidPath}, http.StatusBadRequest)
		return "", nil, false
	}
	rel, relOK := tnt0.UserRel(remotePath)
	if !relOK {
		sendJSON(w, CreateResponse{Success: false, Message: errMsgInvalidPath}, http.StatusBadRequest)
		return "", nil, false
	}
	if hint == "" {
		hint = r.URL.Query().Get("volume")
	}
	resolved, found := s.locateSource(r.Context(), owner, rel, hint)
	if !found || resolved == nil {
		// 文件不在 owner 卷视图内（ACL 收紧/卷未装配）⇒ 404 fail-closed（内容不可经 token 流出）。
		sendJSON(w, CreateResponse{Success: false, Message: errMsgFileNotFound}, http.StatusNotFound)
		return "", nil, false
	}
	return owner, resolved, true
}

// validateShareSourceFile 校验分享源文件可读（本地卷拒绝符号链接/目录；外部卷在源定位阶段
// 已 Stat 命中且非目录）。
// ctx 是**请求上下文**（不是 Background）：可读性探测要经 `OpenRead`，外部卷上一次
// 打开可能就是一次网络往返；客户端断开后没有理由继续占着 goroutine 与后端配额。
func (s *Service) validateSourceFile(ctx context.Context, w http.ResponseWriter, src *sourceview.Source) bool {
	if s == nil {
		return false
	}
	if src == nil {
		sendJSON(w, CreateResponse{Success: false, Message: errMsgFileNotFound}, http.StatusNotFound)
		return false
	}
	if src.Local != nil {
		// 符号链接拒绝 + 存在性校验：Lstat 不跟随链接，一次完成两者。
		fi, lstatErr := src.Local.Lstat(src.Rel)
		if lstatErr != nil {
			if os.IsNotExist(lstatErr) {
				sendJSON(w, CreateResponse{Success: false, Message: errMsgFileNotFound}, http.StatusNotFound)
			} else {
				sendJSON(w, CreateResponse{Success: false, Message: "无法访问文件"}, http.StatusInternalServerError)
			}
			return false
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			sendJSON(w, CreateResponse{Success: false, Message: "不支持分享符号链接"}, http.StatusBadRequest)
			return false
		}
		if fi.IsDir() {
			sendJSON(w, CreateResponse{Success: false, Message: "不支持分享目录"}, http.StatusBadRequest)
			return false
		}
		src.Size = fi.Size()
	}
	// 校验可读：立即打开并关闭（分享只存定位，不保留句柄——访问时重新解析，TOCTOU 收敛）。
	f, openErr := src.OpenRead(ctx)
	if openErr != nil {
		sendJSON(w, CreateResponse{Success: false, Message: "无法访问文件"}, http.StatusInternalServerError)
		return false
	}
	_ = f.Close()
	return true
}

// resolveShareTTL 解析并限制分享 TTL：缺省 24h，超过 MaxShareTTL 取上限，非法返回错误回包。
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
		sendJSON(w, CreateResponse{Success: false, Message: "无效的 TTL 格式（支持 90m/24h/7d/2w/7）"}, http.StatusBadRequest)
		return 0, false
	}
	if d <= 0 {
		sendJSON(w, CreateResponse{Success: false, Message: "TTL 必须大于 0"}, http.StatusBadRequest)
		return 0, false
	}
	return min(d, MaxShareTTL), true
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
func (s *Service) HandleAccess(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, resp{Success: false, Message: msgShareInvalid}, http.StatusServiceUnavailable)
		return
	}
	token := r.PathValue("token")
	if token == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}
	if !validShareToken(token) {
		sendJSON(w, resp{Success: false, Message: msgShareInvalid}, http.StatusNotFound)
		return
	}

	src, link, ok := s.resolveAccess(w, r, token)
	if !ok {
		return
	}
	modtime := setShareModTimeHeader(w, r.Context(), src)
	if r.Method == http.MethodHead {
		s.serveShareHead(w, r, src, link, modtime)
		return
	}

	// 派生内容（?transform=thumb&watermark=<seed>）：与 /download 共用同一实现。
	// 旧实现直接 io.Copy 原文件 ⇒ 文档声称的缩略图/水印在分享面从未生效（实测缺陷 2026-11-25）。
	if r.URL.Query().Get("transform") != "" {
		s.serveShareTransform(w, r, token, src, link)
		return
	}

	// 直接流式传输文件，不暴露文件路径。
	// 加密卷走**用户可见**入口（透明解密）并报**明文**长度——raw Open 会把密文原样下发
	// （评审 P0：分享面静默损坏），密文长度当 Content-Length 还会导致客户端 unexpected EOF。
	// 外部卷（含 secretdata）经 ownerSource.OpenRead（卷 FS 层透明解密），本地卷经
	// openUserVisibleRead —— 两者都是「用户可见」语义（缺陷修复 2026-10-21）。
	size, serr := shareSourceSize(src)
	if serr != nil {
		http.Error(w, "文件状态读取失败", http.StatusInternalServerError)
		return
	}
	// If-Range 校验器不匹配（旧日期/未知 ETag/文件无时间）⇒ 忽略 Range 回 200 全量，
	// 不能仍回 206 分段（断点续传会拼错内容）。
	allowRange := shareIfRangeAllowsRange(r, modtime)
	// 先校验 Range，再消费访问额度：416 探测不消耗 max_downloads，也不会删掉 one_time 链接。
	ranges, hasRange, rangeOK := s.parseShareRange(w, r, link, size, allowRange)
	if !rangeOK {
		return
	}
	s.serveShareContent(w, r, token, src, link, size, ranges, hasRange)
}

// serveShareContent 按全量/单区间/多区间写出分享内容；全量、单区间与多区间均在消费额度前
// 打开源文件（打开失败 500 不烧 max_downloads/one_time）。
func (s *Service) serveShareContent(w http.ResponseWriter, r *http.Request, token string,
	src *sourceview.Source, link *Link, size int64, ranges []shareByteRange, hasRange bool) {
	if hasRange {
		s.serveShareRanges(w, r, token, src, link, size, ranges)
		return
	}
	f, oerr := src.OpenRead(r.Context())
	if oerr != nil {
		http.Error(w, "文件读取失败", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	if !s.consumeAccess(w, token, &link) {
		return
	}
	s.streamFile(w, r, token, link, f, size)
}

// serveShareSingleRange 打开单区间后消费额度并写出 206（打开失败 500 不消费）。
func (s *Service) serveShareSingleRange(w http.ResponseWriter, r *http.Request, token string,
	src *sourceview.Source, link *Link, size int64, rng shareByteRange) {
	rf, oerr := src.OpenRangeRead(r.Context(), rng.Start, rng.Length)
	if oerr != nil {
		if s.logger != nil {
			s.logger.Warn("分享 Range 文件打开失败", "token", token, "error", oerr)
		}
		http.Error(w, "文件读取失败", http.StatusInternalServerError)
		return
	}
	defer rf.Close()
	if !s.consumeAccess(w, token, &link) {
		return
	}
	s.streamRangeFile(w, r, token, link, rf, rng, size)
}

// serveShareTransform 处理分享派生内容请求（?transform=...）：先判断派生能力再消费额度
// （外部卷/无租户根 ⇒ 501 且不烧 max_downloads/one_time）。
func (s *Service) serveShareTransform(w http.ResponseWriter, r *http.Request, token string, src *sourceview.Source, link *Link) {
	dp, dpOK := s.downloadPath(src, link, r)
	if !dpOK {
		sendJSON(w, resp{Success: false, Message: "分享派生内容仅支持本地卷文件"}, http.StatusNotImplemented)
		return
	}
	// files.Service 未装配 ⇒ 明确 501 且**不得消费额度**（旧实现直接访问 s.fileService
	// nil 解引用 panic，且 consume 已发生在调用之前 ⇒ 一次请求烧掉 max_downloads/one_time）。
	fs := s.fileSvc()
	if fs == nil {
		sendJSON(w, resp{Success: false, Message: "分享派生内容功能未装配"}, http.StatusNotImplemented)
		return
	}
	// 分享级响应头（只读/水印/来源策略）在派生响应上同样必须可见，否则客户端无法
	// 得知该分享带水印（旧实现只在原始流式分支设置）——必须在 ServeTransform 写响应前设置。
	s.setHeaders(w, link)
	// 打开源成功后才消费额度（回调由 ServeTransform 在 OpenPath 成功后调用）：
	// 旧实现先 consume 再 OpenPath ⇒ 打开失败仍烧掉 max_downloads/one_time。
	if fs.ServeTransform(w, r, dp, func() bool {
		return s.consumeAccess(w, token, &link)
	}) {
		return
	}
	// OpenPath 失败（源消失/不可读）：500 文件读取失败，与全量/单区间分支同口径。
	sendJSON(w, resp{Success: false, Message: "文件读取失败"}, http.StatusInternalServerError)
}

// consumeAccess 消费一次分享访问（递增计数 / one_time 删除）；失败已回包。
func (s *Service) consumeAccess(w http.ResponseWriter, token string, link **Link) bool {
	updated := s.shares().Consume(token)
	if updated == nil {
		sendJSON(w, resp{Success: false, Message: "分享链接已被消费"}, http.StatusConflict)
		return false
	}
	*link = updated
	return true
}

// shareSourceSize 返回分享源的用户可见长度（本地加密卷为明文长度）。
func shareSourceSize(src *sourceview.Source) (int64, error) {
	size := src.Size
	if src.Local != nil {
		s2, serr := rootfs.UserVisibleSize(src.Local, src.Rel)
		if serr != nil {
			return 0, serr
		}
		size = s2
	}
	if size < 0 {
		size = 0
	}
	return size, nil
}

// setShareModTimeHeader 计算源文件 mtime 并写入 Last-Modified（未知不写），返回该时间。
func setShareModTimeHeader(w http.ResponseWriter, ctx context.Context, src *sourceview.Source) time.Time {
	modtime := shareSourceModTime(ctx, src)
	if !modtime.IsZero() {
		w.Header().Set("Last-Modified", modtime.UTC().Format(http.TimeFormat))
	}
	return modtime
}

// shareSourceModTime 返回分享源文件的最后修改时间（本地 Stat / 外部 FS.Stat；未知为零值）。
func shareSourceModTime(ctx context.Context, src *sourceview.Source) time.Time {
	if src == nil {
		return time.Time{}
	}
	if src.Local != nil {
		if fi, err := src.Local.Stat(src.Rel); err == nil && fi != nil {
			return fi.ModTime()
		}
	}
	if src.FS != nil {
		if e, err := src.FS.Stat(ctx, src.Key); err == nil && e != nil && e.MTime != 0 {
			return time.Unix(0, e.MTime)
		}
	}
	return time.Time{}
}

// shareIfRangeAllowsRange 判断 If-Range（RFC 7233 §3.2）：无头 ⇒ 允许 Range；
// 日期校验器要求资源最后修改时间不晚于给定时间（秒粒度）；未知校验器/ETag（本面无 ETag）
// 或时间不可解析 ⇒ 不匹配，调用方应忽略 Range 回 200 全量。
func shareIfRangeAllowsRange(r *http.Request, modtime time.Time) bool {
	ir := strings.TrimSpace(r.Header.Get("If-Range"))
	if ir == "" {
		return true
	}
	if modtime.IsZero() {
		return false
	}
	t, err := http.ParseTime(ir)
	if err != nil {
		return false
	}
	return !modtime.Truncate(time.Second).After(t)
}

// parseShareRange 解析并校验分享 GET 的 Range 头；ok=false 表示已回 416。
// allowRange=false（If-Range 不匹配）⇒ 忽略 Range（present=false 回全量 200）。
// 只做纯解析/校验，不消费访问额度（调用方校验通过后才 Consume）。
func (s *Service) parseShareRange(w http.ResponseWriter, r *http.Request, link *Link, size int64, allowRange bool) ([]shareByteRange, bool, bool) {
	if !allowRange {
		return nil, false, true
	}
	if strings.TrimSpace(r.Header.Get("Range")) == "" {
		return nil, false, true
	}
	ranges, present, rerr := resolveShareRanges(r.Header.Get("Range"), size)
	if rerr != nil {
		s.setHeaders(w, link)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		http.Error(w, "invalid range", http.StatusRequestedRangeNotSatisfiable)
		return nil, false, false
	}
	return ranges, present, true
}

// serveShareRanges 写出已校验的单/多区间 Range 响应（206/500）。
func (s *Service) serveShareRanges(w http.ResponseWriter, r *http.Request, token string,
	src *sourceview.Source, link *Link, size int64, ranges []shareByteRange) {
	if len(ranges) == 1 {
		s.serveShareSingleRange(w, r, token, src, link, size, ranges[0])
		return
	}
	if len(ranges) == 0 { // 防御：parseShareRange 不会返回空且 hasRange=true
		http.Error(w, "invalid range", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	// 多区间：先打开**首区间**（失败 ⇒ 500，不写 206 头、不消费额度）；成功后消费额度再开写，
	// 其余区间仍按需打开（流式合成，内存恒定）。
	first, oerr := src.OpenRangeRead(r.Context(), ranges[0].Start, ranges[0].Length)
	if oerr != nil {
		if s.logger != nil {
			s.logger.Warn("分享 Range 文件打开失败", "token", token, "error", oerr)
		}
		http.Error(w, "文件读取失败", http.StatusInternalServerError)
		return
	}
	if !s.consumeAccess(w, token, &link) {
		_ = first.Close()
		return
	}
	s.streamMultiRangeFile(w, r, token, link, src, ranges, size, first)
}

// resolveAccess 校验分享链接与源可用性（Peek → 口令 → 源定位 → 文件存在），不消费额度。
// 返回源定位（卷感知）与 link；失败时已回包，ok=false。消费由调用方在确认会返回内容前执行。
func (s *Service) resolveAccess(w http.ResponseWriter, r *http.Request, token string) (*sourceview.Source, *Link, bool) {
	if s == nil {
		sendJSON(w, resp{Success: false, Message: msgShareInvalid}, http.StatusServiceUnavailable)
		return nil, nil, false
	}
	// Peek：先查看链接是否存在且文件有效，不修改状态
	link := s.shares().Peek(token)
	if link == nil {
		sendJSON(w, resp{Success: false, Message: msgShareInvalid}, http.StatusNotFound)
		return nil, nil, false
	}
	// 只读有效性检查（不消费）：过期 / 额度已满在 Range 校验与 HEAD 之前就拒绝，
	// 否则 HEAD 会泄漏元数据、非法 Range 会把已用尽链接误报成 416。
	if !time.Now().Before(link.ExpiresAt) {
		sendJSON(w, resp{Success: false, Message: msgShareInvalid}, http.StatusNotFound)
		return nil, nil, false
	}
	if link.MaxDownloads > 0 && link.Downloads >= link.MaxDownloads {
		sendJSON(w, resp{Success: false, Message: "分享链接已被消费"}, http.StatusConflict)
		return nil, nil, false
	}
	// 访问口令（分享密码）：有口令保护时必须提供且正确，**未通过不得消费计数**。
	// 口令从 `?password=` 或 `X-Share-Password` 头读取（后者避免落入访问日志/Referer）。
	if !VerifySharePassword(link.PasswordHash, sharePasswordFromRequest(r)) {
		sendJSON(w, resp{Success: false, Message: "分享口令错误或缺失"}, http.StatusUnauthorized)
		return nil, nil, false
	}
	// 纵深防御：Rel 是存储字段，拒绝越桶引用其它功能桶。
	if !strings.HasPrefix(link.Rel, "user/") {
		sendJSON(w, resp{Success: false, Message: msgShareInvalid}, http.StatusNotFound)
		return nil, nil, false
	}
	src, found := s.resolveAccessSource(r, link)
	if !found || src == nil {
		// 源文件已不可见（被删/移走/卷被 ACL 收紧）⇒ 410 fail-closed。
		sendJSON(w, resp{Success: false, Message: "分享文件已不存在"}, http.StatusGone)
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
func (s *Service) setHeaders(w http.ResponseWriter, link *Link) {
	if s == nil {
		return
	}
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
func (s *Service) downloadPath(src *sourceview.Source, link *Link, r *http.Request) (files.DownloadPath, bool) {
	if s == nil {
		return files.DownloadPath{}, false
	}
	if src == nil || src.Local == nil || link == nil {
		return files.DownloadPath{}, false
	}
	// nil 安全（判据：调用函数字段前判 nil）：tenantFor 未注入/返回 nil 时不得把 nil Tenant
	// 交给 files.Service.OpenPath（会在 dp.Tenant.Root() 解引用 panic），且在消费额度之前
	// fail-closed（调用方回 501，不烧 max_downloads/one_time）。
	tnt := s.tenant(link.TenantID)
	if tnt == nil || tnt.Root() == nil {
		return files.DownloadPath{}, false
	}
	// 用量/限速所需的 actor 由请求上下文提供；这里显式带 owner，保证派生缓存与配额记账归属正确。
	return files.DownloadPath{
		Filename:   filepath.Base(link.Rel),
		VolumeName: link.Volume,
		Tenant:     tnt,
		Rel:        link.Rel,
	}, true
}

// resolveShareAccessSource 解析分享源的**卷感知**定位：
//   - `link.Volume` 非空（新记录）⇒ **只在该卷**重新定位（ACL 复核 + 文件存在性）；
//   - 否则（旧记录/无卷语义）⇒ 旧行为：默认/本地卷优先（locateOwnerFile），未命中再按视图扫描。
func (s *Service) resolveAccessSource(r *http.Request, link *Link) (*sourceview.Source, bool) {
	if s == nil {
		return nil, false
	}
	if link.Volume != "" {
		return s.resolveOwnerSource(r.Context(), link.TenantID, link.Rel, link.Volume)
	}
	if s.volSet == nil {
		// 旧装配路径：唯一根。
		tnt := s.tenantFor(link.TenantID)
		if tnt == nil || tnt.Root() == nil || !strings.HasPrefix(link.Rel, tnt.UserRoot()+"/") {
			return nil, false
		}
		fi, err := tnt.Root().Stat(link.Rel)
		if err != nil || fi.IsDir() {
			return nil, false
		}
		return &sourceview.Source{TenantID: tnt.ID, Rel: link.Rel, Local: tnt.Root(), Size: fi.Size()}, true
	}
	// 旧记录兼容：本地卷优先，未命中再扫描外部卷（与创建时的自动定位同口径）。
	return s.resolveOwnerSource(r.Context(), link.TenantID, link.Rel, "")
}

// streamShareFile 设置分享响应头并以流式方式传输文件内容（不暴露文件路径）。
func (s *Service) streamFile(w http.ResponseWriter, r *http.Request, token string, link *Link, f io.Reader, size int64) {
	if s == nil {
		return
	}
	w.Header().Set(httpx.HeaderContentType, httpx.ContentTypeForName(link.Rel))
	s.setHeaders(w, link)
	w.Header().Set("Content-Disposition", httpx.ContentDispositionInline(filepath.Base(link.Rel)))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", size))
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusOK)
	start := time.Now()
	// 限速（rate_limit.bandwidth）与 /download 主链同口径、同桶：分享直链是唯一对公网开放的
	// 大文件通道，此前直接写 w ⇒ 开启限速后匿名下载仍不限速（单客户端可拉满带宽）。限速器
	// 未装配/开关关闭时 fileService 原样返回 w（零回归）。
	out := w
	if fs := s.fileSvc(); fs != nil {
		out = fs.LimitWriter(w, r)
	}
	n, err := iocopy.CopyWithContext(r.Context(), out, f)
	if err != nil {
		s.logger.Warn("分享文件流式传输中断", "token", token, "error", err)
		return
	}
	s.recordStreamDownload(link.Volume, n, time.Since(start))
}

// streamRangeFile 写出分享单区间 206 响应；与 streamFile 共用分享响应头/限速/计量口径。
func (s *Service) streamRangeFile(w http.ResponseWriter, r *http.Request, token string, link *Link,
	f io.Reader, rng shareByteRange, size int64) {
	if s == nil {
		return
	}
	w.Header().Set(httpx.HeaderContentType, httpx.ContentTypeForName(link.Rel))
	s.setHeaders(w, link)
	w.Header().Set("Content-Disposition", httpx.ContentDispositionInline(filepath.Base(link.Rel)))
	w.Header().Set("Content-Length", strconv.FormatInt(rng.Length, 10))
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rng.Start, rng.End, size))
	w.Header().Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusPartialContent)
	start := time.Now()
	out := w
	if fs := s.fileSvc(); fs != nil {
		out = fs.LimitWriter(w, r)
	}
	n, err := iocopy.CopyWithContext(r.Context(), out, io.LimitReader(f, rng.Length))
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("分享文件 Range 流式传输中断", "token", token, "error", err)
		}
		return
	}
	if n != rng.Length && s.logger != nil {
		s.logger.Warn("分享文件 Range 响应短读", "token", token, "got", n, "want", rng.Length)
	}
	s.recordStreamDownload(link.Volume, n, time.Since(start))
}

// recordStreamDownload 记一次**成功**的分享直链下发（全局字节 + 卷 IO），与 /download 主链
// 同口径。传输中断（非 nil 错误）不记：只记成功下发的字节。
//
// 分享面的两个下发分支必须同口径：transform 派生经 fileService.ServeTransform（已计量），
// 原始流式此前**完全无计量**（评审缺口）——派生分支与主链都计，唯此处漏，形成不对称。
// 口径实现留在文件服务域（RecordAnonymousDownload），本域只转发，不复制计量顺序。
func (s *Service) recordStreamDownload(volume string, n int64, latency time.Duration) {
	if fs := s.fileSvc(); fs != nil {
		fs.RecordAnonymousDownload(volume, n, latency)
	}
}

// listSharesHandler 处理 GET /api/shares，返回分享链接（排序 + 分页 + 截断标注）。
//
// 投影/排序/分页是**纯逻辑**，实现在 `pkg/server/share/list_view.go`（域包），装配层只做
// 「取数据 → 调域函数 → 写响应」。棘轮 `assembly_budget.tsv` 的意图正是把这类规则下放。
func (s *Service) HandleList(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, resp{Success: false, Message: msgShareInvalid}, http.StatusServiceUnavailable)
		return
	}
	actor := authn.ActorFrom(r.Context())
	links := s.shares().List(actor)
	if actor == "" {
		// 未认证（本地无认证兜底）不是 Store 的 admin 语义（owner="" 表示不过滤）：
		// 只允许看 anonymous 租户（Owner 为空或 anonymous）的分享，防枚举其它 owner token。
		filtered := make([]*Link, 0, len(links))
		for _, l := range links {
			if l != nil && storage.NormalizeOwner(l.Owner) == "anonymous" {
				filtered = append(filtered, l)
			}
		}
		links = filtered
	}
	links = OrderLinks(links)
	items := BuildItems(links, time.Now())
	// **分页与截断**（读面契约，与 /api/versions 同一口径）：分享数量没有服务端上限，
	// 一次全量返回既不设限、也让 UI 无法区分「只有这些」与「只给了这些」。
	rawLimit, rawOffset := r.URL.Query().Get("limit"), r.URL.Query().Get("offset")
	if msg, ok := validateSharePaging(rawLimit, rawOffset); !ok {
		sendJSON(w, map[string]any{"success": false, "message": msg}, http.StatusBadRequest)
		return
	}
	page, total, truncated, offset := PageItems(items, rawLimit, rawOffset)
	sendJSON(w, map[string]any{
		"shares": page, "total": total, "offset": offset, "limit": len(page), "truncated": truncated,
	}, http.StatusOK)
}

// revokeShareHandler 处理 DELETE /api/shares/{token}，撤销指定分享链接。
func (s *Service) HandleRevoke(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, resp{Success: false, Message: msgShareInvalid}, http.StatusServiceUnavailable)
		return
	}
	token := r.PathValue("token")
	if token == "" {
		sendJSON(w, CreateResponse{Success: false, Message: "token 不能为空"}, http.StatusBadRequest)
		return
	}
	if !validShareToken(token) {
		sendJSON(w, CreateResponse{Success: false, Message: fmt.Sprintf("分享链接不存在: %s", token)}, http.StatusNotFound)
		return
	}

	actor := authn.ActorFrom(r.Context())
	if actor == "" {
		// 匿名请求不得借 Store.Revoke(token,"") 的 admin 语义撤销其他 owner 的分享。
		if link := s.shares().Peek(token); link != nil && storage.NormalizeOwner(link.Owner) != "anonymous" {
			sendJSON(w, CreateResponse{Success: false, Message: fmt.Sprintf("分享链接不存在: %s", token)}, http.StatusNotFound)
			return
		}
	}
	if err := s.shares().Revoke(token, actor); err != nil {
		sendJSON(w, CreateResponse{Success: false, Message: err.Error()}, http.StatusNotFound)
		return
	}

	s.audit(r.Context(), Record{
		Action: "share_revoke", ObjectType: "share", Object: token, Result: ResultSuccess,
	})
	sendJSON(w, CreateResponse{Success: true, Message: "分享链接已撤销"}, http.StatusOK)
}

// shareTTLString 接受 JSON 字符串或 JSON 数字（如 `"7"` / `7`，均表示 7 天）：
// 文档约定 TTL 支持纯数字天数，但直接声明为 string 会让 JSON number 在解码阶段失败。
type shareTTLString string

func (t *shareTTLString) UnmarshalJSON(b []byte) error {
	raw := strings.TrimSpace(string(b))
	if raw == "" || raw == "null" {
		*t = ""
		return nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*t = shareTTLString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*t = shareTTLString(n.String())
	return nil
}

type shareCreateRequest struct {
	Filename string `json:"filename"`
	// Volume 是分享源的卷名（可选）。缺省 = 自动定位（本地卷优先，未命中再扫外部卷）；
	// 多卷存在同名 rel 时应显式指定。外部卷/加密卷（如 secretdata vault）靠它或自动扫描命中。
	Volume       string         `json:"volume"`
	TTL          shareTTLString `json:"ttl"`
	MaxDownloads int            `json:"max_downloads"`
	OneTime      bool           `json:"one_time"`
	ReadOnly     bool           `json:"readonly"`
	Watermark    string         `json:"watermark"`
	// Password 是访问口令（明文，仅本请求内使用；服务端只存 scrypt 哈希）。
	Password string `json:"password"`
}
