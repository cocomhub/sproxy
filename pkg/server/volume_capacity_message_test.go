// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volume_capacity_message_test.go 钉住「卷容量不足」与「owner 配额不足」**文案可区分**
// （配额视图本身已随 Phase 6 归域 pkg/server/ops，其用例见 ops/quota_view_test.go）。

import (
	"fmt"
	"strings"
	"testing"
)

// TestUpload_VolumeCapacityExceeded_DistinctMessage 钉住「卷容量不足」与「owner 配额不足」**文案可区分**。
//
// 背景（2026-12-04 部署实测）：卷 `vol_capacity: 1KiB` 上传 2KB 返回「存储配额不足」，
// 与 owner 全局配额满**同文案** —— 用户不知道该清理该卷还是整个账号（处置完全不同）。
func TestUpload_VolumeCapacityExceeded_DistinctMessage(t *testing.T) {
	t.Parallel()
	// 直接断言常量与格式化结果（避免搭整套上传夹具）：卷级文案必须点名卷名。
	msg := fmt.Sprintf(msgVolumeCapacityExceeded, "smallcap")
	if !strings.Contains(msg, "smallcap") {
		t.Fatalf("卷级容量文案应点名卷：%q", msg)
	}
	if msg == msgStorageQuotaExceeded {
		t.Fatalf("卷级容量文案不得与 owner 配额文案相同（用户无法区分处置）")
	}
	if !strings.Contains(msg, "容量") {
		t.Fatalf("卷级文案应说「容量」（owner 侧说「配额」）：%q", msg)
	}
}
