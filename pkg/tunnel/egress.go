// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// egress.go 是隧道外部转发（/tunnel 绝对 URL 分支）的出站目标策略：
// 默认仅允许公网单播目标，回环/私网/链路本地/CGNAT/组播/保留地址一律拒绝，
// 由调用方通过显式 CIDR 白名单放行（如「转发到本机调试服务」）。
//
// 安全边界：策略在**连接建立时**按解析后的 IP 判定（http.Transport.DialContext），
// 而不是只预检原始 URL——这样重定向、DNS rebinding、连接复用都被同一道闸覆盖。
package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"
)

// ErrEgressDenied 表示外部转发目标被出站策略拒绝（默认仅公网单播）。
var ErrEgressDenied = errors.New("tunnel: egress target denied")

// egressDeniedPrefixes 是「非公网可路由目标」的补充拒绝段。
//
// netip.Addr.IsGlobalUnicast 不排除 CGNAT / TEST-NET / 保留段，而这些地址在
// 安全语义上都不是「公网服务」：CGNAT 是 mesh 虚拟 IP 段，其余为文档/基准/保留段。
var egressDeniedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),   // RFC 6598 CGNAT（mesh 虚拟 IP）
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF 协议分配
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // 基准测试
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // 保留段（含 255.255.255.255 广播）
	netip.MustParsePrefix("2001:db8::/32"),   // IPv6 文档段
	netip.MustParsePrefix("100::/64"),        // IPv6 丢弃专用
}

// egressDialer 只用于外部转发：连接级超时 + keepalive（不复用调用方 dialer，
// 避免把进程默认拨号器行为耦合到安全策略上）。
var egressDialer = &net.Dialer{
	Timeout:   10 * time.Second,
	KeepAlive: 30 * time.Second,
}

// EgressAllowedIP 报告 ip 是否允许作为隧道外部转发的出站目标。
//
// 默认策略：仅公网单播。拒绝回环、RFC1918/ULA 私网、链路本地（含云元数据
// 169.254.169.254）、CGNAT（100.64/10）、组播、Unspecified 与保留段。
// nil 一律拒绝（fail-closed）。
//
// 该函数是**唯一策略实现**：隧道外部转发与 relay 出口拨号（relay.DialAllowed）
// 共用，避免两处各写一份判定规则。
func EgressAllowedIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	var a netip.Addr
	if v4 := ip.To4(); v4 != nil {
		aa, ok := netip.AddrFromSlice(v4)
		if !ok {
			return false
		}
		a = aa
	} else {
		aa, ok := netip.AddrFromSlice(ip)
		if !ok {
			return false
		}
		a = aa.Unmap()
	}
	// IsGlobalUnicast 排除 0.0.0.0/8、240/4、组播/链路本地（但仍包含私网 ⇒ 需再判）。
	if !a.IsGlobalUnicast() {
		return false
	}
	if a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() ||
		a.IsLinkLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range egressDeniedPrefixes {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// ParseEgressAllowCIDRs 解析出站白名单。条目须为 CIDR 或纯 IP（按 /32、/128 归一）；
// 空字符串忽略；**非法条目返回 error**（由配置校验在启动期 fail-closed 拒绝，
// 而不是静默丢弃导致「以为放行了其实没有」）。
func ParseEgressAllowCIDRs(list []string) ([]*net.IPNet, error) {
	nets := make([]*net.IPNet, 0, len(list))
	for _, raw := range list {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, n, err := net.ParseCIDR(s); err == nil {
			nets = append(nets, n)
			continue
		}
		ip := net.ParseIP(s)
		if ip == nil {
			return nil, fmt.Errorf("egress: 非法 CIDR/IP 白名单条目 %q", raw)
		}
		bits := 32
		if ip.To4() == nil {
			bits = 128
		}
		nets = append(nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return nets, nil
}

// egressResolver 把主机名解析为候选 IP（可注入，测试用）。
type egressResolver func(ctx context.Context, host string) ([]net.IP, error)

// egressPolicy 是出站目标策略：public-only 判定 + 显式 CIDR 白名单 + 可注入解析器。
type egressPolicy struct {
	allow   []*net.IPNet
	resolve egressResolver
}

// newEgressPolicy 构造策略。resolve 为 nil 时使用系统解析器。
func newEgressPolicy(allow []*net.IPNet, resolve egressResolver) *egressPolicy {
	if resolve == nil {
		resolve = defaultEgressResolve
	}
	return &egressPolicy{allow: allow, resolve: resolve}
}

func defaultEgressResolve(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, a.IP)
	}
	return ips, nil
}

// allowed 判定单个 IP：公网单播放行，或命中显式白名单。
func (p *egressPolicy) allowed(ip net.IP) bool {
	if EgressAllowedIP(ip) {
		return true
	}
	for _, n := range p.allow {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// dialContext 是 http.Transport.DialContext 的实现：解析 → 全量校验 → 拨号。
//
// 语义与 relay 出口策略一致：**所有**解析 IP 都必须放行（任一私网即整体拒绝），
// 避免多 A 记录/DNS rebinding 把校验绕到一个合法 IP 上再连到内网。
func (p *egressPolicy) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return nil, fmt.Errorf("egress: 非法目标地址 %q: %w", addr, err)
	}

	var ips []net.IP
	if lit := net.ParseIP(host); lit != nil {
		ips = []net.IP{lit}
	} else {
		ips, err = p.resolve(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("egress: 解析 %q: %w", host, err)
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%w: %s 无解析结果", ErrEgressDenied, host)
	}
	for _, ip := range ips {
		if !p.allowed(ip) {
			return nil, fmt.Errorf("%w: %s → %s", ErrEgressDenied, host, ip)
		}
	}

	var lastErr error
	for _, ip := range ips {
		conn, derr := egressDialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%w: %s", ErrEgressDenied, host)
	}
	return nil, lastErr
}
