// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package verify

// handler.go 是 checksum 巡检的 **HTTP 面**（Phase 6：HTTP 面归域）。
//
// 迁移史：此前位于装配根 `pkg/server/verify_handler.go` —— 巡检实现早已在本包，根侧只做
// 请求解析 + 审计 + 告警联动 + 响应写出，却让装配根长期持有本域的一个 handler。
// 迁移后本包自带 `Routes()`，装配层只做构造与 `router.Register`（判据 52）。
//
// 对外行为逐字不变（判据 32）：同样的请求体上限、同样的错误文案与状态码、同样的审计
// action/objectType/detail 格式、同样的告警挂点条件。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// maxVerifyBodyBytes 是巡检请求体上限（只允许 {"volume":"","force":true}）。
const maxVerifyBodyBytes = 4096

// msgBadRequestBody 是请求体校验失败的统一文案（与装配根同源语义）。
const msgBadRequestBody = "请求体解析失败"

// verifyOwnerFor 解析巡检 owner：actor 非空用 actor；空 actor 且 Principal 为非 admin
// 角色（回环无认证兜底合成的 user）⇒ anonymous 租户，不能当「空 owner=admin 全租户」
// 扫描/隔离他人文件；仅显式 admin 角色或无 Principal（旧直调）保留全租户语义。
func verifyOwnerFor(r *http.Request) string {
	if p := authn.PrincipalFrom(r.Context()); p != nil && p.Role == string(accesskey.RoleAdmin) {
		return ""
	}
	if actor := authn.ActorFrom(r.Context()); actor != "" {
		return actor
	}
	if p := authn.PrincipalFrom(r.Context()); p != nil && p.Role != string(accesskey.RoleAdmin) {
		return storage.AnonymousOwner
	}
	return ""
}

// HandleVerify 处理 `POST /api/verify`。
// 请求体 JSON：`{"volume":"","force":true}`（volume 空 = 全部卷视图；force 保留给
// 客户端语义扩展，当前 busy 恒返回 Concurrent 报告不堆叠）。
// owner 从认证上下文派生：认证用户核本租户；回环无认证兜底（Principal 非 admin 且
// actor 空）→ anonymous 租户；仅 admin 角色（或无 Principal 旧直调）→ 全租户。
func (s *Service) HandleVerify(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxVerifyBodyBytes)
	var req struct {
		Volume string `json:"volume"`
		Force  bool   `json:"force"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // 未知字段不得静默忽略（volume 拼错会退化成全卷巡检）
	if err := dec.Decode(&req); err != nil {
		httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": msgBadRequestBody})
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": msgBadRequestBody})
		return
	}
	// I-3：读完全部 body 触发 bodyValidator EOF 哈希校验（Decode 不读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		httpjson.Send(w, http.StatusBadRequest, map[string]any{"success": false, "message": msgBadRequestBody})
		return
	}

	owner := verifyOwnerFor(r)
	rep := s.VerifyOnce(r.Context(), req.Volume, owner)

	// 结果写审计（定时巡检同款；detail 汇总计数）。
	detail := fmt.Sprintf("volume=%s ok=%d mismatched=%d missing=%d errors=%d skipped=%d",
		req.Volume, rep.Ok, len(rep.Mismatched), len(rep.Missing), len(rep.Errors), rep.Skipped)
	result := auditResultSuccess
	if len(rep.Mismatched) > 0 || len(rep.Missing) > 0 || len(rep.Errors) > 0 {
		result = auditResultError
	}
	s.audit(r.Context(), "verify", "volume", req.Volume, result, detail)

	// 告警联动：不一致（mismatched+missing）> 0 → alertEngine 挂点（source=checksum_mismatch）。
	if len(rep.Mismatched)+len(rep.Missing) > 0 {
		s.alert(r.Context(), storage.NormalizeOwner(owner), len(rep.Mismatched)+len(rep.Missing), detail)
	}

	httpjson.Send(w, http.StatusOK, rep)
}

// 审计结果取值（与装配根 `AuditResultSuccess/Error` 同字面量；R81 成功语义登记靠这层保证）。
const (
	auditResultSuccess = "success"
	auditResultError   = "error"
)

// audit 是 nil 安全审计出口（Deps.Audit 未注入 ⇒ 不记录，不 panic）。
func (s *Service) audit(ctx context.Context, action, objectType, object, result, detail string) {
	if s == nil || s.d.Audit == nil {
		return
	}
	s.d.Audit(ctx, action, objectType, object, result, detail)
}

// alert 是 nil 安全告警出口（Deps.Alert 未注入 ⇒ 不联动）。
func (s *Service) alert(ctx context.Context, owner string, count int, detail string) {
	if s == nil || s.d.Alert == nil {
		return
	}
	s.d.Alert(ctx, owner, count, detail)
}
