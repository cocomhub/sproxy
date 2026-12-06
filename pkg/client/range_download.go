// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// DownloadRange 读取 filename 的 [offset, offset+length) 字节并写入 w。
//
// 走服务端 `GET /download/chunk`（与分块下载同一端点/鉴权），用于**精准区间读**：
// 校验某一块、定位缺失分块、诊断后端 range 行为，而不必下载整个文件。
// 非 200 时返回带服务端响应体（≤8 KiB）的错误；短读（服务器提前 EOF）也报错，绝不静默截断。
func (c *FileClient) DownloadRange(ctx context.Context, filename string, offset, length int64, w io.Writer) error {
	if filename == "" {
		return fmt.Errorf("download range: filename 不能为空")
	}
	if offset < 0 || length <= 0 {
		return fmt.Errorf("download range: 非法区间 offset=%d length=%d", offset, length)
	}
	if w == nil {
		return fmt.Errorf("download range: 输出 writer 不能为空")
	}
	path := fmt.Sprintf("/download/chunk?filename=%s&offset=%d&length=%d%s",
		url.QueryEscape(filename), offset, length, c.volumeQueryPart())
	resp, err := c.doRequest(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return fmt.Errorf("download range: 请求失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		return fmt.Errorf("download range: HTTP %d: %s", resp.StatusCode, string(body))
	}
	n, cpErr := io.Copy(w, resp.Body)
	if cpErr != nil {
		return fmt.Errorf("download range: 写入失败: %w", cpErr)
	}
	if n != length {
		return fmt.Errorf("download range: 短读 %d/%d 字节（区间被截断）", n, length)
	}
	return nil
}
