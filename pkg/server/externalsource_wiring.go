// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// externalsource_wiring.go 是外部卷下载解析器在**装配根**的接线。

import (
	"github.com/cocomhub/sproxy/pkg/server/externalsource"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// ensureExternalSourceService 惰性构造外部卷下载解析器。
//
// 必须 `sync.Once`：该入口被**并发请求**（stat/download 热路径）调用，裸 nil 判断 +
// 赋值是数据竞争（windows `-race` 实测：多个用例同时报 DATA RACE）。
func (h *Handlers) ensureExternalSourceService() *externalsource.Service {
	h.externalSrcOnce.Do(func() {
		h.externalSrcSvc = externalsource.New(externalsource.Deps{
			VolSet:            func() *registry.Set { return h.volSet },
			TrustedWrap:       h.trustedWrapOpts,
			VerifySkipped:     h.verifySkipped,
			ExternalVolumeKey: externalVolumeKey,
			IsPrivateVolume:   volumePrivate,
			// 通用 URL 解析入口（/api/resolve）：装配层提供解析注册表，域不持装配态。
			URLResolver: func() externalsource.URLResolver {
				if h.urlResolver == nil {
					return nil
				}
				return h.urlResolver
			},
			Logger: h.logger,
		})
	})
	return h.externalSrcSvc
}
