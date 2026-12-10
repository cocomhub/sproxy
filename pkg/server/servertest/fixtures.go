// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package servertest 提供服务端测试夹具（凭据 Ring / 加密存储根）。
//
// 为什么单独成包（2026-12-09 收敛）：这些夹具在 `pkg/server` 与它的服务子包
// （`credentials` / `secretsview` 等）各写了一份**逐字相同**的实现（扫描相似度 1.00）——
// Go 的 test 符号不可跨包导入，所以只能靠一个非 test 的夹具包共享。
//
// 本包只依赖 `pkg/accesskey` / `pkg/storage`（不 import `pkg/server`，无成环）。
package servertest

import (
	"bytes"
	"encoding/hex"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// Ring 构造一个只含单个 AK 的凭据 Ring（`plain` 条目），返回其快照。
//
// expire=true 时把该条目的过期时间设成**创建时刻减 1 纳秒**（已过期）——用于验证
// 「过期凭据必须被拒」而不是「未配置」。
func Ring(t *testing.T, ak, skHex string, expire bool) []accesskey.Key {
	t.Helper()
	sk, err := hex.DecodeString(skHex)
	if err != nil || len(sk) != 32 {
		t.Fatalf("skHex 非法: %q", skHex)
	}
	ring := accesskey.NewRing()
	if uerr := ring.UpsertAK(ak, "test"); uerr != nil {
		t.Fatalf("UpsertAK: %v", uerr)
	}
	opts := []accesskey.EntryOption{accesskey.WithMeta(accesskey.Meta{Type: "initial"})}
	if expire {
		// **不要**用 `ring.CoreEntry(ak).CreatedAt`：`UpsertAK` 只建 AK、不建条目，
		// 此时 CoreEntry 返回 nil（此前两份副本都写成了这样，只因没有任何用例传
		// expire=true 才没炸）。过期语义作用在**本次添加的 SK 条目**上，直接用过去时刻。
		opts = append(opts, accesskey.WithExpiresAt(time.Now().Add(-time.Second)))
	}
	if _, aerr := ring.AddKey(ak, sk, opts...); aerr != nil {
		t.Fatalf("AddKey: %v", aerr)
	}
	return ring.Snapshot()
}

// EncryptedRoot 返回一个**已开启 at-rest 加密**的临时卷根（32 字节全 0x03 的密钥）。
//
// cleanup 由 `t.Cleanup` 负责关闭 `*storage.Root`（os.Root 无 finalizer）。
func EncryptedRoot(t *testing.T) *storage.Root {
	t.Helper()
	rt, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	if serr := rt.SetEncryption(bytes.Repeat([]byte{3}, 32)); serr != nil {
		t.Fatalf("SetEncryption: %v", serr)
	}
	return rt
}
