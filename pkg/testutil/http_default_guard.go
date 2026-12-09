// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"io"
	"net/http"
)

// http_do_isolated.go 提供**测试专用的 HTTP 便捷函数**：每个调用使用**独立连接池**。
//
// 为什么必须（AGENTS 硬规则 17）：测试里用 `http.Get` / `http.Post` 会走
// `http.DefaultClient`（共享 `DefaultTransport`），并行用例的 `httptest.Server.Close()`
// 会打断**其它**用例在途的 idle 连接，表现为
//
//	transport connection broken: http: CloseIdleConnections called
//
// 本仓已在 `pkg/client`、`pkg/testutil/syncmock`、`cmd/sclient` 多次实证。
//
// 用法：把 `http.Get(u)` 换成 `testutil.HTTPGet(u)`（签名与语义完全一致，只是不复用全局池）。
// 返回的 `*http.Response` 由调用方照旧 `Close()`；本函数在返回前只关闭**空闲**连接，
// 不会影响本次响应的连接（它此刻正忙）。

// HTTPGet 等价 `http.Get`，但使用独立连接池。
func HTTPGet(url string) (*http.Response, error) {
	return doIsolated(func(c *http.Client) (*http.Response, error) { return c.Get(url) })
}

// HTTPPost 等价 `http.Post`，但使用独立连接池。
func HTTPPost(url, contentType string, body io.Reader) (*http.Response, error) {
	return doIsolated(func(c *http.Client) (*http.Response, error) {
		return c.Post(url, contentType, body)
	})
}

// HTTPPostForm 等价 `http.PostForm`，但使用独立连接池。
func HTTPPostForm(url string, data map[string][]string) (*http.Response, error) {
	return doIsolated(func(c *http.Client) (*http.Response, error) { return c.PostForm(url, data) })
}

// HTTPHead 等价 `http.Head`，但使用独立连接池。
func HTTPHead(url string) (*http.Response, error) {
	return doIsolated(func(c *http.Client) (*http.Response, error) { return c.Head(url) })
}

// doIsolated 执行一次请求后释放空闲连接（响应体仍由调用方持有并负责 Close）。
func doIsolated(fn func(*http.Client) (*http.Response, error)) (*http.Response, error) {
	c := IsolatedClientAt()
	defer c.CloseIdleConnections()
	return fn(c)
}
