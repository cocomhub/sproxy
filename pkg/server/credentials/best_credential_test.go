// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package credentials

// best_credential_test.go 钉住「Ring 首个存活凭据」的选取语义。
//
// 为什么值得单独测：这是**装配层的唯一凭据来源**——xfer listener 的监听凭据与本进程自用客户端
// （SelfCredential）都从这里取。选错/取到过期条目不是「小问题」：
//   - 取到**已过期**条目 ⇒ 对端验签全部 401（服务看似正常但所有节点连不上）；
//   - 不返回 `skeyID` ⇒ v2 签名缺 `skey-id=` 段 ⇒ 同样全 401；
//   - SK 不是 64-hex ⇒ HMAC 输入格式错，与 legacy 客户端不兼容。
//
// 三条都只在集成时才暴露，所以这里逐条断言（含「跳过过期条目选中下一个」这种边界）。

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/accesskey"
)

// addKey 先登记 AK 再追加条目（`Ring.AddKey` 要求 AK 已存在，否则 ErrNotFound）。
func addKey(t *testing.T, ring *accesskey.Ring, ak string, fill byte, opts ...accesskey.EntryOption) string {
	t.Helper()
	if err := ring.UpsertAK(ak, "alice"); err != nil {
		t.Fatalf("UpsertAK(%s): %v", ak, err)
	}
	id, err := ring.AddKey(ak, skBytes(fill), opts...)
	if err != nil {
		t.Fatalf("AddKey(%s): %v", ak, err)
	}
	return id
}

// skBytes 构造 32 字节 SK（Ring 内部形态）。
func skBytes(fill byte) []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = fill
	}
	return b
}

// TestBestCredential_NilRing：未装配 Ring ⇒ 未命中（不得 panic）。
func TestBestCredential_NilRing(t *testing.T) {
	t.Parallel()
	if ak, sk, id, ok := BestCredential(nil); ok || ak != "" || sk != "" || id != "" {
		t.Fatalf("nil ring 必须返回零值+false: %q %q %q %v", ak, sk, id, ok)
	}
	if ak, sk, ok := BestFirstCredential(nil); ok || ak != "" || sk != "" {
		t.Fatalf("BestFirstCredential(nil) 必须返回零值+false: %q %q %v", ak, sk, ok)
	}
}

// TestBestCredential_EmptyRing：空 Ring ⇒ 未命中。
func TestBestCredential_EmptyRing(t *testing.T) {
	t.Parallel()
	ring := accesskey.NewRing()
	if _, _, id, ok := BestCredential(ring); ok || id != "" {
		t.Fatalf("空 ring 必须返回 false，got ok=%v id=%q", ok, id)
	}
}

// TestBestCredential_ReturnsSKHexAndSkeyID：命中时 SK 必须是 64-hex，且 skeyID 非空。
func TestBestCredential_ReturnsSKHexAndSkeyID(t *testing.T) {
	t.Parallel()
	ring := accesskey.NewRing()
	skeyID := addKey(t, ring, "AK-FIRST-0001", 0xab)
	ak, skHex, id, ok := BestCredential(ring)
	if !ok || ak != "AK-FIRST-0001" {
		t.Fatalf("应命中唯一条目: ak=%q ok=%v", ak, ok)
	}
	if len(skHex) != 64 {
		t.Fatalf("SK 必须是 64-hex（HMAC/派生输入格式），got %q (len=%d)", skHex, len(skHex))
	}
	if _, derr := hex.DecodeString(skHex); derr != nil {
		t.Fatalf("SK 必须可 hex 解码: %v", derr)
	}
	if id != skeyID || id == "" {
		t.Fatalf("skeyID 必须回传条目 ID（v2 签名 skey-id 段）: got %q want %q", id, skeyID)
	}
	// BestFirstCredential 是同一实现的三元组投影，必须与 BestCredential 一致。
	ak2, sk2, ok2 := BestFirstCredential(ring)
	if !ok2 || ak2 != ak || sk2 != skHex {
		t.Fatalf("BestFirstCredential 必须与 BestCredential 同源: %q/%q vs %q/%q", ak2, sk2, ak, skHex)
	}
}

// TestBestCredential_SkipsExpiredAndPicksLiveOne：过期条目必须被跳过 ——
// 选中过期条目会让对端验签全部 401（服务「看起来正常但谁也连不上」）。
func TestBestCredential_SkipsExpiredAndPicksLiveOne(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ring := accesskey.NewRing(func() time.Time { return now })
	addKey(t, ring, "AK-EXPIRED-0001", 0x01, accesskey.WithExpiresAt(now.Add(-time.Minute)))
	liveID := addKey(t, ring, "AK-LIVE-0002", 0x02)

	ak, skHex, id, ok := BestCredential(ring)
	if !ok {
		t.Fatal("存在存活条目时必须命中")
	}
	if ak != "AK-LIVE-0002" {
		t.Fatalf("必须跳过过期条目，got %q", ak)
	}
	if id != liveID {
		t.Fatalf("skeyID 应为存活条目: got %q want %q", id, liveID)
	}
	if len(skHex) != 64 {
		t.Fatalf("SK 必须是 64-hex，got %q", skHex)
	}
}

// TestBestCredential_AllExpiredReturnsFalse：全部过期 ⇒ 未命中（fail-closed，不得返回过期凭据）。
func TestBestCredential_AllExpiredReturnsFalse(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ring := accesskey.NewRing(func() time.Time { return now })
	addKey(t, ring, "AK-GONE-0001", 0x03, accesskey.WithExpiresAt(now.Add(-time.Second)))
	if ak, sk, id, ok := BestCredential(ring); ok || ak != "" || sk != "" || id != "" {
		t.Fatalf("全部过期必须返回零值+false（不得返回过期凭据）: %q %q %q %v", ak, sk, id, ok)
	}
}

// TestBestCredential_DeterministicAcrossManyKeys：多个存活条目时结果确定（按 AK 排序取首个）。
//
// 装配层依赖「同一 Ring 多次调用得到同一凭据」：否则 listener 与自用客户端可能各取一个，
// 造成「自己发的请求自己验不过」。
func TestBestCredential_DeterministicAcrossManyKeys(t *testing.T) {
	t.Parallel()
	ring := accesskey.NewRing()
	for _, ak := range []string{"AK-C-0003", "AK-A-0001", "AK-B-0002"} {
		addKey(t, ring, ak, 0x10)
	}
	first, _, _, ok := BestCredential(ring)
	if !ok {
		t.Fatal("应命中")
	}
	for range 5 {
		ak, _, _, ok2 := BestCredential(ring)
		if !ok2 || ak != first {
			t.Fatalf("多次选取必须一致: %q vs %q", ak, first)
		}
	}
	if first != "AK-A-0001" {
		t.Fatalf("按 AK 排序应取首个存活条目，got %q", first)
	}
}
