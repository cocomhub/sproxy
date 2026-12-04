// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"
)

// TestEgressAllowedIP 锁定默认出站策略：仅公网单播放行。
//
// 背景（安全审查）：隧道外部转发（绝对 URL 分支）会把服务端当作 HTTP 客户端
// 使用；若不做目标校验，任何持有有效 AK/SK 的调用方都能把它当作内网跳板
// （回环 / 私网 / 链路本地 / 云元数据 169.254.169.254 / CGNAT）。
func TestEgressAllowedIP(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ip   string
		want bool
	}{
		{"公网 v4", "8.8.8.8", true},
		{"公网 v4 边界", "1.1.1.1", true},
		{"公网 v6", "2606:4700:4700::1111", true},
		{"回环 v4", "127.0.0.1", false},
		{"回环 v4 任意", "127.1.2.3", false},
		{"回环 v6", "::1", false},
		{"私网 10/8", "10.0.0.1", false},
		{"私网 172.16/12", "172.16.0.1", false},
		{"私网 192.168/16", "192.168.1.1", false},
		{"云元数据（链路本地）", "169.254.169.254", false},
		{"CGNAT 100.64/10", "100.64.0.1", false},
		{"Unspecified", "0.0.0.0", false},
		{"IPv4 广播", "255.255.255.255", false},
		{"IPv4 组播", "224.0.0.1", false},
		{"IPv4 保留 240/4", "240.0.0.1", false},
		{"IPv6 ULA", "fc00::1", false},
		{"IPv6 链路本地", "fe80::1", false},
		{"IPv6 组播", "ff02::1", false},
		{"v4-mapped 回环", "::ffff:127.0.0.1", false},
		{"v4-mapped 私网", "::ffff:10.0.0.1", false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := EgressAllowedIP(net.ParseIP(c.ip)); got != c.want {
				t.Fatalf("EgressAllowedIP(%s) = %v, want %v", c.ip, got, c.want)
			}
		})
	}

	if EgressAllowedIP(nil) {
		t.Fatal("nil IP 必须拒绝（fail-closed）")
	}
}

// TestParseEgressAllowCIDRs 锁定白名单解析：空 = 无额外放行；非法条目必须报错，
// 由配置校验在启动期 fail-closed 拒绝（而不是静默丢弃）。
func TestParseEgressAllowCIDRs(t *testing.T) {
	t.Parallel()

	nets, err := ParseEgressAllowCIDRs(nil)
	if err != nil {
		t.Fatalf("空列表不应报错: %v", err)
	}
	if len(nets) != 0 {
		t.Fatalf("空列表应返回 0 条，got %d", len(nets))
	}

	nets, err = ParseEgressAllowCIDRs([]string{"127.0.0.1/32", "192.168.0.0/16"})
	if err != nil {
		t.Fatalf("合法 CIDR 解析失败: %v", err)
	}
	if len(nets) != 2 {
		t.Fatalf("应解析 2 条，got %d", len(nets))
	}

	if _, err := ParseEgressAllowCIDRs([]string{"not-a-cidr"}); err == nil {
		t.Fatal("非法 CIDR 必须报错（fail-closed）")
	}
}

// TestEgressPolicyDialContext 锁定连接建立时的校验（而非仅 URL 预检）：
// 解析结果全部放行才拨号，任一私网即整体拒绝（同 relay 出口策略的语义）。
func TestEgressPolicyDialContext(t *testing.T) {
	t.Parallel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听回环失败: %v", err)
	}
	// t.Cleanup 而非 defer：并行子测试在父测试返回后才恢复执行，defer 会提前关闭
	// 监听导致「connection refused」（假红）。
	t.Cleanup(func() { _ = ln.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	if port == "" {
		t.Fatal("测试监听端口解析失败")
	}
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			_ = c.Close()
		}
	}()

	newPolicy := func(resolve func(ctx context.Context, host string) ([]net.IP, error), allow ...string) *egressPolicy {
		nets, perr := ParseEgressAllowCIDRs(allow)
		if perr != nil {
			t.Fatalf("解析白名单失败: %v", perr)
		}
		return newEgressPolicy(nets, resolve)
	}

	stub := func(ips ...string) func(context.Context, string) ([]net.IP, error) {
		return func(context.Context, string) ([]net.IP, error) {
			out := make([]net.IP, 0, len(ips))
			for _, s := range ips {
				out = append(out, net.ParseIP(s))
			}
			return out, nil
		}
	}

	t.Run("字面量私网直接拒绝且不拨号", func(t *testing.T) {
		t.Parallel()
		p := newPolicy(func(context.Context, string) ([]net.IP, error) {
			t.Fatal("字面量 IP 不应触发 DNS 解析")
			return nil, nil
		})
		_, derr := p.dialContext(context.Background(), "tcp", net.JoinHostPort("10.0.0.1", port))
		if !errors.Is(derr, ErrEgressDenied) {
			t.Fatalf("期望 ErrEgressDenied，got %v", derr)
		}
	})

	t.Run("主机名解析出私网拒绝", func(t *testing.T) {
		t.Parallel()
		p := newPolicy(stub("8.8.8.8", "10.0.0.1"))
		_, derr := p.dialContext(context.Background(), "tcp", net.JoinHostPort("mixed.example", port))
		if !errors.Is(derr, ErrEgressDenied) {
			t.Fatalf("任一解析 IP 为私网必须整体拒绝，got %v", derr)
		}
	})

	t.Run("解析失败拒绝", func(t *testing.T) {
		t.Parallel()
		p := newPolicy(func(context.Context, string) ([]net.IP, error) {
			return nil, errors.New("dns boom")
		})
		if _, derr := p.dialContext(context.Background(), "tcp", net.JoinHostPort("nx.example", port)); derr == nil {
			t.Fatal("解析失败必须返回错误（fail-closed）")
		}
	})

	t.Run("解析为空拒绝", func(t *testing.T) {
		t.Parallel()
		p := newPolicy(stub())
		if _, derr := p.dialContext(context.Background(), "tcp", net.JoinHostPort("empty.example", port)); !errors.Is(derr, ErrEgressDenied) {
			t.Fatalf("空解析结果必须拒绝，got %v", derr)
		}
	})

	t.Run("白名单显式放行回环后可拨通", func(t *testing.T) {
		t.Parallel()
		p := newPolicy(stub("127.0.0.1"), "127.0.0.1/32")
		conn, derr := p.dialContext(context.Background(), "tcp", net.JoinHostPort("local.example", port))
		if derr != nil {
			t.Fatalf("白名单放行后应可拨通: %v", derr)
		}
		_ = conn.Close()
	})

	t.Run("默认策略拒绝回环", func(t *testing.T) {
		t.Parallel()
		p := newPolicy(stub("127.0.0.1"))
		if _, derr := p.dialContext(context.Background(), "tcp", net.JoinHostPort("local.example", port)); !errors.Is(derr, ErrEgressDenied) {
			t.Fatalf("默认策略必须拒绝回环，got %v", derr)
		}
	})
}

// TestEgressPolicyDialContextHonorsDeadline 确认拨号继承 ctx 取消（不引入无界阻塞）。
func TestEgressPolicyDialContextHonorsDeadline(t *testing.T) {
	t.Parallel()
	p := newEgressPolicy(nil, func(ctx context.Context, host string) ([]net.IP, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return []net.IP{net.ParseIP("8.8.8.8")}, nil
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := p.dialContext(ctx, "tcp", net.JoinHostPort("slow.example", strconv.Itoa(1))); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("应继承 ctx deadline，got %v", err)
	}
}
