// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"github.com/cocomhub/sproxy/pkg/server/filesphys"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// physBoundFor 是装配层统一入口（预占用上界；无能力 ⇒ 原样返回 logical）。
func (h *Handlers) physBoundFor(owner, volName string, logical int64) int64 {
	if logical <= 0 {
		return logical
	}
	if b := (filesphys.Footprinter{Set: func() *registry.Set { return h.volSet }}).PhysBound(owner, volName, logical); b > logical {
		return b
	}
	return logical
}
