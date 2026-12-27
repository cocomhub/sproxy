// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"fmt"
	"net/url"
	"time"
)

// ShareOption 配置分享链接行为。
type ShareOption func(*shareOptions)

type shareOptions struct {
	ttl          time.Duration
	maxDownloads int
	oneTime      bool
	// volume 是分享源所在卷（空 = 服务端自动定位：本地卷优先，未命中再扫外部卷）。
	// **外部卷/加密卷**（如 secretdata vault）建议显式指定——多卷同名 rel 时缺省会取首个命中。
	volume string
}

func WithShareTTL(d time.Duration) ShareOption {
	return func(o *shareOptions) {
		if d > 0 {
			o.ttl = d
		}
	}
}

func WithShareMaxDownloads(n int) ShareOption {
	return func(o *shareOptions) {
		if n > 0 {
			o.maxDownloads = n
		}
	}
}

func WithShareOneTime() ShareOption {
	return func(o *shareOptions) {
		o.oneTime = true
	}
}

// WithShareVolume 指定分享源所在卷（卷 URI `<卷名>:/<路径>` 或 `cd <卷名>:/` 的当前卷）。
// 空字符串 = 不发送该字段（服务端自动定位，行为与旧版一致）。
func WithShareVolume(volume string) ShareOption {
	return func(o *shareOptions) {
		o.volume = volume
	}
}

// ShareLink 表示服务端返回的分享链接信息。
type ShareLink struct {
	Token        string `json:"token"`         // 分享链接的唯一标识符
	Filename     string `json:"filename"`      // 被分享的文件名
	CreatedAt    string `json:"created_at"`    // 创建时间（RFC3339 格式）
	ExpiresAt    string `json:"expires_at"`    // 过期时间（RFC3339 格式）
	MaxDownloads int    `json:"max_downloads"` // 最大下载次数（0=不限）
	Downloads    int    `json:"downloads"`     // 已下载次数
	OneTime      bool   `json:"one_time"`      // 是否一次性链接
	Expired      bool   `json:"expired"`       // 是否已过期
	// Volume 是分享源所在卷（服务端新增字段；空 = 旧服务端/无卷语义）。
	Volume string `json:"volume,omitempty"`
}

// CreatedAtTime 返回 CreatedAt 的 time.Time 表示。
func (s *ShareLink) CreatedAtTime() (time.Time, error) {
	if s == nil {
		return time.Time{}, fmt.Errorf("ShareLink is nil")
	}
	return time.Parse(time.RFC3339, s.CreatedAt)
}

// ExpiresAtTime 返回 ExpiresAt 的 time.Time 表示。
func (s *ShareLink) ExpiresAtTime() (time.Time, error) {
	if s == nil {
		return time.Time{}, fmt.Errorf("ShareLink is nil")
	}
	return time.Parse(time.RFC3339, s.ExpiresAt)
}

// CreateShare 创建文件分享链接，支持 Option 模式配置参数。
// TTL 参数通过 WithShareTTL 设置，以秒数格式（%ds）发送至服务端。
func (c *FileClient) CreateShare(ctx context.Context, filename string, opts ...ShareOption) (*ShareLink, error) {
	if filename == "" {
		return nil, fmt.Errorf("filename 不能为空")
	}
	cfg := &shareOptions{
		ttl: 24 * time.Hour, // 默认 24 小时
	}
	for _, o := range opts {
		o(cfg)
	}
	reqBody := map[string]any{
		"filename":      filename,
		"ttl":           fmt.Sprintf("%ds", int64(cfg.ttl.Seconds())),
		"max_downloads": cfg.maxDownloads,
		"one_time":      cfg.oneTime,
	}
	// 卷可选透传（外部卷/加密卷分享必须能指定卷；缺省不发送 ⇒ 服务端自动定位）。
	if cfg.volume != "" {
		reqBody["volume"] = cfg.volume
	}

	var link ShareLink
	if err := c.doJSON(ctx, "POST", "/api/shares", reqBody, &link); err != nil {
		return nil, fmt.Errorf("创建分享链接失败: %w", err)
	}
	return &link, nil
}

// shareListPageLimit 是翻页请求的页大小（= 服务端上限 1000，减少往返）。
const shareListPageLimit = 1000

// shareListMaxPages 是翻页防御上限（防服务端异常重复返回 truncated=true 造成死循环）。
const shareListMaxPages = 100

// ListShares 列出当前所有活跃的分享链接。
//
// `/api/shares` 默认只回一页（`truncated=true` 表示还有更早条目）；旧实现忽略
// `truncated` ⇒ 分享数超过默认页（200）时 `sclient share list` 静默漏列。这里首请求
// 保持无参（兼容旧服务端/mock），截断时按 `offset` 继续翻页直至取全。
func (c *FileClient) ListShares(ctx context.Context) ([]ShareLink, error) {
	var all []ShareLink
	offset := 0
	for page := range shareListMaxPages {
		apiPath := "/api/shares"
		if page > 0 {
			apiPath = fmt.Sprintf("/api/shares?limit=%d&offset=%d", shareListPageLimit, offset)
		}
		var result struct {
			Shares    []ShareLink `json:"shares"`
			Truncated bool        `json:"truncated"`
		}
		if err := c.doJSON(ctx, "GET", apiPath, nil, &result); err != nil {
			return nil, fmt.Errorf("获取分享列表失败: %w", err)
		}
		if page == 0 && !result.Truncated {
			return result.Shares, nil
		}
		all = append(all, result.Shares...)
		if !result.Truncated || len(result.Shares) == 0 {
			return all, nil
		}
		offset += len(result.Shares)
	}
	return all, nil
}

// RevokeShare 撤销指定 token 的分享链接。
func (c *FileClient) RevokeShare(ctx context.Context, token string) error {
	if token == "" {
		return fmt.Errorf("token 不能为空")
	}
	apiPath := "/api/shares/" + url.PathEscape(token)
	var result doJSONResp
	if err := c.doJSON(ctx, "DELETE", apiPath, nil, &result); err != nil {
		return fmt.Errorf("撤销分享链接失败: %w", err)
	}
	return nil
}
