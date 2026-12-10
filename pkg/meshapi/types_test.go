// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package meshapi_test

import (
	"encoding/json"
	"testing"

	"github.com/cocomhub/sproxy/pkg/meshapi"
)

// TestWireShape 钉住线上契约的 **json 键名与零值行为**（这是 SDK 与服务端共用的唯一
// 事实源，改动必须显式面对这里）：
//   - 全关 ⇒ `{}`（所有字段 omitempty 或 false）；
//   - 面状态用 `enabled/addr/pinned`，节点用 `running/node_id/hub_url/webrtc/services`；
//   - ACL 用 `owner/entries[{volume,node,fingerprint,scope}]`。
func TestWireShape(t *testing.T) {
	t.Parallel()

	// 注意：`signaling_enabled` **没有** omitempty ⇒ 全关时线上是 `{"signaling_enabled":false}`
	// （SDK 注释里写的「返回 {}」是服务端**合并**视角，不是单类型序列化结果；这里钉的是
	// 单类型的线形状，别让注释与代码再次分叉）。
	if b, err := json.Marshal(meshapi.MeshStatus{}); err != nil || string(b) != `{"signaling_enabled":false}` {
		t.Fatalf("空 MeshStatus = %s (err=%v)，want {\"signaling_enabled\":false}", b, err)
	}

	full := meshapi.MeshStatus{
		RemoteRead:       &meshapi.MeshFaceStatus{Enabled: true, Addr: "127.0.0.1:1", Pinned: 2},
		RemoteWrite:      &meshapi.MeshFaceStatus{Enabled: false},
		Node:             &meshapi.MeshNodeStatus{Running: true, NodeID: "n1", WebRTC: true, Services: []string{"s"}},
		HubURL:           "ws://hub",
		SignalingEnabled: true,
	}
	b, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"remote_read":{"enabled":true,"addr":"127.0.0.1:1","pinned":2},` +
		`"remote_write":{"enabled":false,"pinned":0},` +
		`"node":{"running":true,"node_id":"n1","webrtc":true,"services":["s"]},` +
		`"hub_url":"ws://hub","signaling_enabled":true}`
	if string(b) != want {
		t.Fatalf("MeshStatus 线上形状漂移：\n got=%s\nwant=%s", b, want)
	}

	acl, err := json.Marshal(meshapi.MeshACL{Owner: "o", Entries: []meshapi.MeshACLEntry{
		{Volume: "v", Node: "n", Fingerprint: "sha256:aa", Scope: "rw"},
	}})
	if err != nil {
		t.Fatalf("marshal acl: %v", err)
	}
	const wantACL = `{"owner":"o","entries":[{"volume":"v","node":"n","fingerprint":"sha256:aa","scope":"rw"}]}`
	if string(acl) != wantACL {
		t.Fatalf("MeshACL 线上形状漂移：\n got=%s\nwant=%s", acl, wantACL)
	}
}
