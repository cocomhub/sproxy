// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"testing"
	"time"
)

// TestCloudFailedTaskTTLDefaultsToRetryWindow 是**默认值漂移门禁**：
//
// `pkg/cloud` 的设计口径是「失败任务保留 7d（1h 太短，失败后无从重试）」——manager 在
// `FailedTaskTTL<=0` 时回落 7d。但本包的默认值曾是 **1h**（>0 ⇒ 覆盖回落）⇒ 生产实际 1h 就把
// 失败任务连同产物删掉（2026-12-01 用户实测：之前创建的传输任务、含已完成的，重启一段时间后
// 都找不到）。门禁把两处口径钉成一致，防止再次被悄悄调短。
func TestCloudFailedTaskTTLDefaultsToRetryWindow(t *testing.T) {
	t.Parallel()
	const want = 7 * 24 * time.Hour
	if got := Default().CloudFailedTaskTTL; got < want {
		t.Fatalf("默认 cloud_failed_task_ttl = %v，必须 ≥ %v（失败任务要可长期复查/重试）", got, want)
	}
	// 零值兜底（YAML 未写该键）也必须回到同一口径。
	var c Config
	c.SetDefaults()
	if got := c.CloudFailedTaskTTL; got < want {
		t.Fatalf("零值兜底 cloud_failed_task_ttl = %v，必须 ≥ %v", got, want)
	}
}
