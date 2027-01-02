// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ai

// handlers.go 是 AI 域的 **HTTP 面**（Phase 6：HTTP 面归域，判据 52）。
//
// 迁移史：此前是装配根 `pkg/server/ai_insight_handler.go` + `ai_privacy.go` + `ai_quota.go`
// 三个文件（5 个端点）。它们只依赖本域的两个实例（`AIInsight` / `AIPrivacy`）+ 一个
// 抽样能力 + 审计出口，却让装配根长期持有本域的 HTTP 面。
//
// 约束（设计 §5.2）：
//   - `HTTPDeps` 只收**惰性访问器**与**窄回调**（不持 `*Handlers`、不持整包 metrics）；
//   - 未装配（`Insight`/`Privacy` 为 nil）⇒ 400「未启用」（**保持原语义**，不是 503：AI
//     未启用是「配置关闭」而非「装配缺失」，判据 32 不得改对外行为）；
//   - 路由由 `Routes(Endpoints)` 声明（本包已有），`Endpoints()` 直接产出。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/textx"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// HTTPDeps 是 AI 域 HTTP 面的能力注入。
type HTTPDeps struct {
	// Insight 返回文件洞察器（nil = 未启用 ⇒ 端点 400「AI 洞察未启用」）。
	Insight func() *AIInsight
	// Privacy 返回 AI 派生数据隐私管理器（nil = 未启用 ⇒ 400「AI 隐私未启用」）。
	Privacy func() *AIPrivacy
	// Sample 读取文件首 4KiB 抽样文本（**卷感知**；装配层提供）。
	// 返回 (文本, mtime, error)；空文本 ⇒ ErrNotTextFile。
	Sample func(ctx context.Context, owner, rel, volumeHint string) (string, int64, error)
	// Audit 记录业务审计（动作/目标/结果/详情）；nil = 不记录。
	Audit func(ctx context.Context, action, objectType, object, result, detail string)
	// Logger 是业务日志器（nil → 静默）。
	Logger *slog.Logger
}

// HTTPHandlers 是 AI 域 HTTP 面的载体。
type HTTPHandlers struct{ d HTTPDeps }

// NewHTTPHandlers 构造 AI 域 HTTP 面。
func NewHTTPHandlers(d HTTPDeps) *HTTPHandlers { return &HTTPHandlers{d: d} }

// Endpoints 返回本域的全部端点（供 `Routes(Endpoints)` 绑定）。
func (s *HTTPHandlers) Endpoints() Endpoints {
	return Endpoints{
		Summarize:    s.HandleSummarize,
		Tag:          s.HandleTag,
		Quota:        s.HandleQuota,
		Privacy:      s.HandlePrivacy,
		PrivacyPurge: s.HandlePrivacyPurge,
	}
}

// insight / privacy / sample / audit 是 nil 安全访问器（Deps 字段是函数类型，未注入即 nil）。
func (s *HTTPHandlers) insight() *AIInsight {
	if s == nil || s.d.Insight == nil {
		return nil
	}
	return s.d.Insight()
}

func (s *HTTPHandlers) privacy() *AIPrivacy {
	if s == nil || s.d.Privacy == nil {
		return nil
	}
	return s.d.Privacy()
}

func (s *HTTPHandlers) sample(ctx context.Context, owner, rel, volumeHint string) (string, int64, error) {
	if s.d.Sample == nil {
		return "", 0, fs.ErrNotExist
	}
	return s.d.Sample(ctx, owner, rel, volumeHint)
}

func (s *HTTPHandlers) audit(ctx context.Context, action, objectType, object, result, detail string) {
	if s == nil || s.d.Audit == nil {
		return
	}
	s.d.Audit(ctx, action, objectType, object, result, detail)
}

// 审计结果取值（与装配根 AuditResultSuccess/Error 同字面量）。
const (
	auditResultSuccess = "success"
	auditResultError   = "error"
)

// writeAIError 写 JSON 错误。
func writeAIError(w http.ResponseWriter, code int, msg string) {
	httpjson.SendError(w, code, msg)
}

