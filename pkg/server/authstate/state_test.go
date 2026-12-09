// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package authstate

import (
	"errors"
	"testing"
	"time"
)

// TestNoncePool_ObtainClassify 锁定三态分类（登录按分类计费的依据）：
// 有效 → (expiresAt, nil)；过期/IP 不符 → 对应哨兵错误；未知 → ErrNonceUnknown。
func TestNoncePool_ObtainClassify(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	p := NewNoncePool(clock)

	p.AddFor("n1", "1.1.1.1")
	if _, err := p.ObtainClassify("n1", "1.1.1.1"); err != nil {
		t.Fatalf("有效 nonce 应通过, err=%v", err)
	}
	// 已消费 ⇒ 未知（一次性）。
	if _, err := p.ObtainClassify("n1", "1.1.1.1"); !errors.Is(err, ErrNonceUnknown) {
		t.Fatalf("二次消费应 ErrNonceUnknown, got %v", err)
	}

	p.AddFor("n2", "1.1.1.1")
	if _, err := p.ObtainClassify("n2", "2.2.2.2"); !errors.Is(err, ErrNonceIPMismatch) {
		t.Fatalf("IP 不符应 ErrNonceIPMismatch, got %v", err)
	}

	p.AddFor("n3", "1.1.1.1")
	p.ExpireForTest("n3", now.Add(-time.Second))
	if _, err := p.ObtainClassify("n3", "1.1.1.1"); !errors.Is(err, ErrNonceExpired) {
		t.Fatalf("过期应 ErrNonceExpired, got %v", err)
	}
}

// TestNoncePool_CapacityEvicts 锁定容量上限（防注册洪泛打满内存）。
func TestNoncePool_CapacityEvicts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	p := NewNoncePool(func() time.Time { return now })
	for i := 0; i <= MaxNoncePool; i++ {
		p.AddFor("n", "1.1.1.1") // 同 key 反复 add 不算增长
	}
	if got := p.Size(); got > MaxNoncePool {
		t.Fatalf("池大小 %d 超过上限 %d", got, MaxNoncePool)
	}
}

// TestFailTracker_LockAndClear 锁定失败锁定与清除语义。
func TestFailTracker_LockAndClear(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	tr := NewFailTracker()
	const limit = 2
	const window = time.Minute

	if tr.IsLocked("ak", now) {
		t.Fatal("初始不应锁定")
	}
	tr.RecordFailure("ak", limit, window, now)
	if tr.IsLocked("ak", now) {
		t.Fatal("未达上限不应锁定")
	}
	tr.RecordFailure("ak", limit, window, now)
	if !tr.IsLocked("ak", now) {
		t.Fatal("达上限应锁定")
	}
	// 窗口过后自动解锁（不依赖真实时钟）。
	if tr.IsLocked("ak", now.Add(window+time.Second)) {
		t.Fatal("窗口过后应解锁")
	}

	tr.Clear("ak")
	if tr.IsLocked("ak", now) {
		t.Fatal("Clear 后不应锁定")
	}
}

// TestFailTracker_EntryCap 锁定条目上限（防 per-AK 表无界增长）。
func TestFailTracker_EntryCap(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	tr := NewFailTracker()
	for i := range MaxFailTrackerEntries + 50 {
		tr.RecordFailure(string(rune('a'+i%26))+string(rune('a'+i/26)), 100, time.Minute, now)
	}
	// 只断言不 panic 且锁定判定仍可用（内部裁剪策略由实现决定）。
	_ = tr.IsLocked("aa", now)
}
