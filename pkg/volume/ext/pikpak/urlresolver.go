// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package pikpak

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/media"
	"github.com/cocomhub/sproxy/pkg/netutil"
)

// URLResolverName 是通用 URL 解析接口下本扩展的名称。
const URLResolverName = "pikpak_share"

// URLResolver 把 PikPak 分享解析能力接入通用 /api/resolve 接口。
//
// 收敛要点（用户裁定 2026-10-23）：**解析能力唯一实现在本包**（ShareResolver /
// API.ListShareRecursive），此处只是薄适配——消费方（sdserver 等）不再重复实现
// 分享列举/直链解析，只做业务筛选。
//
// 双重信息源（互补，均由本包既有实现提供）：
//   - 匿名解析（Resolver）：文件清单 + 每文件匿名直链（大文件直链受分享限制）；
//   - 登录态列举（API.ListShareRecursive）：文件清单（id/name/size/hash），
//     供「按文件转存 + 全 Range 下载」路径使用（无需直链）。
//
// 列举优先用登录态（更完整：含 hash、无分享直链 40-50% 限制），失败回落匿名。
type URLResolver struct {
	api      *API
	resolver *ShareResolver
	client   *http.Client // 出站 HTTP（重定向跟随/匿名解析）；nil = 默认安全 client
}

// NewURLResolver 创建解析扩展（api 可为 nil：仅匿名解析）。
func NewURLResolver(api *API, resolver *ShareResolver) *URLResolver {
	return NewURLResolverWithClient(api, resolver, nil)
}

// NewURLResolverWithClient 创建解析扩展并注入出站 HTTPClient（本地自签/代理等场景）。
// client 为空 = 默认安全 client。
func NewURLResolverWithClient(api *API, resolver *ShareResolver, client *http.Client) *URLResolver {
	if resolver == nil {
		resolver = NewShareResolver(ShareResolverConfig{})
	}
	if client == nil {
		client = httpc.NewHTTPClient(httpc.Options{Transport: netutil.IsolatedTransport(), ClientTimeout: 30 * time.Second})
	}
	return &URLResolver{api: api, resolver: resolver, client: client}
}

// Name 返回扩展名。
func (r *URLResolver) Name() string { return URLResolverName }

// Supports 判断是否 PikPak 分享 URL（与 parseShareIDWithToken 同判据）。
//
// 两类来源（用户裁定 2026-10-26）：
//   - mypikpak.com/s/<id>[/<token>]（原始分享页）；
//   - keepshare.org|.cc/<id>/magnet:...（磁力镜像，parts[0] 即分享 id，无需 302 跟随）。
//
// 判据必须与 parseShareIDWithToken 一致，否则 resolve 对 keepshare 链接恒回落 generic。
func (r *URLResolver) Supports(rawURL string) bool {
	id, _ := parseShareIDWithToken(rawURL)
	if id == "" {
		return false
	}
	// mypikpak 分享要求 /s/<id> 路径形态（parseShareIDWithToken 已校验）；keepshare 镜像
	// 由该函数内 keepshare 分支返回 id，直接放行。
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, "keepshare") {
		return true
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	return len(parts) >= 2 && parts[0] == "s"
}

// Resolve 解析分享内容为统一结构。
func (r *URLResolver) Resolve(ctx context.Context, rawURL string) (*downloader.ResolveInfo, error) {
	src, shareID, err := NormalizeShareURL(ctx, r.httpClient(), rawURL)
	if err != nil {
		return nil, err
	}
	// 归一后的真实分享 URL 回填（供下游直接提交下载；rawURL 保留供审计）：
	// keepshare 镜像被归一为 mypikpak 真实 id——sdserver 选好目标文件后，把
	// info.URL（真实 mypikpak）+ spx_target 传给 /api/cloud/download 转存，
	// 避免下载路径再次把容器 id 当分享 id（NOT_FOUND）。
	info := &downloader.ResolveInfo{URL: resolvedShareURL(rawURL, shareID), Kind: URLResolverName}
	// ① 登录态列举优先（含 hash、无分享直链限制）
	if files, ok := r.listOwned(ctx, shareID); ok {
		info.Files = files
		r.fillSingle(info)
		return info, nil
	}
	// ② 匿名解析回落（含匿名直链；大文件直链受限，仅供信息参考/小文件直连）
	files, aerr := r.listAnon(ctx, shareID, src)
	if aerr != nil {
		return nil, aerr
	}
	info.Files = files
	r.fillSingle(info)
	return info, nil
}

