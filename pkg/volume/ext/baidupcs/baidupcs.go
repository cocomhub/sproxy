// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package baidupcs 是百度网盘（BaiduPCS）存储后端的薄适配层。
//
// 方案（R2）：本包是**独立 Go module**（见本目录 go.mod），只含自有代码——
// Adapter 双路径（二进制优先 + 库兜底）、Storage 接口、plugin 注册。
// 核心库直接引用外部 fork github.com/cocomhub/BaiduPCS-Go（经 replace 接入，
// module 声明保持 qjfoidnh/BaiduPCS-Go），不复制开源实现进本仓库，避免受
// sproxy addlicense/lint 等强校验污染。
//
// 执行策略（cocom 验证模式）：默认调 BaiduPCS-Go 二进制（命令语义稳定、子进程
// 隔离、完整传输器内置、可独立升级），二进制缺失/失败/超时时回退 fork 库实现。
package baidupcs

import (
	"fmt"
	"path"
	"slices"
	"strings"

	bdlib "github.com/qjfoidnh/BaiduPCS-Go/baidupcs"
	"github.com/qjfoidnh/BaiduPCS-Go/requester"
)

// defaultAppID 是 BaiduPCS 默认应用 ID（与上游一致）。
const defaultAppID = 266719

// Client 是百度网盘 API 客户端的薄封装（持有 fork 的 BaiduPCS）。
type Client struct {
	pcs *bdlib.BaiduPCS
}

// NewClient 用 BDUSS（+ 可选 SToken）构造百度网盘客户端。
// BDUSS 为空返回错误；SToken 非空时设置。
func NewClient(bduss, stoken string) (*Client, error) {
	if strings.TrimSpace(bduss) == "" {
		return nil, fmt.Errorf("baidupcs: bduss is required")
	}
	pcs := bdlib.NewPCS(defaultAppID, bduss)
	if stoken != "" {
		pcs.SetStoken(stoken)
	}
	pcs.SetHTTPS(true)
	pcs.GetClient().SetUserAgent(requester.UserAgent)
	return &Client{pcs: pcs}, nil
}

// PCS 返回底层 BaiduPCS 实例（供 Adapter 使用）。
func (c *Client) PCS() *bdlib.BaiduPCS { return c.pcs }

// sanitizeRemotePath 把用户路径归一为网盘绝对路径：
//   - 补前导斜杠（a/b → /a/b）
//   - 去尾斜杠（/a/b/ → /a/b；根 → /）
//   - 拒绝 .. 路径穿越
//   - 拒绝 CLI glob 元字符（`*`/`?`）
//
// ## 校验必须**先于**归一（2026-12-03 实测缺陷）
//
// 原实现先 `path.Clean` 再判 `..`，且中间有一个 `clean == "/"` 的**提前返回**：
// `sanitizeRemotePath("..")` ⇒ `path.Clean("/..") == "/"` ⇒ **提前返回 "/"**，
// `..` 检查被完全跳过。
//
// 后果不只是"路径不对"：`Storage.remotePath("..")` 会返回**配置的 root 本身**，
// 于是 `Delete("..")` 的目标变成「整个网盘前缀目录」——在本仓这是唯一会直接改写用户网盘的
// 后端，删掉根目录属不可撤销的数据事故。
//
// 修法：把两条拒绝检查移到最前面（**先拒绝，再归一**）。fail-closed 顺序是安全不变量，
// 任何"先归一后校验"的写法都会留下同类绕过。
func sanitizeRemotePath(p string) (string, error) {
	if slices.Contains(strings.Split(p, "/"), "..") {
		return "", fmt.Errorf("baidupcs: invalid path %q: .. not allowed", p)
	}
	// 拒绝 CLI glob 元字符 `*`/`?`：BaiduPCS-Go 的 matchPathByShellPattern 会把它们
	// 展开为 glob，可能把别的对象当成目标（元信息/内容错位；EXT-3）。`[` 由 CLI
	// escaper 转义（合法文件名常用），不拒。fail-closed（拒绝优于错误寻址）。
	if strings.ContainsAny(p, "*?") {
		return "", fmt.Errorf("baidupcs: path %q 含 CLI glob 元字符（*?），拒绝以避免被展开寻址错对象", p)
	}
	if p == "" || p == "/" {
		return "/", nil
	}
	clean := path.Clean("/" + p)
	if clean == "/" {
		return "/", nil
	}
	return clean, nil
}
