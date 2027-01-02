// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/pkg/server/cloudtasks"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// cloudTaskDeps 组装 cloudtasks 的窄依赖（无状态薄委托；不新增 Handlers 字段，R7）。
func (h *Handlers) cloudTaskDeps() cloudtasks.Deps {
	a := &cloudTasksAdapter{h: h}
	return cloudtasks.Deps{
		Tasks:   a,
		Groups:  a,
		Tenants: a,
		Volumes: a,
		Quota:   a,
		Targets: a,
		Audit:   a,
		Logger:  h.logger,
	}
}

// cloudTaskService 构造云任务编排核心（单实例：archiveUsage 登记与删除需同实例）。
func (h *Handlers) cloudTaskService() *cloudtasks.Service {
	h.cloudServiceOnce.Do(func() {
		h.cloudService = cloudtasks.New(h.cloudTaskDeps())
	})
	return h.cloudService
}

// cloudTaskHandler 适配 HTTP 入口：owner 由装配层解析后显式传给核心（§4/§9.5）。
func (h *Handlers) cloudTaskHandler(fn func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fn(w, r, cloudTaskOwnerFor(r))
	}
}

// cloudTaskOwnerFor：actor 非空用 actor；空 actor 且 Principal 非 admin（回环 user 兜底）
// ⇒ anonymous（不能落进 OwnerVisible 空 owner=全量）；仅 admin 角色或无 Principal 保留全量。
func cloudTaskOwnerFor(r *http.Request) string {
	ctx := r.Context()
	if p := authn.PrincipalFrom(ctx); p != nil && p.Role == string(accesskey.RoleAdmin) {
		return ""
	}
	if actor := authn.ActorFrom(ctx); actor != "" {
		return actor
	}
	if p := authn.PrincipalFrom(ctx); p != nil && p.Role != string(accesskey.RoleAdmin) {
		return storage.AnonymousOwner
	}
	return ""
}

// deleteGroupArchive / deleteCloudArchive 委托 cloudtasks（既有测试/联动调用入口）。
func (h *Handlers) deleteGroupArchive(owner, archiveFile string) error {
	return h.cloudTaskService().DeleteGroupArchive(owner, archiveFile)
}

func (h *Handlers) deleteCloudArchive(owner, archiveName string) error {
	return h.cloudTaskService().DeleteCloudArchive(owner, archiveName)
}

// recordBypassWrite 是 cloud 转存产物的派生状态登记钩子（与归档转存同源）。
func (h *Handlers) recordBypassWrite(owner, rel string, size int64, checksum, volume string, root *storage.Root) {
	h.cloudTaskService().RecordBypassWrite(owner, rel, size, checksum, volume, root)
}
