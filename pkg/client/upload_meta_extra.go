// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

// upload_meta_extra.go 客户端侧上传元数据（方案①）：
//   - UploadOption.WithMetaExtra(map) → 上传头 X-File-Meta-Extra（base64(JSON)）
//   - UpdateFileMeta(ctx, filename, extra) → PUT /api/files/meta（方案②）
//
// 字段白名单/校验在服务端 pkg/files/meta（metaextra 已并入）；客户端只编码传输（不重复校验）。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	neturl "net/url"
	"strings"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// uploadOptions 是上传的可选项集合。
type uploadOptions struct {
	MetaExtra map[string]any
	// MTime 覆盖上传记录的文件 mtime（UnixNano；0 = 用本地文件自身 mtime）。
	//
	// 为什么需要（2026-12-11 真机）：客户端 E2EE 加密后上传的是**临时密文文件**，
	// 其 mtime 是加密时刻 ⇒ 服务端 meta 记录错误时间（用户下载后时间戳变成"刚刚"）。
	MTime int64
}

// UploadOption 是上传选项（函数式）。
type UploadOption func(*uploadOptions)

// WithMetaExtra 指定随上传写入 .meta sidecar 的自定义元数据（A/B/C 档，服务端校验）。
func WithMetaExtra(extra map[string]any) UploadOption {
	return func(o *uploadOptions) { o.MetaExtra = extra }
}

// WithFileMTime 覆盖上传记录的文件 mtime（UnixNano；<=0 表示沿用本地文件自身 mtime）。
func WithFileMTime(unixNano int64) UploadOption {
	return func(o *uploadOptions) { o.MTime = unixNano }
}

// headerFileMetaExtra 与 pkg/files 一致的头名。
const headerFileMetaExtra = "X-File-Meta-Extra"

