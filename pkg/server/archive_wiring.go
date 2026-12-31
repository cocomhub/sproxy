// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// archive_wiring.go 是归档打包 HTTP 面的**装配点**（Phase 6：HTTP 面已归域 pkg/server/archive）。
//
// 注入的窄能力：租户解析 / 卷集合快照 / 卷定位 / 外部卷判定 / 默认卷 ACL / 本地卷存在性 /
// 卷租户 / 归档密钥 / 审计出口 / 日志。

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"

	"github.com/cocomhub/sproxy/pkg/server/archive"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// archiveSvc 返回归档打包 HTTP 面的载体（Phase 6 归域 pkg/server/archive）。
//
// 注入窄能力：租户解析 / 卷集合快照 / 卷定位 / 外部卷判定 / 默认卷 ACL / 本地卷存在性 /
// 卷租户 / 归档密钥 / 审计 / 日志。
func (h *Handlers) archiveSvc() *archive.Service {
	return archive.New(archive.Deps{
		TenantFor: h.tenantFor,
		AllVolumes: func() []volume.Volume {
			if h.volSet == nil {
				return nil
			}
			return h.volSet.All()
		},
		LocateOwnerFile:       h.locateOwnerFile,
		IsExternalOnly:        h.isExternalOnlySource,
		DefaultVolumeAllows:   h.defaultVolumeAllows,
		LocalVolumeFileExists: h.localVolumeFileExists,
		VolumeTenant:          h.volumeTenant,
		ArchiveKey:            h.archiveKey,
		Audit: func(ctx context.Context, action, objectType, object, result, detail string) {
			h.RecordAudit(ctx, AuditEvent{Action: action, ObjectType: objectType, Object: object, Result: result, Detail: detail})
		},
		Logger: h.logger,
	})
}

// isExternalOnlySource 报告 rel 是否只存在于外部卷（服务端归档不支持 ⇒ 显式报错）。
func (h *Handlers) isExternalOnlySource(owner, rel string) bool {
	src, found := h.resolveOwnerSource(context.Background(), owner, rel, "")
	return found && src != nil && src.Local == nil
}

// archiveKey 返回归档加密密钥（archive.key_file 配置：base64 32B 或 raw 32B）。
// 未配置 / 读取失败 → nil（加密归档请求将报错 fail-closed）。
func (h *Handlers) archiveKey() []byte {
	cfg := h.cfgPtr.Load()
	if cfg == nil || cfg.Archive.KeyFile == "" {
		return nil
	}
	b, err := os.ReadFile(cfg.Archive.KeyFile)
	if err != nil {
		return nil
	}
	key := bytes.TrimSpace(b)
	if dec, derr := base64.StdEncoding.DecodeString(string(key)); derr == nil && len(dec) == 32 {
		return dec
	}
	if len(key) == 32 {
		return key
	}
	return nil
}