// httpClient 返回解析用 HTTP 客户端（注入的或默认安全）。
func (r *URLResolver) httpClient() *http.Client {
	if r.client != nil {
		return r.client
	}
	return httpc.NewHTTPClient(httpc.Options{Transport: netutil.IsolatedTransport(), ClientTimeout: 30 * time.Second})
}

// maxKeepshareRedirects 是 keepshare 镜像重定向链的最大跳数。原为 5；2026-11-01 实测上游
// 链路变长（同一批分享全部报「超过 5 跳」），提到 10 并加**循环检测**（重复 URL 立即失败，
// 避免无意义重试）。
const maxKeepshareRedirects = 10

// NormalizeShareURL 把任意支持的分享地址归一为「**真实 PikPak 分享 URL** + share id」。
//
// keepshare 镜像（`keepshare.org/p<id>/magnet:…`）里的 id 是**容器 id**，必须先跟随
// 重定向链拿到真实 pikpak share id，否则匿名解析恒 `NOT_FOUND`（真机 2026-12-07 踩到：
// 账号区修复直接调 ShareResolver 时忘了这一步）。
func NormalizeShareURL(ctx context.Context, client *http.Client, rawURL string) (url, shareID string, err error) {
	src := stripShareTarget(rawURL)
	id, perr := parseShareID(src)
	if perr != nil {
		return "", "", perr
	}
	if !strings.Contains(strings.ToLower(hostOf(src)), "keepshare") {
		return src, id, nil
	}
	if client == nil {
		// 没有 HTTP client 无法跟随重定向 ⇒ 容器 id 会被当成 share id（必然 NOT_FOUND）。
		return "", "", fmt.Errorf("keepshare 分享需要 HTTP client 跟随重定向：%s", src)
	}
	real, ferr := followKeepshareShareID(ctx, client, src)
	if ferr != nil {
		return "", "", fmt.Errorf("keepshare follow %s: %w", src, ferr)
	}
	return "https://mypikpak.com/s/" + real, real, nil
}

// followKeepshareShareID 跟随 keepshare 镜像重定向链，返回最终 mypikpak 分享 id。
// keepshare.org/<容器id>/magnet:... → 301 keepshare.cc → 302 mypikpak.com/s/<真实id>。
// 终点非 mypikpak 分享（如 keepshare 控制台页/分享不存在）→ 错误（fail-closed，不猜 id）。
//
// 实现：**手动重定向循环**（最多 maxKeepshareRedirects 跳 + 循环检测）——Go http.Client 的 CheckRedirect 在拒绝跨域时
// resp.Request.URL 是前一个请求 URL，无法拿到被拒绝的 mypikpak 目标；手动循环每跳检查
// Location 并逐跳重建请求，直到目标主机是 mypikpak 或无可跳转。
func followKeepshareShareID(ctx context.Context, client *http.Client, raw string) (string, error) {
	if client == nil {
		client = httpc.NewHTTPClient(httpc.Options{Transport: netutil.IsolatedTransport(), ClientTimeout: 30 * time.Second})
	}
	cur := raw
	seen := map[string]struct{}{}
	for i := range maxKeepshareRedirects {
		// 循环重定向检测：命中已访问 URL ⇒ 立即 fail-closed（不消耗剩余跳数）。
		if _, dup := seen[cur]; dup {
			return "", fmt.Errorf("keepshare redirect 链出现循环（第 %d 跳）: %s", i+1, raw)
		}
		seen[cur] = struct{}{}
		if id := shareIDFromFinalURL(cur); id != "" {
			return id, nil
		}
		next, done, err := followOneHop(ctx, client, cur)
		if err != nil {
			return "", err
		}
		if done != "" {
			if id := shareIDFromFinalURL(done); id != "" {
				return id, nil
			}
			return "", fmt.Errorf("keepshare 终点非 PikPak 分享: %s", done)
		}
		cur = next
	}
	return "", fmt.Errorf("keepshare redirect 链超过 %d 跳: %s", maxKeepshareRedirects, raw)
}

