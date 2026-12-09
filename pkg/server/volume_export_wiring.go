// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/checksum"

	"github.com/cocomhub/sproxy/pkg/server/volumeexport"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// volumeexportRoute 把「以 volumeexport.Service 为接收者」的 handler 适配成路由表形态。
func volumeexportRoute(fn func(*volumeexport.Service, http.ResponseWriter, *http.Request)) func(*Handlers, http.ResponseWriter, *http.Request) {
	return func(h *Handlers, w http.ResponseWriter, r *http.Request) {
		fn(h.volumeExport, w, r)
	}
}

// wireVolumeExport 把卷导出/导入面的窄能力注入 volumeexport.Service。
func (h *Handlers) wireVolumeExport() {
	if h == nil {
		return
	}
	// 惰性创建（判据 30 补充：手工构造 `&Handlers{}` 的夹具不必加字面量字段）。
	if h.volumeExport == nil {
		h.volumeExport = &volumeexport.Service{}
	}
	volumeexport.SetFileChecksum(FileChecksumRoot)
	h.volumeExport.SetDeps(
		func() *registry.Set { return h.volSet },
		h.volumeTenant, h.tenantFor,
		h.fileService,
		func(owner string) volumeexport.ChecksumStore {
			if cs := h.checksumStoreFor(owner); cs != nil {
				return cs
			}
			return nil
		},
		h.localVolumeFileExists,
		h.logger,
		func(ctx context.Context, evt volumeexport.Record) {
			h.RecordAudit(ctx, AuditEvent{
				Action: evt.Action, Volume: evt.Volume, ObjectType: evt.ObjectType,
				Object: evt.Object, Result: evt.Result, Detail: evt.Detail,
			})
		})
}

// ledgerGetVolume / ledgerSetVolume 是按卷维度读写摘要台账的共享 helper
// （导出交叉校验、恢复回填、镜像等多处使用，留装配层作为唯一实现）。
func ledgerGetVolume(ledger checksum.ChecksumStoreIface, vol, rel string) (string, bool) {
	if vol != "" {
		if v, ok := ledger.(checksum.VolumeKeyedStore); ok {
			return v.GetInVolume(vol, rel)
		}
	}
	return ledger.Get(rel)
}

// ledgerSetVolume 按卷维度写台账（实现不支持卷维度 / vol 为空 ⇒ 回落旧无卷键）。
func ledgerSetVolume(ledger checksum.ChecksumStoreIface, vol, rel, sum string) {
	if vol != "" {
		if v, ok := ledger.(checksum.VolumeKeyedStore); ok {
			v.SetInVolume(vol, rel, sum)
			return
		}
	}
	ledger.Set(rel, sum)
}
