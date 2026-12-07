// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotefs

import (
	"fmt"
	"log/slog"
	"net"

	"github.com/cocomhub/sproxy/pkg/netutil"
	"github.com/cocomhub/sproxy/pkg/tunnel"
)

// listenerPlan 描述一次远程面监听的启动参数（只读面与写面共用同一套 fail-closed 检查）。
type listenerPlan struct {
	// site 是日志与错误文案前缀（"remote_read" / "remote_write"）。
	site string
	// addr 是配置里的监听地址（空 = 由配置校验层拒绝，此处不重复判断）。
	addr string
	// pins 是对端指纹白名单（已去重）。
	pins []string
	// pinsField 是启动日志里的指纹计数字段名。
	pinsField string
	// pinsEmpty 是无指纹时的拒绝文案（两面的来源不同，文案各自说明原因）。
	pinsEmpty string
}

// startListener 执行两面**共用**的启动序列，任一步失败都关闭 listener（不留占用端口）：
//
//  1. `net.Listen`；
//  2. **实际监听地址必须是 loopback**（纵深防御：绕过配置校验直接构造也能拦住
//     「公网监听远程面」——那是把写面暴露给整个网络）；
//  3. 加载 xfer 身份（首次启用会当场生成身份文件，属**启动副作用**）；
//  4. 对端指纹白名单**非空**（fail-closed：无 pin 就等于接受任意对端）；
//  5. 打印启动日志（含 listen 实际地址 / 身份指纹 / pin 数 / 身份文件路径）。
//
// 为什么收敛（2026-12-05）：只读面与写面的启动序列逐字相同，差别只有 site 文案、
// 指纹来源与日志字段名。这四条检查都是**安全前提**——两份实现意味着「修一面忘另一面」
// 就会让某个面静默失去 fail-closed 保护。
func startListener(d Deps, p listenerPlan) (net.Listener, *slog.Logger, *tunnel.Identity, []byte, error) {
	log := d.Logger
	if log == nil {
		log = slog.Default()
	}
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("%s 监听失败: %w", p.site, err)
	}
	if host, _, sErr := net.SplitHostPort(ln.Addr().String()); sErr != nil || !netutil.IsLoopbackHost(host) {
		_ = ln.Close()
		return nil, nil, nil, nil, fmt.Errorf("%s 拒绝启动：实际监听地址非 loopback (%s)", p.site, ln.Addr().String())
	}
	id, err := d.Runtime.Identity()
	if err != nil {
		_ = ln.Close()
		return nil, nil, nil, nil, fmt.Errorf("%s 身份加载失败: %w", p.site, err)
	}
	if len(p.pins) == 0 {
		_ = ln.Close()
		return nil, nil, nil, nil, fmt.Errorf("%s %s", p.site, p.pinsEmpty)
	}
	staticKey := tunnel.DeriveRemoteStaticKey(id.Fingerprint())
	log.Info(p.site+" 已启动",
		"listen", ln.Addr().String(), "fingerprint", id.Fingerprint(), p.pinsField, len(p.pins),
		// 身份文件路径随启动日志输出——首次启用会在该路径落盘生成（启动副作用），
		// 显式暴露供运维核对。
		"identity_file", d.Runtime.IdentityPath())
	return ln, log, id, staticKey, nil
}
