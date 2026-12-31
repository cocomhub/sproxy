// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/pkg/server/notify"

	"github.com/cocomhub/sproxy/pkg/audit"

	"github.com/cocomhub/sproxy/pkg/server/auditview"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// systemAuditScope 是请求面合规事件的**合成作用域**（设计 E1：所有审计都有作用域）。
const systemAuditScope = "system"

// 审计结果取值（对外视图契约）。
const (
	// AuditResultSuccess 表示操作成功完成。
	AuditResultSuccess = "success"
	// AuditResultDenied 表示操作被拒绝（校验失败/权限不足等客户端侧拒绝）。
	AuditResultDenied = "denied"
	// AuditResultError 表示操作因错误失败（IO 错误/对象不存在等）。
	AuditResultError = "error"
)

// AuditEvent 是审计读面对外事件（定义在 audit 域包；此处别名保持既有引用零改动）。
type AuditEvent = audit.AuditEvent

// firstNonEmpty 返回第一个非空字符串（审计 Owner 的「显式优先、否则回退」语义）。
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// auditEventFromEntry 把统一审计条目投影为对外审计事件（委托 audit 域包唯一实现）。
func auditEventFromEntry(e audit.Entry) AuditEvent { return audit.EventFromEntry(e) }

// auditVolumeFallback 只在「既无显式值、ctx 也未绑定」时，为**单卷部署**的文件/卷域事件
// 补上唯一卷名（此时按构造必然落在该卷，是真值而非猜测）。
//
// ctx 绑定值**不**在此读取：它由 `pkg/audit.Service.fillContext` 统一提取（唯一实现），
// 本函数只处理"服务端无从得知、但可由部署形态推出"的兜底。多卷部署一律留空——自动放置
// 可能落在非默认卷，猜默认卷会记错归属。
func (h *Handlers) auditVolumeFallback(evt AuditEvent) string {
	if evt.ObjectType != "file" && evt.ObjectType != "volume" {
		return ""
	}
	if h.volSet == nil {
		return ""
	}
	if all := h.volSet.All(); len(all) == 1 && all[0].Name != "" {
		return all[0].Name
	}
	return ""
}

// RecordAudit 输出一条结构化审计日志（经**唯一审计服务** pkg/audit 写入）。
//
// actor/mesh 未显式填写时自动从请求 ctx 读取（authMiddleware 注入）；Owner 取 **AK 租户键**
// （设计 §5.7：权限过滤的唯一权威字段 = Owner，且**不得**用 Principal.Owner——它是 IdP claim）。
// 通知中心 dispatch 与审计 slog 行保持原语义。RecordAudit 不 panic：审计失败绝不中断业务。
func (h *Handlers) RecordAudit(ctx context.Context, evt AuditEvent) {
	if evt.Actor == "" {
		evt.Actor = authn.ActorFrom(ctx)
	}
	if evt.Mesh == "" {
		evt.Mesh = MeshFrom(ctx)
	}
	if evt.TS.IsZero() {
		evt.TS = time.Now()
	}
	if evt.Action == "upload" {
		audit.EnrichUploadTrace(ctx, &evt.UploadTraceFields, evt.TS)
	}
	if h.AuditService != nil {
		if evt.Volume == "" && auditVolumeFrom(ctx) == "" {
			evt.Volume = h.auditVolumeFallback(evt)
		}
		entry := audit.Entry{
			Scope:   audit.ScopeID(systemAuditScope),
			Kind:    audit.KindEvent,
			Type:    audit.TypeSensitive,
			Action:  evt.Action,
			Actor:   evt.Actor,
			Owner:   firstNonEmpty(evt.Owner, authn.ActorFrom(ctx)), // 显式归属优先；否则租户键 = AK（非 Principal.Owner）
			Mesh:    evt.Mesh,
			ObjType: evt.ObjectType,
			Object:  evt.Object,
			Result:  audit.Result(evt.Result),
			Detail:  evt.Detail,
			Volume:  evt.Volume, // 显式 > ctx（fillContext）；空则由服务端补齐
			TS:      evt.TS,
		}
		evt.ApplyToEntry(&entry)
		_ = h.AuditService.Emit(ctx, entry)
	}
	// 通知中心 dispatch：按规则路由到渠道（异步，绝不阻塞审计/业务）；nil = 未启用零回归。
	if h.notifyCenter != nil {
		// 通知域只依赖自己的 Event（不反向依赖装配层，R6）：这里做一次字段映射。
		h.notifyCenter.Dispatch(context.WithoutCancel(ctx), notify.Event{
			Action: evt.Action, Object: evt.Object, Result: evt.Result,
			Detail: evt.Detail, TS: evt.TS,
		})
	}
	logger := h.auditLogger
	if logger == nil {
		logger = slog.Default()
	}
	logger.InfoContext(ctx, "audit",
		"action", evt.Action,
		"actor", evt.Actor,
		"mesh", evt.Mesh,
		"object_type", evt.ObjectType,
		"object", evt.Object,
		"result", evt.Result,
		"detail", evt.Detail,
		"ts", evt.TS.Format(time.RFC3339Nano),
	)
}

