// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"
	"sort"
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/backupview"
	"github.com/cocomhub/sproxy/pkg/server/secretsview"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"
)

// backupRoute 把「以 backupview.Service 为接收者」的 handler 适配成路由表要求的
// `func(*Handlers, http.ResponseWriter, *http.Request)`（与 cacheSvcRoute 同形）。
func backupRoute(fn func(*backupview.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.backup, w, r)
	}
}

// wireBackup 把备份面的窄能力依赖注入 backupview.Service。
// 装配根在 RegisterRoutes 调用；**测试手工构造 `&Handlers{}` 时也必须调用**
// （否则 backupview.Service 零值 ⇒ "卷功能未装配"，是判据 16 的装配侧补充）。
func (h *Handlers) wireBackup() {
	if h == nil || h.backup == nil {
		return
	}
	// 备份 HTTP 面：卷解析 + 目标写面构造 + 审计映射（全为窄能力函数字段）。
	h.backup.SetDeps(h.volSet, h.volumeTenant, h.volumeAllowedFor, h.quotaScopeFor,
		func() trusted.Options { return h.trustedWrapOpts() }, h.storageMgr,
		func(owner string, fs syncpkg.FS) syncpkg.FS { return h.stagingQuotaFS(owner, fs) },
		h.quotaWaitTimeout, h.logger,
		func(c context.Context, evt backupview.Record) {
			h.RecordAudit(c, AuditEvent{
				Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
				Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
			})
		})
	// 文件变更事件面：归属解析（SSE 按 owner 隔离）。
	// owner 默认 secrets 卷管理面：租户解析 + 归属解析 + 日志 + 审计映射。
	h.secretsView.SetTenantResolver(h.tenantFor)
	h.secretsView.SetLogger(h.logger)
	h.secretsView.SetSecretReferenceChecker(h.secretRefVolumes)
	h.secretsView.SetEventSink(func(c context.Context, evt secretsview.Event) {
		h.RecordAudit(c, AuditEvent{
			Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
			Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
		})
	})
}

// secretRefVolumes 返回引用默认 secrets 桶某密钥的卷名（owner 视图 + 全局卷；配置/用户卷均查 Extra.secret_url）。
func (h *Handlers) secretRefVolumes(owner, name string) []string {
	if h == nil || h.volSet == nil {
		return nil
	}
	target := "secrets://default-secrets/" + name
	seen := map[string]bool{}
	var out []string
	for _, v := range h.volSet.All() {
		if v.Owner != "" && v.Owner != owner {
			continue
		}
		if v.Extra == nil {
			continue
		}
		s, _ := v.Extra["secret_url"].(string)
		if strings.TrimSpace(s) != target || seen[v.Name] {
			continue
		}
		seen[v.Name] = true
		out = append(out, v.Name)
	}
	sort.Strings(out)
	return out
}
