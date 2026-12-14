// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalsource

// resolve.go 是**通用 URL 解析入口**的 HTTP 面（`GET /api/resolve`）。
//
// 迁移史（Phase 6）：此前位于装配根 `pkg/server/resolve_handler.go`。它只依赖一个能力
// （downloader 的 URL 解析注册表）+ 日志，属外部源域的读面，故归位到本包。
//
// 设计不变（用户裁定 2026-10-23）：**统一解析入口，扩展按 URL 自动识别**（pikpak 分享等由
// downloader.Registry 的 URLResolver 扩展提供），不为每种分享类型新增专用端点。
//
// 方法选 GET 的根因：本接口**只读**（不产生状态变更），GET 语义正确；同时避免
// R35-b（变更型路由必须登记业务审计）把只读查询误纳入审计动作。

import (
	"context"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/downloader"
)

// URLResolver 是通用 URL 解析能力（装配层注入 downloader.Registry 的窄面）。
type URLResolver interface {
	ResolveURL(ctx context.Context, rawURL string) (*downloader.ResolveInfo, error)
}

// HandleResolve 处理 `GET /api/resolve?url=...`：通用 URL → 资源信息（大小/类型/文件清单）。
func (s *Service) HandleResolve(w http.ResponseWriter, r *http.Request) {
	resolver := s.urlResolver()
	if resolver == nil {
		httpjson.Send(w, http.StatusServiceUnavailable, map[string]string{"error": "URL 解析接口未装配（pikpak 扩展未注册）"})
		return
	}
	target := strings.TrimSpace(r.URL.Query().Get("url"))
	if target == "" {
		httpjson.Send(w, http.StatusBadRequest, map[string]string{"error": "url 不能为空"})
		return
	}
	info, err := resolver.ResolveURL(r.Context(), target)
	if err != nil {
		// 扩展解析失败（分享不存在/网络错误）→ 502（上游资源问题），保留原因便于排查。
		httpjson.Send(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	// **绝不回 200 + `null`**（修复 2026-11-11）：`json.Marshal(nil 指针)` 得到字面量 `null`，
	// 客户端 `json.Decode(&out)` 对 `null` **不报错**且保持零值 ⇒ 调用方看到"成功但字段全空"，
	// 真实故障被掩盖（实测 sdserver `/api/resolve` 全量 null ⇒ 误报"分享内无合格视频"）。
	// 这里 fail-closed 成 502 + 明确文案，保证客户端一定能区分"空"与"结果"。
	if info == nil {
		if lg := s.logger(); lg != nil {
			lg.Error("resolve 返回 nil 载荷（fail-closed 成 502，避免 200+null）", "handler", "resolveURL", "url", target)
		}
		httpjson.Send(w, http.StatusBadGateway, map[string]string{"error": "解析返回空载荷"})
		return
	}
	httpjson.Send(w, http.StatusOK, info)
}

// urlResolver 是 nil 安全访问器。
func (s *Service) urlResolver() URLResolver {
	if s == nil || s.d.URLResolver == nil {
		return nil
	}
	return s.d.URLResolver()
}
