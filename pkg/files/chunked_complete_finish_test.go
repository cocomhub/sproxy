// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import "testing"

// TestRecordCompleteMetadata_FinishesSessionWhenMetadataTargetInvalid 钉住：本地 rename 已
// 成功后，即便元数据落点解析失败（这里用非法文件名触发 UserRel 失败），会话也必须被标记
// Completed。否则客户端重试 complete 会因临时文件已 rename 而永久失败，只能等 TTL/重启。
func TestRecordCompleteMetadata_FinishesSessionWhenMetadataTargetInvalid(t *testing.T) {
	t.Parallel()
	env := newChunkedTestEnv(t)
	svc := env.handlers(4)
	const uploadID = "finish-invalid-meta-1"
	session, err := env.us.CreateSession(uploadID, "../escape.bin", 4, 4, 1, "deadbeef", 0)
	if err != nil {
		t.Fatalf("创建会话失败: %v", err)
	}
	svc.recordCompleteMetadata("alice", uploadID, session, "deadbeef")
	got := env.us.GetSession(uploadID)
	if got == nil {
		t.Fatal("会话不应消失")
	}
	if !got.Completed {
		t.Fatal("rename 已完成时，元数据解析失败不应让会话停留在未完成态")
	}
}
