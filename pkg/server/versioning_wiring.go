// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/server/sourceview"
	"github.com/cocomhub/sproxy/pkg/server/versioning"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// versioningRoute 把「以 versioning.Service 为接收者」的 handler 适配成路由表形态。
func versioningRoute(fn func(*versioning.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.versionSvc, w, r)
	}
}

// wireVersioning 把版本管理 HTTP 面的窄能力注入 versioning.Service。
// 装配根在 RegisterRoutes 调用；测试手工构造 `&Handlers{}` 后赋值也须调用（判据 30）。
func (h *Handlers) wireVersioning() {
	if h == nil {
		return
	}
	// 惰性创建：测试手工构造 `&Handlers{}` 时往往没有字面量初始化本服务（判据 30 的补充）。
	if h.versionSvc == nil {
		h.versionSvc = &versioning.Service{}
	}
	h.versionSvc.SetDeps(h.fileService(), h.tenantFor,
		func(ctx context.Context, owner, rel, hint string) (*sourceview.Source, bool) {
			return h.resolveOwnerSource(ctx, owner, rel, hint)
		},
		func(_ context.Context, owner, _ string) (versioning.ChecksumStore, bool) {
			return h.checksumStoreFor(owner), true
		},
		h.quotaScopeFor,
		h.volumePoolForTenant,
		func() *Config {
			if h.cfgPtr == nil {
				return nil
			}
			return h.cfgPtr.Load()
		},
		h.globalRoot,
		func(ctx context.Context, kind, owner, rel string, size int64) {
			if h.eventBus() != nil {
				h.eventBus().OnFileEvent(kind, owner, rel, size)
			}
		},
		func(ctx context.Context, owner string, root *storage.Root, rel string) error {
			return (filesMetaPolicy{h: h}).WriteMeta(ctx, owner, root, rel, nil)
		},
		h.acquireFileLock,
		crossVolumeCopy,
		FileChecksumRoot,
		h.defaultVolumeAllows,
		h.locateOwnerFileForVersioning,
		h.logger,
		func(ctx context.Context, evt versioning.Record) {
			h.RecordAudit(ctx, AuditEvent{
				Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
				Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
			})
		})
}

// 让类型引用被使用（Deps 参数类型来自这些包）。
var _ = (*files.VersionLocation)(nil)

// filesMetaWriteAfterRestore 是版本恢复后 meta 重算的装配层薄转发（既有调用点零改动）。
func (h *Handlers) filesMetaWriteAfterRestore(dstRoot *storage.Root, owner, targetRel string) error {
	return h.versionSvc.FilesMetaWriteAfterRestore(dstRoot, owner, targetRel)
}

// locateOwnerFileForVersioning 适配 locateOwnerFile 为 versioning.Deps 的窄签名。
func (h *Handlers) locateOwnerFileForVersioning(owner, rel string) (*storage.Tenant, string, bool) {
	return h.locateOwnerFileForVerify(owner, rel)
}
