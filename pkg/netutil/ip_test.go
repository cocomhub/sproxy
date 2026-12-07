// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package netutil

import (
	"net"
	"net/netip"
	"testing"
)

func TestParseIPNets(t *testing.T) {
	t.Parallel()
	nets := ParseIPNets([]string{"10.0.0.0/8", "192.168.1.5", "::1", "bad"})
	if len(nets) != 3 {
		t.Fatalf("ParseIPNets 应跳过非法条目并保留 3 条，got %d", len(nets))
	}
	if !nets[1].Contains(net.ParseIP("192.168.1.5")) {
		t.Error("纯 IPv4 应按 /32 归一")
	}
	if ones, _ := nets[1].Mask.Size(); ones != 32 {
		t.Errorf("纯 IPv4 掩码应为 /32，got /%d", ones)
	}
	if ones, _ := nets[2].Mask.Size(); ones != 128 {
		t.Errorf("纯 IPv6 掩码应为 /128，got /%d", ones)
	}
}

func TestAllowIPsCoverLoopback(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   []string
		want bool
	}{
		{"both", []string{"127.0.0.1", "::1"}, true},
		{"cidr both", []string{"127.0.0.0/8", "::1/128"}, true},
		{"v4 only", []string{"127.0.0.1"}, false},
		{"v6 only", []string{"::1"}, false},
		{"empty", nil, false},
		{"unrelated", []string{"10.0.0.0/8"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := AllowIPsCoverLoopback(tc.in); got != tc.want {
				t.Errorf("AllowIPsCoverLoopback(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// TestIsLoopbackHost 钉住回环判定（2026-12-05 由 4 份副本收敛为唯一实现）。
//
// 其中 `[::1]` 与 `LocalHost` 两例是**行为统一**的证据：mesh 网关那份旧实现只认
// `localhost` 精确小写、且不剥 IPv6 方括号 ⇒ 同一个主机在「配置校验」放行、在
// 「网关」拒绝。收敛后两条路径一致。
func TestIsLoopbackHost(t *testing.T) {
	t.Parallel()
	cases := []struct {
		host string
		want bool
	}{
		{"", false},
		{"localhost", true},
		{"LocalHost", true},
		{"127.0.0.1", true},
		{"127.0.0.2", true},
		{"::1", true},
		{"[::1]", true},
		{"10.0.0.1", false},
		{"example.com", false},
		{"not-an-ip", false},
	}
	for _, tc := range cases {
		if got := IsLoopbackHost(tc.host); got != tc.want {
			t.Fatalf("IsLoopbackHost(%q)=%v, want %v", tc.host, got, tc.want)
		}
	}
}

// TestIPv4Arithmetic 钉住 VIP 分配用的地址算术（2026-12-05 由 hub/mesh 两份副本收敛）。
func TestIPv4Arithmetic(t *testing.T) {
	t.Parallel()
	netip.MustParseAddr("10.1.2.3")
	a := netip.MustParseAddr("10.1.2.3")
	if got := IPv4ToU64(a); got != 0x0A010203 {
		t.Fatalf("IPv4ToU64 = %#x, want 0x0a010203", got)
	}
	if back := U64ToIPv4(IPv4ToU64(a)); back != a {
		t.Fatalf("往返 = %v, want %v", back, a)
	}
	subnet := netip.MustParsePrefix("10.1.2.0/24")
	if off := IPv4Offset(subnet, a); off != 3 {
		t.Fatalf("IPv4Offset = %d, want 3", off)
	}
	// 基址本身偏移为 0；netip 会规范化 host bits，Masked() 必须参与。
	if off := IPv4Offset(netip.MustParsePrefix("10.1.2.9/24"), netip.MustParseAddr("10.1.2.9")); off != 9 {
		t.Fatalf("masked 基址偏移 = %d, want 9", off)
	}
}
