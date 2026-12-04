// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"
	"testing"
)

// TestValidateTunnelEgressAllowCIDRs 锁定 tunnel_egress_allow_cidrs 的启动期校验：
// 非法条目必须 fail-closed（否则 Handler 构造期会回落为「不放行」，配置写了却不生效）。
func TestValidateTunnelEgressAllowCIDRs(t *testing.T) {
	t.Parallel()

	t.Run("合法 CIDR 与纯 IP 放行", func(t *testing.T) {
		t.Parallel()
		cfg := Default()
		cfg.TunnelEgressAllowCIDRs = []string{"127.0.0.1/32", "192.168.0.0/16", "::1"}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("合法白名单不应报错: %v", err)
		}
	})

	t.Run("空列表放行（默认仅公网）", func(t *testing.T) {
		t.Parallel()
		cfg := Default()
		if err := cfg.Validate(); err != nil {
			t.Fatalf("默认配置不应报错: %v", err)
		}
	})

	t.Run("非法条目拒绝", func(t *testing.T) {
		t.Parallel()
		cfg := Default()
		cfg.TunnelEgressAllowCIDRs = []string{"not-a-cidr"}
		err := cfg.Validate()
		if err == nil {
			t.Fatal("非法白名单条目必须拒绝")
		}
		if !strings.Contains(err.Error(), "tunnel_egress_allow_cidrs") {
			t.Fatalf("错误信息应定位配置项，got %v", err)
		}
	})
}