// encodeMetaExtraHeader 序列化 extra → base64(JSON)（HTTP 头仅可见 ASCII）。
// 空/无字段 → 空串（不设头）。
func encodeMetaExtraHeader(extra map[string]any) (string, error) {
	extra = meta.TrimExtra(extra)
	if len(extra) == 0 {
		return "", nil
	}
	b, err := json.Marshal(extra)
	if err != nil {
		return "", fmt.Errorf("meta-extra 序列化失败: %w", err)
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

// EncodeMetaExtraHeader 导出上传头编码（直传 complete 等复用同一编码）。
func EncodeMetaExtraHeader(extra map[string]any) (string, error) { return encodeMetaExtraHeader(extra) }

// MetaUpdateMode 是 meta extra 更新模式（用户裁定 2026-10-26：默认**新增而非覆盖**）。
type MetaUpdateMode string

const (
	// MetaUpdateMerge 合并（同名键更新，其余保留）——**默认**。
	MetaUpdateMerge MetaUpdateMode = "merge"
	// MetaUpdateReplace 整表替换（丢弃旧键）——显式覆盖。
	MetaUpdateReplace MetaUpdateMode = "replace"
	// MetaUpdateDelete 删除指定键（extra 的 key 集合，value 忽略）。
	MetaUpdateDelete MetaUpdateMode = "delete"
)

// MetaUpdateOptions 是 UpdateFileMetaWithMode 的可选项。
type MetaUpdateOptions struct {
	// Mode 是更新模式（空 = MetaUpdateMerge）。
	Mode MetaUpdateMode
}

// UpdateFileMeta 补录已上传文件的元数据（**默认合并**：新增而非覆盖）。
// extra 字段须过白名单（服务端校验；本地 fail-fast 校验同样执行，减少无效请求）。
func (c *FileClient) UpdateFileMeta(ctx context.Context, filename string, extra map[string]any) error {
	return c.UpdateFileMetaWithMode(ctx, filename, extra, MetaUpdateOptions{})
}

// UpdateFileMetaWithMode 按指定模式补录（merge 默认 / replace 整表替换 / delete 删键）。
func (c *FileClient) UpdateFileMetaWithMode(ctx context.Context, filename string, extra map[string]any, opts MetaUpdateOptions) error {
	extra = meta.TrimExtra(extra)
	mode := opts.Mode
	if mode == "" {
		mode = MetaUpdateMerge
	}
	// delete 模式只取 key 集合（value 忽略）；merge/replace 走完整白名单校验。
	if mode != MetaUpdateDelete {
		if err := meta.ValidateExtra(extra); err != nil {
			return err
		}
	}
	if len(extra) == 0 {
		return fmt.Errorf("extra 不能为空")
	}
	payload := fmt.Sprintf(`{"extra":%s,"mode":%q}`, mustJSON(extra), string(mode))
	hdr := make(http.Header)
	hdr.Set("Content-Type", "application/json")
	q := neturl.Values{"filename": {filename}}
	c.appendVolumeQuery(q)
	resp, err := c.doRequest(ctx, http.MethodPut, "/api/files/meta?"+q.Encode(), strings.NewReader(payload), hdr)
	if err != nil {
		return fmt.Errorf("更新 meta 失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("更新 meta 失败 (HTTP %d)", resp.StatusCode)
	}
	return nil
}

// FileMetaInfo 是 `GET /api/files/meta` 的响应（与 `pkg/files.MetaInfo` 同形）。
//
// 暂不收敛：`pkg/files` 依赖较重（26 个仓内包），SDK 直接 alias 会把整条领域链拖进来；
// 若要收敛，应先把 MetaInfo 下沉到零依赖的 `pkg/files/meta`（后续单独 PR）。
type FileMetaInfo struct {
	Extra       map[string]any `json:"extra,omitempty"`
	MTime       string         `json:"mtime,omitempty"`
	CTime       string         `json:"ctime,omitempty"`
	Tags        []string       `json:"tags,omitempty"`
	TotalSHA256 string         `json:"total_sha256,omitempty"`
	Size        int64          `json:"size,omitempty"`
}

// GetFileMetaInfo 读取 meta extra 及原始文件时间（mtime/ctime；外部卷可能为空）。
func (c *FileClient) GetFileMetaInfo(ctx context.Context, filename string) (FileMetaInfo, error) {
	q := neturl.Values{"filename": {filename}}
	c.appendVolumeQuery(q)
	resp, err := c.doRequest(ctx, http.MethodGet, "/api/files/meta?"+q.Encode(), nil, nil)
	if err != nil {
		return FileMetaInfo{}, fmt.Errorf("读取 meta 失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return FileMetaInfo{}, fmt.Errorf("%w: %s", ErrNotFound, filename)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return FileMetaInfo{}, fmt.Errorf("读取 meta 失败 (HTTP %d)", resp.StatusCode)
	}
	var out struct {
		Extra       map[string]any `json:"extra"`
		MTime       string         `json:"mtime"`
		CTime       string         `json:"ctime"`
		Tags        []string       `json:"tags"`
		TotalSHA256 string         `json:"total_sha256"`
		Size        int64          `json:"size"`
	}
	if derr := json.NewDecoder(resp.Body).Decode(&out); derr != nil {
		return FileMetaInfo{}, fmt.Errorf("解析 meta 响应失败: %w", derr)
	}
	if out.Extra == nil {
		out.Extra = map[string]any{}
	}
	return FileMetaInfo{Extra: out.Extra, MTime: out.MTime, CTime: out.CTime,
		Tags: out.Tags, TotalSHA256: out.TotalSHA256, Size: out.Size}, nil
}

func (c *FileClient) GetFileMeta(ctx context.Context, filename string) (map[string]any, error) {
	q := neturl.Values{"filename": {filename}}
	c.appendVolumeQuery(q)
	resp, err := c.doRequest(ctx, http.MethodGet, "/api/files/meta?"+q.Encode(), nil, nil)
	if err != nil {
		return nil, fmt.Errorf("读取 meta 失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, filename)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("读取 meta 失败 (HTTP %d)", resp.StatusCode)
	}
	var out struct {
		Extra map[string]any `json:"extra"`
	}
	if derr := json.NewDecoder(resp.Body).Decode(&out); derr != nil {
		return nil, fmt.Errorf("解析 meta 响应失败: %w", derr)
	}
	if out.Extra == nil {
		return map[string]any{}, nil
	}
	return out.Extra, nil
}

// mustJSON 把对象序列化为 JSON（已过 Validate，序列化必成功）。
func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
