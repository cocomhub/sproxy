// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package xfer

// ConnMetrics 是**连接级传输统计快照**（所有传输共用同一形状）。
//
// 归属决策（2026-12-09，契约归属优先级 = 能力包优先）：这份形状此前在 4 处各定义一份
// —— `pkg/tunnel/xfer/internal/tcp.TCPMetrics`、`ext/ws.WSMetrics`、`ext/quic.QUICMetrics`、
// `pkg/server/metrics.XferConnMetrics`（`/metrics` 渲染用的镜像）。字段完全相同且无守卫。
//
// 传输统计属于**传输能力本身**的形状 ⇒ 定义在 xfer 层（所有传输都 import 它），各处只保留
// 别名（`TCPMetrics` / `WSMetrics` / `QUICMetrics` / `XferConnMetrics` 名字不变）。
type ConnMetrics struct {
	ConnsOpened  int64
	ConnsClosed  int64
	MessagesSent int64
	MessagesRecv int64
	BytesSent    int64
	BytesRecv    int64
}
