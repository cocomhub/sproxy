// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package netutil

import (
	"context"
	"net"
)

// DialDirect 是**直连 TCP 拨号**的唯一实现（无代理、无重试、尊重 ctx）。
//
// 为什么收敛（2026-12-05）：`var d net.Dialer; d.DialContext(ctx, "tcp", addr)` 这两行
// 在代理服务器默认拨号、mesh 网关/直连信令、tunnel TCP/TLS 传输、syncexec、sclient
// 客户端工厂里共有 **10 处**。拨号器参数（KeepAlive/超时/控制回调）一旦需要调整，
// 分散的 10 份会让某些路径静默保留旧参数。
//
// 语义约定：**不使用** `http.DefaultTransport` 相关设施（那是 HTTP 层）；这里只管 TCP。
// 需要代理/并发竞速/重试的调用方在自己的层组装（如 `mesh.NewLocalOrExitDial`）。
func DialDirect(ctx context.Context, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}
