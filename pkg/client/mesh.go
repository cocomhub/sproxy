// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"fmt"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/meshapi"
)

type MeshStatus = meshapi.MeshStatus

type MeshFaceStatus = meshapi.MeshFaceStatus

type MeshNodeStatus = meshapi.MeshNodeStatus

// MeshStatus 查询服务端跨节点面/角色状态（`GET /api/mesh/status`）。
//
// 全关时服务端返回 `{}` ⇒ 本方法返回**空结构且不报错**（与「未启用」这一正常状态一致）；
// 非 200 才报错。
func (c *FileClient) MeshStatus(ctx context.Context) (*MeshStatus, error) {
	var st MeshStatus
	if err := c.doJSON(ctx, http.MethodGet, "/api/mesh/status", nil, &st); err != nil {
		return nil, fmt.Errorf("获取跨节点状态失败: %w", err)
	}
	return &st, nil
}

type MeshACLEntry = meshapi.MeshACLEntry

type MeshACL = meshapi.MeshACL

// MeshACL 查询服务端返回的、**调用者自己 owner** 的跨节点授权（`GET /api/mesh/acl`）。
//
// 可见性由服务端按已认证 actor 判定（口径：仅 owner 自身），客户端**无法**要求别人的授权 ——
// 故意不提供 owner 参数。无授权时返回空列表且不报错（正常态）。
func (c *FileClient) MeshACL(ctx context.Context) (*MeshACL, error) {
	var acl MeshACL
	if err := c.doJSON(ctx, http.MethodGet, "/api/mesh/acl", nil, &acl); err != nil {
		return nil, fmt.Errorf("获取跨节点授权失败: %w", err)
	}
	return &acl, nil
}
