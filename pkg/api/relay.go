// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

// RelayStreamRequest 是向 hub 发起任意 TCP 流中继的请求体（`POST /api/relay/stream`）。
//
// 服务端（`pkg/server/relaystream`）解析、SDK（`pkg/client`）构造 —— 单一定义在此。
//
// E2E / Path 透传端到端加密标记（hub-relay-e2e 设计）：
//   - `E2E=true` 时 hub 写 e2e dial 帧（`{dial, e2e:true}`），叶子据此走解密（T）/透传（X）分支；
//   - `Path` 非空（如 `"via-relay"`）时帧带 path，叶子识别自己是中间节点；
//   - 两者均为默认值（false / 空）时写普通帧（零回归）。
type RelayStreamRequest struct {
	Target string `json:"target"`
	Type   string `json:"type"` // 固定 "tcp"
	Addr   string `json:"addr"` // 目标叶子要出站连接的 TCP 地址
	E2E    bool   `json:"e2e,omitempty"`
	Path   string `json:"path,omitempty"`
}
