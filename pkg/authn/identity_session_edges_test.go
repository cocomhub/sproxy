// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package authn

// identity_session_edges_test.go 补齐本轮发现的零覆盖分支（79.7%）：
//   - `OwnerVisible`（0 覆盖）：任务可见性的三态（管理员/全局任务/同名 owner/他人 owner）；
//   - `SessionManager.TTL` / `KeyLen`（0 覆盖）；
//   - `NewSessionManager` 的回落分支：密钥非法（nil / 长度 != 32）⇒ **进程内随机密钥**；
//     `ttl <= 0` ⇒ 默认 24h。

import (
	"testing"
	"time"
)

// TestOwnerVisible 锁定任务可见性判定（cloud 与 syncmgr 共用的唯一实现）：
// 请求者 owner 为空（管理员/未认证）⇒ 全可见；请求者非空 ⇒ 任务 owner 为空（全局/旧任务）
// 或与请求者一致才可见；他人 owner 的任务不可见。
func TestOwnerVisible(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                string
		taskOwner, reqOwner string
		want                bool
	}{
		{"管理员（req 空）见任意任务", "alice", "", true},
		{"管理员（req 空）见全局任务", "", "", true},
		{"全局任务（task 空）对任意用户可见", "", "bob", true},
		{"同 owner 可见", "alice", "alice", true},
		{"他人 owner 不可见", "alice", "bob", false},
	}
	for _, tc := range cases {
		if got := OwnerVisible(tc.taskOwner, tc.reqOwner); got != tc.want {
			t.Errorf("%s: OwnerVisible(%q,%q) = %v，want %v", tc.name, tc.taskOwner, tc.reqOwner, got, tc.want)
		}
	}
}

// TestSessionManager_TTLAndKeyLen 锁定 TTL/KeyLen 访问器与构造回落：
// 合法 32B 密钥原样使用；nil / 长度非 32 ⇒ 回落随机 32B 密钥（KeyLen 恒 32）；
// ttl <= 0 ⇒ 默认 24h。
func TestSessionManager_TTLAndKeyLen(t *testing.T) {
	t.Parallel()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	custom := 2 * time.Hour
	m := NewSessionManager(key, custom, true)
	if m.TTL() != custom {
		t.Errorf("TTL = %v，want %v", m.TTL(), custom)
	}
	if m.KeyLen() != 32 {
		t.Errorf("KeyLen = %d，want 32", m.KeyLen())
	}
	if &m.key[0] != &key[0] {
		t.Error("合法 32B 密钥应原样使用（不重新生成）")
	}

	// nil 密钥 ⇒ 回落随机密钥（KeyLen 仍 32），且两次构造互不相同。
	mNil := NewSessionManager(nil, 0, false)
	if mNil.KeyLen() != 32 {
		t.Errorf("nil 密钥回落后的 KeyLen = %d，want 32", mNil.KeyLen())
	}
	if mNil.TTL() != 24*time.Hour {
		t.Errorf("ttl<=0 应回落 24h，got %v", mNil.TTL())
	}
	mNil2 := NewSessionManager(nil, 0, false)
	if string(mNil.key) == string(mNil2.key) {
		t.Error("两次 nil 密钥构造应各自生成不同随机密钥")
	}

	// 长度非 32（如 16）⇒ 同样回落。
	mShort := NewSessionManager(make([]byte, 16), -time.Minute, false)
	if mShort.KeyLen() != 32 {
		t.Errorf("非法长度密钥回落后的 KeyLen = %d，want 32", mShort.KeyLen())
	}
	if mShort.TTL() != 24*time.Hour {
		t.Errorf("负 ttl 应回落 24h，got %v", mShort.TTL())
	}
}
