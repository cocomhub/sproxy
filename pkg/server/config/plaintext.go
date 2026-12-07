// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// plaintext.go 是**明文暴露面**的启动自检：识别「非回环监听且未启用 TLS」的配置，
// 供装配层在启动日志中显式 Warn。
//
// 定位：安全开关可观测铁律——`tls.enabled=false`、hub raw TCP、xfer_tcp 明文都是
// **静默降级**形态（配置改了、流量明文了，但没有任何信号）。这里只告警不阻断：
// 反代/CDN 终止 TLS 是合法部署，硬拒绝会误伤；但必须让操作者看得见。
package config

import (
	"fmt"
	"net"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

// PlaintextExposures 返回当前配置下「明文暴露在非回环网络」的项（空 = 无）。
//
// 覆盖：
//   - 主 HTTP 监听未启用 TLS（文件 API + `POST /tunnel` 外层）；
//   - hub WS 传输挂在明文主监听上（节点注册/中继控制面）；
//   - hub raw TCP 中继监听（该传输无 TLS 变体）；
//   - `xfer_tcp` 明文 listener（`tls_enabled=false`）。
//
// QUIC / gRPC / `xfer_tls` 自带 TLS，不在清单内。
func (c *Config) PlaintextExposures() []string {
	if c == nil {
		return nil
	}
	out := c.mainListenerExposures()
	out = append(out, c.hubPlaintextExposures()...)
	out = append(out, c.xferPlaintextExposures()...)
	return out
}

// mainListenerExposures 检查主 HTTP 监听（TLS 关闭 + 非回环），并联动 hub WS。
func (c *Config) mainListenerExposures() []string {
	if c.TLS.Enabled || listenIsLoopback(c.Addr) {
		return nil
	}
	out := []string{fmt.Sprintf(
		"主 HTTP 监听 %s 未启用 TLS：文件 API 与 POST /tunnel 外层均为明文（直连面/隧道外层可被窃听）", c.Addr)}
	if c.Hub.Enabled && c.Hub.Transports.WS.Enabled {
		out = append(out, fmt.Sprintf(
			"hub WS 传输挂在明文主监听 %s：节点注册与中继控制面明文", c.Addr))
	}
	return out
}

// hubPlaintextExposures 检查 hub raw TCP 中继（无 TLS 变体）的非回环监听。
func (c *Config) hubPlaintextExposures() []string {
	if !c.Hub.Enabled || !c.Hub.Transports.TCP.Enabled {
		return nil
	}
	listen := c.Hub.Transports.TCP.Listen
	if listen == "" {
		listen = DefaultHubTCPListen
	}
	if listenIsLoopback(listen) {
		return nil
	}
	return []string{fmt.Sprintf(
		"hub raw TCP 中继监听 %s 为明文：节点注册/中继数据面可被窃听（需 TLS 请改用 ws/quic/gRPC 或前置 TLS 终结）", listen)}
}

// xferPlaintextExposures 检查 xfer_tcp 明文 listener（xfer_tls / tls_enabled=true 不在其列）。
func (c *Config) xferPlaintextExposures() []string {
	xc := c.Hub.Transports.XferTCP
	if !xc.Enabled || xc.TLSEnabled {
		return nil
	}
	listen := xc.Listen
	if listen == "" {
		listen = DefaultXferTCPListen
	}
	if listenIsLoopback(listen) {
		return nil
	}
	return []string{fmt.Sprintf(
		"xfer_tcp 监听 %s 为明文（tls_enabled=false）：隧道会话可被窃听（建议启用 tls_enabled 或改用 xfer_tls）", listen)}
}

// listenIsLoopback 判定监听地址是否仅回环。
//
// 判定口径：空 host / 0.0.0.0 / :: ⇒ 全部接口（非回环）；localhost / 回环 IP ⇒ 回环；
// DNS 名按非回环处理（保守）。无法解析为 host:port 时同样按非回环处理（保守告警）。
func listenIsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	return netutil.IsLoopbackHost(host)
}