// writeAISampleError 把「抽样读文件」的失败映射成状态码。
//
// 为什么需要（2026-12-04 审计）：此前两个 handler 都写成
//
//	if err == ErrNotTextFile { 400 } else { 404 "文件不存在" }
//
// 两个问题：① 哨兵用 `==` 比较，任何包装（`%w`）都会让它静默失效；
// ② **其余所有错误（权限/IO/后端不可达）全被说成「文件不存在」** —— 用户会去刷新列表找文件，
// 而真实原因是读不了。现在：`errors.Is` 判哨兵；`fs.ErrNotExist` → 404；其余 → 500 带原因。
func writeAISampleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotTextFile):
		writeAIError(w, http.StatusBadRequest, "非文本文件")
	case errors.Is(err, fs.ErrNotExist):
		writeAIError(w, http.StatusNotFound, "文件不存在")
	default:
		writeAIError(w, http.StatusInternalServerError, "读取文件失败: "+err.Error())
	}
}

// HandleSummarize 处理 `POST /api/ai/summarize?filename=<rel>`（200 {summary} | 400 | 404 | 502）。
// owner 从认证上下文派生（owner 隔离：只能洞察自己文件）。
func (s *HTTPHandlers) HandleSummarize(w http.ResponseWriter, r *http.Request) {
	s.insightEndpoint(w, r, "sum", ActionAISummarize, func(resp string, sampleLen int) (any, string) {
		summary := textx.TruncateRunes(resp, MaxSummaryRunes, "")
		return map[string]string{"summary": summary}, fmt.Sprintf("tokens≈%d", sampleLen/4)
	})
}

// HandleTag 处理 `POST /api/ai/tag?filename=<rel>`（200 {tags:[...]}）。
func (s *HTTPHandlers) HandleTag(w http.ResponseWriter, r *http.Request) {
	s.insightEndpoint(w, r, "tag", ActionAITag, func(resp string, _ int) (any, string) {
		tags := NormalizeTags(resp)
		return map[string]any{"tags": tags}, fmt.Sprintf("tags=%d", len(tags))
	})
}

// insightEndpoint 是 summarize / tag 的**共用骨架**（除「响应规整」外逐字相同）：
// 未启用 → 400；缺参/路径穿越 → 400；抽样 → 缓存 → 配额 → 网关 → 审计 → 缓存写回。
//
// 抽骨架的原因：两个端点的全部前置校验与配额/审计语义必须完全一致（否则一处改了另一处
// 没改就分叉）；差异只有「怎么把 LLM 文本变成响应 JSON + 审计 detail」。
func (s *HTTPHandlers) insightEndpoint(w http.ResponseWriter, r *http.Request, kind, action string,
	shape func(resp string, sampleLen int) (body any, detail string)) {
	ins := s.insight()
	if ins == nil || !ins.Enabled() {
		writeAIError(w, http.StatusBadRequest, "AI 洞察未启用")
		return
	}
	filename := r.URL.Query().Get("filename")
	if filename == "" {
		writeAIError(w, http.StatusBadRequest, "filename 必填")
		return
	}
	if _, err := pathguard.ValidateFilePath(filename); err != nil {
		writeAIError(w, http.StatusBadRequest, err.Error())
		return
	}
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	volName := r.URL.Query().Get("volume")
	cacheKey := filename
	if volName != "" {
		cacheKey = volName + ":" + filename
	}
	text, mtime, err := s.sample(r.Context(), owner, filename, volName)
	if err != nil {
		writeAISampleError(w, err)
		return
	}
	// 缓存命中（mtime 未变）。缓存是可选的派生加速：未注入（如 NewAIInsightWithGate 装配/测试路径）
	// 时跳过，不得因 nil *InsightCache 调方法 panic。
	cache := ins.Cache()
	if cache != nil {
		if got, _, ok, _ := cache.Get(r.Context(), owner, cacheKey, kind, mtime); ok {
			httpjson.WriteBody(w, http.StatusOK, got)
			return
		}
	}
	// 配额前置门（roadmap 11.9-⑦）：超限 429 不调网关 + quota_exceeded 审计。
	if ins.Quota() != nil {
		est := len(text) / 4
		if qerr := ins.Quota().CheckAndCharge(owner, est); qerr != nil {
			s.audit(r.Context(), action, "file", filename, "quota_exceeded", qerr.Error())
			writeAIError(w, http.StatusTooManyRequests, "AI 配额超限: "+qerr.Error())
			return
		}
	}
	system, user := InsightPrompts(filename, text)
	resp, err := ins.Advise(r.Context(), system, user)
	if err != nil {
		s.audit(r.Context(), action, "file", filename, auditResultError, err.Error())
		writeAIError(w, http.StatusBadGateway, "AI 网关失败: "+err.Error())
		return
	}
	payload, detail := shape(resp, len(text))
	s.audit(r.Context(), action, "file", filename, auditResultSuccess, detail)
	body, _ := json.Marshal(payload)
	if cache != nil {
		_ = cache.Put(r.Context(), owner, cacheKey, kind, mtime, body)
	}
	httpjson.WriteBody(w, http.StatusOK, body)
}

