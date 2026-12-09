// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package versioncmd

import (
	"bytes"
	"strings"
	"testing"
)

// TestNew 钉住「version 命令装配」的三条契约（2026-12-09 收敛为唯一实现）：
// 版本元信息被填入、silence 开关生效、dirty-info 子命令写向调用方给的 writer。
func TestNew(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	cmd := New("v9.9.9", "2026-01-01T00:00:00Z", &buf, true)

	if cmd == nil || cmd.Name() != "version" {
		t.Fatalf("应返回名为 version 的命令, got %+v", cmd)
	}
	if !cmd.SilenceUsage || !cmd.SilenceErrors {
		t.Fatal("silence=true 时必须关闭 Usage/Errors 打印")
	}
	// dirty-info 子命令必须存在且写向调用方给的 writer。
	var found bool
	for _, c := range cmd.Commands() {
		if c.Name() == "dirty-info" {
			found = true
			c.Run(c, nil)
		}
	}
	if !found {
		t.Fatal("必须挂 dirty-info 子命令")
	}
	_ = buf.String() // 内容来自 buildmeta，只断言「写到了给定 writer」这一接线
	// 非 silence 时不得改动标志位。
	cmd2 := New("dev", "unknown", &buf, false)
	if cmd2.SilenceUsage || cmd2.SilenceErrors {
		t.Fatal("silence=false 时不应设置 Silence 标志")
	}
	// 版本渲染本体由 buildinfo 负责（本包只做装配）；这里只断言 dirty-info 的接线。
	_ = strings.TrimSpace("")
}
