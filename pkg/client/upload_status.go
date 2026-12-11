// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"

	"github.com/cocomhub/sproxy/pkg/chunkapi"
)

type UploadStatus = chunkapi.ChunkStatusResponse

// UploadStatus 查询分块上传会话状态（GET /upload/status）。
//
// uploadID 与 filename 任一可为空（走 query，语义与服务端一致）。会话不存在时
// 服务端返回 HTTP 404 ⇒ 返回包装了 ErrNotFound 的错误，**不**静默返回零值成功。
// 响应体读取沿用客户端 1MiB 上限口径（与 chunked 上传路径一致），防超大响应。
func (c *FileClient) UploadStatus(ctx context.Context, uploadID, filename string) (*UploadStatus, error) {
	urlPath := fmt.Sprintf("/upload/status?upload_id=%s&filename=%s",
		url.QueryEscape(uploadID), url.QueryEscape(filename))
	resp, err := c.doRequest(ctx, "GET", urlPath, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("查询上传状态失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, doJSONStatusError(resp)
	}

	var st UploadStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st); err != nil {
		return nil, fmt.Errorf("解析上传状态响应失败: %w", err)
	}
	return &st, nil
}