// isAuditAdmin 判定请求主体是否为审计读面管理员（与 /api/credentials、/api/usage/report
// **同源**：账号级 Key.Role==RoleAdmin；经 ctx 身份解析 ⇒ 主 mux 与隧道内层的裁决一致，
// 不需要两套路由包装）。
func (h *Handlers) isAuditAdmin(actor string) bool {
	return actor != "" && h.credentials.GetRole(actor) == "admin"
}

// auditReadAllowed 是审计读面的权限裁决（设计 docs/archive/2026-10-19-audit-service.md
// §5.7 / M1-11，**审核 P0**）：仅管理员可读全量。非管理员（含未认证主体与隧道内非管理员
// 主体）**一律拒绝** —— 审计条目含 actor/mesh/object/detail/source_ip/request_id/volume，
// 是最低权限主体可读的**全局证据链**，泄露面随 secrets/presign/DAV/S3/sync 全量纳入而放大。
//
// 安全默认（fail-closed）：将来开放「用户维度视图」时，必须在本函数内改为「返回该 owner
// 的过滤视图 + 脱敏（actor/source_ip/request_id）」；**绝不**在视图未就绪时放宽为全量回退，
// 且 `Owner == ""` 的条目对非管理员恒不可见。
func (h *Handlers) auditReadAllowed(r *http.Request) bool {
	// **主体自身角色优先**：已认证主体（含 OIDC/装配层注入、回环无认证兜底）的 Principal.Role
	// 就是权威角色，不再要求 AK 一定存在于凭据环（否则「无 AK 的管理员主体」会被判非管理员，
	// 例如管理员类 UI e2e 与服务端自同步链路）。回退保留按 AK 查环的旧行为。
	if p := authn.PrincipalFrom(r.Context()); p != nil && p.Role == "admin" {
		return true
	}
	return h.isAuditAdmin(authn.ActorFrom(r.Context()))
}

// auditView 返回审计读面的载体（Phase 6 归域 pkg/server/auditview）。
//
// 注入窄能力：热段 journal + 审计服务（内存索引/冷段元数据缓存）+ 冷段 FS +
// 读面权限裁决 + 告警出口 + 日志。装配层不再持有读面的三个 handler。
func (h *Handlers) auditView() *auditview.Service {
	return auditview.New(auditview.Deps{
		Journal:     func() *audit.FileJournal { return h.auditJournal },
		Service:     func() *audit.Service { return h.AuditService },
		ColdFS:      h.auditColdFS,
		ReadAllowed: h.auditReadAllowed,
		Warn:        h.auditWarn,
		Logger:      h.auditLogger,
	})
}

// auditColdFS 返回冷段归档存储（`audit.archive_volume` 卷优先，其次 `audit.archive_dir`）。
//
// 与归档写侧**共用同一构造**（`newColdArchiveFS`）⇒ 读写看到同一布局；未配置归档 ⇒ nil
// （读面跳过冷段，零开销）。
func (h *Handlers) auditColdFS() syncpkg.FS {
	if h.cfgPtr == nil {
		return nil
	}
	cfg := h.cfgPtr.Load()
	if cfg == nil {
		return nil
	}
	logger := h.auditLogger
	if logger == nil {
		logger = slog.Default()
	}
	return newColdArchiveFS(cfg, h.volSet, logger)
}

// auditWarn 记录审计读面告警（失败不打断读：审计读面 best-effort，但必须留痕 ✓）。
func (h *Handlers) auditWarn(msg string, err error) {
	logger := h.auditLogger
	if logger == nil {
		logger = slog.Default()
	}
	if err != nil {
		logger.Warn(msg, "error", err.Error())
		return
	}
	logger.Warn(msg)
}
