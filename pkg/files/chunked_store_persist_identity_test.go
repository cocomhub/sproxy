// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestPersistSession_SkipsAfterSameIDTakeover 钉住异步持久化的身份闸门：persistSession
// 取到旧会话对象后若同 id 已被新会话接管，旧快照不得覆盖新会话的 session.json。
func TestPersistSession_SkipsAfterSameIDTakeover(t *testing.T) {
	t.Parallel()
	env := newChunkedTestEnv(t)
	const uploadID = "persist-takeover-1"
	old, err := env.us.CreateSession(uploadID, "old.bin", 4, 4, 1, "old", 0)
	if err != nil {
		t.Fatalf("创建旧会话: %v", err)
	}
	// 模拟 persistSession 已取到旧会话并持有其持久化锁，随后同 id 被接管。
	old.persistMu.Lock()
	env.us.mu.Lock()
	delete(env.us.sessions, uploadID)
	env.us.mu.Unlock()
	fresh, err := env.us.CreateSession(uploadID, "new.bin", 4, 4, 1, "new", 0)
	if err != nil {
		old.persistMu.Unlock()
		t.Fatalf("创建接管会话: %v", err)
	}
	env.us.persistSessionLocked(uploadID, old)
	old.persistMu.Unlock()
	_ = fresh

	data, err := os.ReadFile(filepath.Join(env.us.SessionDir(uploadID), "session.json"))
	if err != nil {
		t.Fatalf("读取 session.json: %v", err)
	}
	var got ChunkedUploadSession
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("解析 session.json: %v", err)
	}
	if got.Filename != "new.bin" {
		t.Fatalf("session.json 被旧会话快照覆盖：filename=%q, want new.bin", got.Filename)
	}
}

// TestWriteSessionJSONIfCurrent_RejectsTakeoverAtCommit 钉住「快照拍完到 rename 之间」的
// 身份复核：旧会话快照即使已写好临时文件，最终 commit 也必须拒绝覆盖同 id 新会话。
func TestWriteSessionJSONIfCurrent_RejectsTakeoverAtCommit(t *testing.T) {
	t.Parallel()
	env := newChunkedTestEnv(t)
	const uploadID = "persist-commit-takeover-1"
	old, err := env.us.CreateSession(uploadID, "old.bin", 4, 4, 1, "old", 0)
	if err != nil {
		t.Fatalf("创建旧会话: %v", err)
	}
	snapshot := copySession(old)
	env.us.mu.Lock()
	delete(env.us.sessions, uploadID)
	env.us.mu.Unlock()
	if _, cerr := env.us.CreateSession(uploadID, "new.bin", 4, 4, 1, "new", 0); cerr != nil {
		t.Fatalf("创建接管会话: %v", cerr)
	}
	if werr := env.us.writeSessionJSONIfCurrent(snapshot, old); werr == nil {
		t.Fatal("旧会话快照的 commit 应被身份闸门拒绝")
	}
	data, err := os.ReadFile(filepath.Join(env.us.SessionDir(uploadID), "session.json"))
	if err != nil {
		t.Fatalf("读取 session.json: %v", err)
	}
	var got ChunkedUploadSession
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("解析 session.json: %v", err)
	}
	if got.Filename != "new.bin" {
		t.Fatalf("session.json 被旧快照覆盖：filename=%q, want new.bin", got.Filename)
	}
}

// TestPersistSessionLocked_RejectsTakeoverAtCommit 钉住异步 persistSession 的生产入口：
// 快照/临时文件已就绪后同 id 被接管，最终 commit 仍拒绝覆盖新会话。
func TestPersistSessionLocked_RejectsTakeoverAtCommit(t *testing.T) {
	t.Parallel()
	env := newChunkedTestEnv(t)
	const uploadID = "persist-async-commit-takeover-1"
	old, err := env.us.CreateSession(uploadID, "old.bin", 4, 4, 1, "old", 0)
	if err != nil {
		t.Fatalf("创建旧会话: %v", err)
	}
	env.us.mu.Lock()
	delete(env.us.sessions, uploadID)
	env.us.mu.Unlock()
	if _, cerr := env.us.CreateSession(uploadID, "new.bin", 4, 4, 1, "new", 0); cerr != nil {
		t.Fatalf("创建接管会话: %v", cerr)
	}
	old.persistMu.Lock()
	env.us.persistSessionLocked(uploadID, old)
	old.persistMu.Unlock()
	data, err := os.ReadFile(filepath.Join(env.us.SessionDir(uploadID), "session.json"))
	if err != nil {
		t.Fatalf("读取 session.json: %v", err)
	}
	var got ChunkedUploadSession
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("解析 session.json: %v", err)
	}
	if got.Filename != "new.bin" {
		t.Fatalf("session.json 被旧快照覆盖：filename=%q, want new.bin", got.Filename)
	}
}