// followOneHop 单跳跟随：请求 cur，返回 (下一跳 URL, 终点, error)。
// 无重定向（Location 空）→ done=当前 URL；失效分享（console/shared/status）→ error 短路。
func followOneHop(ctx context.Context, client *http.Client, cur string) (next, done string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cur, nil)
	if err != nil {
		return "", "", err
	}
	// 干净 client：本函数手动控制重定向（禁用自动跟随避免 CheckRedirect 陷阱）。
	c := httpc.NewHTTPClient(httpc.Options{Transport: client.Transport, ClientTimeout: client.Timeout})
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		return "", "", err
	}
	loc := resp.Header.Get("Location")
	_ = resp.Body.Close()
	if loc == "" {
		// 无重定向：当前 URL 即终点
		return "", cur, nil
	}
	ref, rerr := url.Parse(loc)
	if rerr != nil {
		return "", "", fmt.Errorf("keepshare redirect Location 非法: %q", loc)
	}
	base, _ := url.Parse(cur)
	nextURL := base.ResolveReference(ref).String()
	// 失效分享短路：keepshare 重定向到 console/shared/status（分享不存在/已下架），
	// 立即返回错误（不继续跳，避免每个磁力多 3-5 个请求拖慢全量解析）。
	if h := hostOf(nextURL); strings.Contains(h, "keepshare") && strings.Contains(nextURL, "console/shared/status") {
		return "", "", fmt.Errorf("keepshare share invalid（分享不存在/已下架）: %s", nextURL)
	}
	return nextURL, "", nil
}

// hostOf 返回 URL 主机名（小写）。
func hostOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// shareIDFromFinalURL 从最终 URL 提取 PikPak 分享 id（mypikpak.com|net/s/<id>[/token]）。
func shareIDFromFinalURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if !strings.Contains(host, "mypikpak") {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) >= 2 && parts[0] == "s" && parts[1] != "" {
		return parts[1]
	}
	return ""
}

// listOwned 登录态递归列举分享文件；无 API 或失败返回 ok=false（回落匿名）。
func (r *URLResolver) listOwned(ctx context.Context, shareID string) ([]downloader.ResolvedFile, bool) {
	if r.api == nil {
		return nil, false
	}
	files, err := r.api.ListShareRecursive(ctx, shareID)
	if err != nil || len(files) == 0 {
		return nil, false
	}
	var out []downloader.ResolvedFile
	for _, f := range files {
		if f.Kind != driveKindFileMeta {
			continue
		}
		out = append(out, downloader.ResolvedFile{
			ID: f.ID, Name: f.Name, Size: f.Size,
			Type: f.MimeType, Hash: f.Hash,
		})
	}
	return out, len(out) > 0
}

// listAnon 匿名解析分享文件（含直链）。
func (r *URLResolver) listAnon(ctx context.Context, shareID, src string) ([]downloader.ResolvedFile, error) {
	meta, err := r.resolver.Resolve(ctx, src)
	if err != nil {
		return nil, fmt.Errorf("pikpak resolve share %s: %w", shareID, err)
	}
	var out []downloader.ResolvedFile
	for _, f := range meta.Files {
		if f.Kind != "" && f.Kind != driveKindFileMeta {
			continue
		}
		out = append(out, downloader.ResolvedFile{
			ID: f.ID, Name: f.Name, Size: f.Size,
			Type:       mediaTypeOf(f.Name),
			Hash:       f.Hash,
			DirectLink: f.DirectLink,
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: share %s has no files", ErrShareNotFound, shareID)
	}
	return out, nil
}

// fillSingle 单文件时同时填 Filename/Size（调用方无需判断 Files 长度）。
// resolvedShareURL 返回解析结果里应回填的**归一分享 URL**：keepshare 镜像 → 真实
// mypikpak 分享 URL（供下游直接提交下载）；其它形态原样。
//
// 契约（sdserver 链路依赖）：`/api/resolve` 返回的 URL 必须是可直接定位分享的形态，
// 调用方（sdserver）解析后选定目标文件，把该 URL + spx_target 提交 /api/cloud/download。
func resolvedShareURL(rawURL, shareID string) string {
	if strings.Contains(strings.ToLower(hostOf(rawURL)), "keepshare") && shareID != "" {
		return "https://mypikpak.com/s/" + shareID
	}
	return rawURL
}

func (r *URLResolver) fillSingle(info *downloader.ResolveInfo) {
	if len(info.Files) == 1 {
		info.Filename = info.Files[0].Name
		info.Size = info.Files[0].Size
	}
}

// mediaTypeOf 由文件名推导内容类型（视频/图片/其它；未知返回空串）。
func mediaTypeOf(name string) string {
	lower := strings.ToLower(name)
	switch {
	case media.IsVideoName(name):
		if strings.HasSuffix(lower, ".mkv") {
			return "video/x-matroska"
		}
		if strings.HasSuffix(lower, ".avi") {
			return "video/x-msvideo"
		}
		return "video/mp4"
	case strings.HasSuffix(lower, ".jpg"), strings.HasSuffix(lower, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(lower, ".png"):
		return "image/png"
	case strings.HasSuffix(lower, ".srt"):
		return "application/x-subrip"
	}
	return ""
}