// HandleQuota 处理 `GET /api/ai/quota`（配额未启用 → 400；管理员可查他人）。
func (s *HTTPHandlers) HandleQuota(w http.ResponseWriter, r *http.Request) {
	ins := s.insight()
	if ins == nil || ins.Quota() == nil {
		writeAIError(w, http.StatusBadRequest, "AI 配额未启用")
		return
	}
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	if o := r.URL.Query().Get("owner"); o != "" {
		o = storage.NormalizeOwner(o)
		if o != owner && !aiIsAdmin(authn.PrincipalFrom(r.Context())) {
			writeAIError(w, http.StatusForbidden, "无权查看他人配额")
			return
		}
		owner = o
	}
	httpjson.Send(w, http.StatusOK, map[string]any{
		"owner": owner,
		"usage": ins.Quota().Usage(owner),
	})
}

// aiIsAdmin 判定主体角色是否为 admin（与全仓 requireRole 同口径；空角色视为 user）。
func aiIsAdmin(p *authn.Principal) bool {
	if p == nil {
		return false
	}
	role := p.Role
	if role == "" {
		role = string(accesskey.RoleUser)
	}
	return role == string(accesskey.RoleAdmin)
}

// HandlePrivacy 处理 `GET /api/ai/privacy`（AI 派生数据可见性清单）。
func (s *HTTPHandlers) HandlePrivacy(w http.ResponseWriter, r *http.Request) {
	p := s.privacy()
	if p == nil || !p.Enabled() {
		writeAIError(w, http.StatusBadRequest, "AI 隐私未启用")
		return
	}
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	if p.Root() == nil {
		writeAIError(w, http.StatusInternalServerError, "存储不可用")
		return
	}
	httpjson.Send(w, http.StatusOK, map[string]any{
		"enabled":    true,
		"key_source": "volume-master-key",
		"artifacts":  p.List(p.Root(), owner),
	})
}

// HandlePrivacyPurge 是 `POST /api/ai/privacy/purge`（删除 owner 全部 AI 派生数据；
// 用户行使删除权；审计 ai.privacy_purge）。
func (s *HTTPHandlers) HandlePrivacyPurge(w http.ResponseWriter, r *http.Request) {
	p := s.privacy()
	if p == nil || !p.Enabled() {
		writeAIError(w, http.StatusBadRequest, "AI 隐私未启用")
		return
	}
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	if p.Root() == nil {
		writeAIError(w, http.StatusInternalServerError, "存储不可用")
		return
	}
	n, err := p.PurgeOwner(p.Root(), owner)
	if err != nil {
		writeAIError(w, http.StatusInternalServerError, "清除失败: "+err.Error())
		return
	}
	s.audit(r.Context(), "ai.privacy_purge", "privacy", owner, auditResultSuccess, fmt.Sprintf("deleted=%d", n))
	httpjson.Send(w, http.StatusOK, map[string]any{"deleted": n})
}
