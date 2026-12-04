// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// chunked_outcome_test.go 钉住分块上传 complete 的成功语义可机器判定（与单次上传同一枚举）。
//
// 背景：`overwrote` 这个事实此前只用于覆盖写审计，响应里不暴露 ⇒ 客户端拿到的仍是
// 「文件合并并校验通过」这样一句对「新建」和「覆盖」都成立的文案。

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestChunkedComplete_OutcomeCreated 新文件 ⇒ outcome=created。
func TestChunkedComplete_OutcomeCreated(t *testing.T) {
	t.Parallel()
	env := newChunkedTestEnv(t)
	h := env.handlers(4)

	content := []byte("0123456789")
	fileCS := sha256Hex(content)
	const uploadID = "outcome-created-1"
	rec := env.doJSON(t, h, http.MethodPost, "/upload/init", h.UploadInit, map[string]any{
		"upload_id": uploadID, "filename": "c/new.bin", "total_size": len(content),
		"chunk_size": 4, "total_chunks": 3, "file_checksum": fileCS,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("init 状态=%d body=%s", rec.Code, rec.Body.String())
	}
	uploadChunksContract(t, h, uploadID, content)
	rec = env.doJSON(t, h, http.MethodPost, "/upload/complete", h.UploadComplete, map[string]any{"upload_id": uploadID})
	if rec.Code != http.StatusOK {
		t.Fatalf("complete 状态=%d body=%s", rec.Code, rec.Body.String())
	}
	var cr ChunkCompleteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cr); err != nil {
		t.Fatalf("解析 complete: %v", err)
	}
	if cr.Outcome != UploadOutcomeCreated {
		t.Fatalf("新文件 complete outcome=%q want %q", cr.Outcome, UploadOutcomeCreated)
	}
}

// TestChunkedComplete_OutcomeUnchangedOnRepeat 重复 complete（会话已完成）⇒ outcome=unchanged。
func TestChunkedComplete_OutcomeUnchangedOnRepeat(t *testing.T) {
	t.Parallel()
	env := newChunkedTestEnv(t)
	h := env.handlers(4)

	content := []byte("abcdefghij")
	fileCS := sha256Hex(content)
	const uploadID = "outcome-repeat-1"
	rec := env.doJSON(t, h, http.MethodPost, "/upload/init", h.UploadInit, map[string]any{
		"upload_id": uploadID, "filename": "c/repeat.bin", "total_size": len(content),
		"chunk_size": 4, "total_chunks": 3, "file_checksum": fileCS,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("init 状态=%d body=%s", rec.Code, rec.Body.String())
	}
	uploadChunksContract(t, h, uploadID, content)
	if rec = env.doJSON(t, h, http.MethodPost, "/upload/complete", h.UploadComplete, map[string]any{"upload_id": uploadID}); rec.Code != http.StatusOK {
		t.Fatalf("首次 complete 状态=%d body=%s", rec.Code, rec.Body.String())
	}
	// 第二次 complete：会话已完成 ⇒ 幂等分支，必须明确告知「没有重新合并」。
	rec = env.doJSON(t, h, http.MethodPost, "/upload/complete", h.UploadComplete, map[string]any{"upload_id": uploadID})
	if rec.Code != http.StatusOK {
		t.Fatalf("重复 complete 状态=%d body=%s", rec.Code, rec.Body.String())
	}
	var cr ChunkCompleteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cr); err != nil {
		t.Fatalf("解析 complete: %v", err)
	}
	if cr.Outcome != UploadOutcomeUnchanged {
		t.Fatalf("重复 complete outcome=%q want %q", cr.Outcome, UploadOutcomeUnchanged)
	}
}
