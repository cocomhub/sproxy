// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

import "testing"

// TestOrDefault 钉住「nil 安全配置取值器」的三条分支（2026-12-08 收敛为唯一实现）：
// fn 未注入 / fn 返回 nil / fn 返回配置。
func TestOrDefault(t *testing.T) {
	t.Parallel()
	if got := OrDefault(nil); got == nil || got.Addr != Default().Addr {
		t.Fatalf("nil fn 必须回落 Default(), got %+v", got)
	}
	if got := OrDefault(func() *Config { return nil }); got == nil || got.Addr != Default().Addr {
		t.Fatalf("fn 返回 nil 必须回落 Default(), got %+v", got)
	}
	custom := &Config{Addr: "127.0.0.1:1"}
	if got := OrDefault(func() *Config { return custom }); got != custom {
		t.Fatalf("fn 返回配置必须原样返回, got %+v", got)
	}
}
