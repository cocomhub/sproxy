// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package authstate

// state_edges_test.go 补齐本轮发现的未覆盖分支：
//   - `Obtain`（0 覆盖）：三态分类折叠成布尔（有效 ⇒ true；过期/IP 不匹配/未知/已消费 ⇒ false）；
//   - `Add` 的**过期惰性清理**与**同过期时刻的确定淘汰（字典序最小）**；
//   - `Now` 的 nil 时钟回落（生产 `NewNoncePool(nil)` 路径）；
//   - `LockedUntil`（0 覆盖）：未登记/未锁定 ⇒ 零值；触发锁定后 ⇒ 非零。

import (
	"testing"
	"time"
)

// TestObtain_BooleanCollapse 锁定 Obtain 的布尔语义（ObtainClassify 的折叠版）：
// 只有「存在 + 未过期 + IP 匹配」为 true；其余一律 false（且池中条目都被消费掉）。
func TestObtain_BooleanCollapse(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	p := NewNoncePool(func() time.Time { return now })

	// ① 有效 + IP 匹配 ⇒ true，且返回的过期时间 = now+ttl。
	p.Add("n1", "10.0.0.1", now)
	exp, ok := p.Obtain("n1", "10.0.0.1")
	if !ok {
		t.Fatal("有效 nonce + 匹配 IP 应 Obtain 成功")
	}
	if !exp.Equal(now.Add(p.ttl)) {
		t.Errorf("过期时间 = %v，want %v", exp, now.Add(p.ttl))
	}
	// ② 已消费 ⇒ 未知 ⇒ false。
	if _, ok2 := p.Obtain("n1", "10.0.0.1"); ok2 {
		t.Fatal("已消费的 nonce 不得再次成功")
	}
	// ③ 已过期 ⇒ false（且被消费删除）。
	p.Add("n2", "10.0.0.1", now)
	p.ExpireForTest("n2", now.Add(-time.Second))
	if _, ok3 := p.Obtain("n2", "10.0.0.1"); ok3 {
		t.Fatal("过期 nonce 不得成功")
	}
	if p.Size() != 0 {
		t.Fatalf("过期项应在消费时删除，size=%d", p.Size())
	}
	// ④ IP 不匹配 ⇒ false（且被消费删除——防同 nonce 换 IP 反复试）。
	p.Add("n3", "10.0.0.1", now)
	if _, ok4 := p.Obtain("n3", "10.0.0.2"); ok4 {
		t.Fatal("IP 不匹配不得成功")
	}
	if p.Size() != 0 {
		t.Fatalf("IP 不匹配也应消费（删除）条目，size=%d", p.Size())
	}
	// ⑤ 未知 nonce ⇒ false。
	if _, ok5 := p.Obtain("never-issued", "10.0.0.1"); ok5 {
		t.Fatal("未知 nonce 不得成功")
	}
}

// TestAdd_ExpiredCleanupAndDeterministicEviction 锁定 Add 的两条边界：
//   - 写入前先清掉已过期项（腾位，不该触发淘汰）；
//   - 池满且过期时刻相同时，淘汰**字典序最小**的 nonce（结果确定，不随 map 迭代序抖动）。
func TestAdd_ExpiredCleanupAndDeterministicEviction(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	p := NewNoncePool(func() time.Time { return now })
	p.max = 2

	// ① 过期项先被清理：池里 2 条（1 条已过期）⇒ 加新条不淘汰有效项。
	p.Add("live", "ip", now)
	p.Add("stale", "ip", now)
	p.ExpireForTest("stale", now.Add(-time.Second))
	p.Add("newest", "ip", now)
	if p.Size() != 2 {
		t.Fatalf("清理过期后应 2 条，got %d", p.Size())
	}
	if _, ok := p.m["live"]; !ok {
		t.Fatal("有效条目不得被误淘汰")
	}

	// ② 池满且两条过期时刻相同 ⇒ 淘汰字典序最小的（"aaa"），保留 "bbb" 与新条。
	p2 := NewNoncePool(func() time.Time { return now })
	p2.max = 2
	p2.Add("bbb", "ip", now)
	p2.Add("aaa", "ip", now)
	p2.Add("ccc", "ip", now)
	if _, ok := p2.m["aaa"]; ok {
		t.Fatalf("同过期时刻应淘汰字典序最小者 aaa，剩余 %v", keysOfPool(p2))
	}
	if _, ok := p2.m["bbb"]; !ok {
		t.Fatalf("bbb 不应被淘汰，剩余 %v", keysOfPool(p2))
	}
	if _, ok := p2.m["ccc"]; !ok {
		t.Fatal("新条 ccc 必须保留")
	}
}

// keysOfPool 列出池中 nonce（断言失败时的诊断输出）。
func keysOfPool(p *NoncePool) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.m))
	for k := range p.m {
		out = append(out, k)
	}
	return out
}

// TestNow_NilClockFallback 锁定 `NewNoncePool(nil)` 的生产路径：nowFn 为 nil 时回落 time.Now。
func TestNow_NilClockFallback(t *testing.T) {
	t.Parallel()
	p := NewNoncePool(nil)
	if got := p.Now(); got.IsZero() {
		t.Fatal("nil 时钟必须回落 time.Now（非零）")
	}
	// 空结构体（未走构造器）也必须安全回落。
	if got := (&NoncePool{}).Now(); got.IsZero() {
		t.Fatal("零值池 Now 必须回落 time.Now")
	}
}

// TestLockedUntil 锁定 LockedUntil 的三态（此前 0 覆盖）：
// 未登记 ⇒ 零值；连续失败未达限 ⇒ 零值；达限锁定 ⇒ 非零且等于 now+window。
func TestLockedUntil(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	ft := NewFailTracker()
	if got := ft.LockedUntil("alice"); !got.IsZero() {
		t.Fatalf("未登记应零值，got %v", got)
	}
	if locked := ft.RecordFailure("alice", 2, time.Minute, now); locked {
		t.Fatal("第 1 次失败不应触发锁定")
	}
	if got := ft.LockedUntil("alice"); !got.IsZero() {
		t.Fatalf("未达限应零值，got %v", got)
	}
	if locked := ft.RecordFailure("alice", 2, time.Minute, now); !locked {
		t.Fatal("第 2 次失败应触发锁定")
	}
	got := ft.LockedUntil("alice")
	if !got.Equal(now.Add(time.Minute)) {
		t.Fatalf("锁定截止 = %v，want %v", got, now.Add(time.Minute))
	}
}
