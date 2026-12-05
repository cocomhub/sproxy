// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// trash_wiring.go 是回收站用户面在**装配根**的接线。
// 实现已下放到 `pkg/server/trash`（P2 收尾）；本文件只做「把 Handlers 的取值折叠成 Deps」。

import (
	"github.com/cocomhub/sproxy/pkg/server/trash"
)

// ensureTrashService 惰性构造回收站服务（路由注册期调用）。
//
// 依赖全部用**闭包**取值：`trash` 包的 Deps 是函数类型 ⇒ 装配后再注入也能生效
// （fileService 等可能在 RegisterRoutes 之后才就绪）。
func (h *Handlers) ensureTrashService() *trash.Service {
	if h.trashSvc == nil {
		h.trashSvc = trash.New(trash.Deps{
			Files:  h.fileService,
			Logger: h.logger,
			Owner:  ownerFromRequest,
		})
	}
	return h.trashSvc
}
