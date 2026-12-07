// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package signaling

import (
	"context"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/server/relaystream"
	"github.com/cocomhub/sproxy/pkg/tunnel/hub"
)

// errMsgHubNotEnabled 是「hub 未启用」的统一文案（与装配层同值）。
const errMsgHubNotEnabled = "hub 未启用"

// sendJSON 写出 JSON 响应（唯一实现 internal/httpjson；参数顺序 body→code）。
func sendJSON(w http.ResponseWriter, body any, code int) {
	httpjson.Send(w, code, body)
}

// sendJSONResponse 是本域历史名（等价 sendJSON）。
func sendJSONResponse(w http.ResponseWriter, body any, code int) {
	sendJSON(w, body, code)
}

// meshFromRequest 取请求 ctx 中的 mesh（信令身份绑定校验用）。
func meshFromRequest(r *http.Request) string {
	return relaystream.MeshFrom(r.Context())
}

// msgBadRequest 是请求体校验失败的统一文案（与装配层同值）。
const msgBadRequest = "请求体校验失败"

// response 是本域的最小回包形状（与装配层 UploadResponse 的协议字段一致）。
type response struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

// withMeshForTest 把 mesh 写入 ctx（**仅供本包测试**：生产由装配层 authMiddleware 注入）。
func withMeshForTest(ctx context.Context, mesh string) context.Context {
	return relaystream.WithMesh(ctx, mesh)
}

// Queue 返回底层信令队列（启动恢复与快照持久化用；生命周期仍由 broker 持有）。
func (b *SignalBroker) Queue() *hub.SignalQueue { return b.queue }
