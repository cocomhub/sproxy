// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package meshconn

import (
	"errors"
	"strings"
	"testing"
)

// TestE2E_DefaultOn 锁定 S3 的行为变更：E2E **默认开启**（多跳 relay 不再静默明文）。
// 未配置 pin 时 E2EOpts 返回选项 + ErrPureECDHOnly（告警：防窃听但无 MITM 防护）。
func TestE2E_DefaultOn(t *testing.T) {
	t.Parallel()
	cmd := newTestCmd()
	c := &Conn{}
	if err := c.FromFlags(cmd, nil); err != nil {
		t.Fatalf("FromFlags: %v", err)
	}
	if !c.E2E {
		t.Fatal("E2E 默认应为开启（--no-e2e 才关闭）")
	}
	opts, err := c.E2EOpts()
	if opts == nil || !opts.Enabled {
		t.Fatalf("默认应返回启用的 E2E 选项，got %+v", opts)
	}
	if !errors.Is(err, ErrPureECDHOnly) {
		t.Fatalf("未配置 --e2e-peer-fp 应返回告警哨兵，got %v", err)
	}
}

// TestE2E_NoE2E_Disables 锁定反义开关：--no-e2e 关闭（符合硬规则 7c 的默认安全语义）。
func TestE2E_NoE2E_Disables(t *testing.T) {
	t.Parallel()
	cmd := newTestCmd()
	if err := cmd.Flags().Set(flagNoE2E, "true"); err != nil {
		t.Fatalf("set --no-e2e: %v", err)
	}
	c := &Conn{}
	if err := c.FromFlags(cmd, nil); err != nil {
		t.Fatalf("FromFlags: %v", err)
	}
	if c.E2E {
		t.Fatal("--no-e2e 应关闭 E2E")
	}
	opts, err := c.E2EOpts()
	if opts != nil || err != nil {
		t.Fatalf("关闭后应返回 (nil, nil)，got (%+v, %v)", opts, err)
	}
}

// TestE2E_LegacyExplicitFalse 锁定旧脚本兼容：显式 --e2e=false 等价 --no-e2e。
func TestE2E_LegacyExplicitFalse(t *testing.T) {
	t.Parallel()
	cmd := newTestCmd()
	if err := cmd.Flags().Set("e2e", "false"); err != nil {
		t.Fatalf("set --e2e=false: %v", err)
	}
	c := &Conn{}
	if err := c.FromFlags(cmd, nil); err != nil {
		t.Fatalf("FromFlags: %v", err)
	}
	if c.E2E {
		t.Fatal("显式 --e2e=false 应关闭（兼容旧脚本）")
	}
}

// TestE2E_PinnedNoWarning 锁定 pinning 模式下不再告警（显式 fingerprint 防 MITM）。
func TestE2E_PinnedNoWarning(t *testing.T) {
	t.Parallel()
	c := &Conn{E2E: true, E2EPeerFP: []string{"sha256:" + strings.Repeat("00", 32)}}
	opts, err := c.E2EOpts()
	if err != nil {
		t.Fatalf("配置 pin 后不应返回告警/错误: %v", err)
	}
	if opts == nil || len(opts.PeerFingerprints) != 1 {
		t.Fatalf("PeerFingerprints 应保留: %+v", opts)
	}
}
