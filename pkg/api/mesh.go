// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

// MeshStatus 是 `GET /api/mesh/status` 的响应：跨节点面 + 本机角色状态。
//
// 全关时服务端返回 `{}` ⇒ 消费方得到**空结构且不报错**（「未启用」是正常态）。
type MeshStatus struct {
	RemoteRead       *MeshFaceStatus `json:"remote_read,omitempty"`
	RemoteWrite      *MeshFaceStatus `json:"remote_write,omitempty"`
	Node             *MeshNodeStatus `json:"node,omitempty"`
	HubURL           string          `json:"hub_url,omitempty"`
	SignalingEnabled bool            `json:"signaling_enabled"`
}

// MeshFaceStatus 是单个跨节点面（只读/写）的状态。
type MeshFaceStatus struct {
	Enabled bool `json:"enabled"`
	// Addr 是**实际**监听地址（配置写 `:0` 时只有 listener 知道真实端口）。
	Addr string `json:"addr,omitempty"`
	// Pinned 是 pin 的节点指纹数（读面 = 全部 mesh_readers；写面 = 仅 scope 授予写）。
	Pinned int `json:"pinned"`
}

// MeshNodeStatus 是本机 mesh node 角色状态。
type MeshNodeStatus struct {
	// Running 表示角色是否**真的**在运行（配置启用但启动失败时为 false）。
	Running bool   `json:"running"`
	NodeID  string `json:"node_id,omitempty"`
	HubURL  string `json:"hub_url,omitempty"`
	WebRTC  bool   `json:"webrtc"`
	// Services 是宣告的服务名（地址在各面里显示）。
	Services []string `json:"services,omitempty"`
}

// MeshACLEntry 是单条跨节点授权（服务端 `mesh_readers` 中属于某 owner 的条目）。
type MeshACLEntry struct {
	// Volume 是卷名（授权是「卷 + owner」二维的）。
	Volume string `json:"volume"`
	// Node 是被授权节点名（人类可读标识）。
	Node string `json:"node"`
	// Fingerprint 是被授权节点的 Ed25519 指纹（规范形 `sha256:<64 hex>`）。
	Fingerprint string `json:"fingerprint"`
	// Scope 是授权范围：read | write | rw（缺省 read）。
	Scope string `json:"scope"`
}

// MeshACL 是 `GET /api/mesh/acl` 的响应：**仅本人 owner** 的跨节点授权列表。
type MeshACL struct {
	Owner   string         `json:"owner"`
	Entries []MeshACLEntry `json:"entries"`
}
