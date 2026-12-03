// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// cacheinvalidator_keyspace_test.go 锁定「带键空间映射的装饰器必须映射失效键」（2026-12-03）。
//
// 真机实证：`secretdata`（inner = prefix "s/" 的视图）解密失败后调用
// `InvalidateCachedObject(ctx, "pEvN.../blob")`，但转发时**未加前缀** ⇒ 缓存层收到
// `pEvN.../blob`（实际缓存条目是 `s/pEvN.../blob`）⇒ 没清到 ⇒ 回源重试仍读到同一份
// 坏密文 ⇒ 自愈失效。日志显示「已失效」但重试仍失败，就是这个原因。
//
// 与 R66 同一族缺陷：**凡携带 key 的能力，必须与 OpenRead/Stat 同源映射**。

import (
	"context"
	"testing"
)

// TestPrefixFS_InvalidateCachedObjectMapsKeyspace 视图键必须映射为桶键后再下探。
func TestPrefixFS_InvalidateCachedObjectMapsKeyspace(t *testing.T) {
	t.Parallel()
	inner := &keyRecorderFS{}
	pf := NewPrefixFS(inner, "s/")
	if err := pf.InvalidateCachedObject(context.Background(), "ctr0/blobA"); err != nil {
		t.Fatalf("失效应成功：%v", err)
	}
	if len(inner.gotInvalidated) != 1 || inner.gotInvalidated[0] != "s/ctr0/blobA" {
		t.Fatalf("底层必须收到**加前缀后**的键（否则清不到真实条目）：%v", inner.gotInvalidated)
	}
}

// TestPrefixFS_InvalidateCachedObjectNoCapabilityIsNoop 底层无缓存能力 ⇒ no-op（不是错误）。
func TestPrefixFS_InvalidateCachedObjectNoCapabilityIsNoop(t *testing.T) {
	t.Parallel()
	pf := NewPrefixFS(&fakePlainFS{}, "s/")
	if err := pf.InvalidateCachedObject(context.Background(), "a"); err != nil {
		t.Fatalf("无缓存能力应 no-op：%v", err)
	}
}
