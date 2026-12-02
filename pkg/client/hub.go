// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// HubNodeInfo 表示 Hub 中继节点信息。
type HubNodeInfo struct {
	ID        string    `json:"id"`
	Addr      string    `json:"addr,omitempty"`
	Connected time.Time `json:"connected"`
	// VirtualIP 是节点虚拟 IP（hub 权威分配；DHT/联邦候选节点无虚拟 IP，省略）。
	// 供 mesh connect <vip>:<port> 与 mesh node 构建 vipTable。
	VirtualIP string `json:"virtual_ip,omitempty"`
	// Capabilities 是节点声明的能力标志（如 "outbound-dial"：可作中转出口）。
	// via-node 多跳据此发现候选中间节点（fail-closed：无此标记不选）。
	Capabilities []string `json:"capabilities,omitempty"`
}

// HubStats 表示 Hub 中继统计信息。
type HubStats struct {
	NodesConnected int `json:"nodes_connected"`
}

// UpdateStorageConfig 更新服务端存储配置（运行时调整存储上限）。
//
// 调用 `PUT /api/config`（请求体 `{"max_storage_bytes": N}`）——该端点自 2026-10 起
// 支持运行时调整存储上限。
//
// 历史（2026-12 接线审计）：本方法曾调用 `PUT /api/storage/config`，而该端点**已被删除**
// （见 internal/archcheck/docs_rules_test.go 的「已删除端点 → 替代」登记）；旧注释还写着
// 「不是等待接线的遗留死代码」——那是错误的自证。修复前该方法**恒 404**。
// sclient 目前未提供对应子命令，仅 SDK 消费者可调用。
func (c *FileClient) UpdateStorageConfig(ctx context.Context, maxStorageBytes int64) error {
	if maxStorageBytes < 0 {
		return fmt.Errorf("max_storage_bytes must be non-negative")
	}
	body := map[string]any{"max_storage_bytes": maxStorageBytes}
	var result doJSONResp
	if err := c.doJSON(ctx, http.MethodPut, "/api/config", body, &result); err != nil {
		return fmt.Errorf("更新存储配置失败: %w", err)
	}
	if !result.Success {
		return fmt.Errorf("更新存储配置失败: 服务端返回 success=false")
	}
	return nil
}

// ListHubNodes 列出 Hub 中继节点列表。
// 由 sclient 的 mesh connect（虚拟 IP 寻址）与 relay status 消费。
func (c *FileClient) ListHubNodes(ctx context.Context) ([]HubNodeInfo, error) {
	var nodes []HubNodeInfo
	if err := c.doJSON(ctx, http.MethodGet, "/api/hub/nodes", nil, &nodes); err != nil {
		return nil, fmt.Errorf("获取 Hub 节点列表失败: %w", err)
	}
	return nodes, nil
}

// RemoveHubNode 移除指定 Hub 中继节点。
// 幂等操作：节点不存在时也返回成功；不存在时以 ErrNotFound 上报，供 CLI 映射用户文案。
func (c *FileClient) RemoveHubNode(ctx context.Context, nodeID string) error {
	if nodeID == "" {
		return fmt.Errorf("nodeID 不能为空")
	}
	return c.doJSON(ctx, http.MethodDelete, "/api/hub/nodes/"+url.PathEscape(nodeID), nil, nil)
}

// GetHubStats 获取 Hub 中继统计信息。
// 由 sclient relay stats 消费。
func (c *FileClient) GetHubStats(ctx context.Context) (*HubStats, error) {
	var stats HubStats
	if err := c.doJSON(ctx, http.MethodGet, "/api/hub/stats", nil, &stats); err != nil {
		return nil, fmt.Errorf("获取 Hub 统计信息失败: %w", err)
	}
	return &stats, nil
}
