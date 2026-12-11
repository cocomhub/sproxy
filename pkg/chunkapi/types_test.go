// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package chunkapi_test

import (
	"encoding/json"
	"testing"

	"github.com/cocomhub/sproxy/pkg/chunkapi"
)

// TestWireShape 钉住分块上传三个契约的线上形状。这些字段是**服务端解析 / SDK 构造 /
// JS 消费**三方共用的唯一事实源，改动必须显式面对本断言。
func TestWireShape(t *testing.T) {
	t.Parallel()

	init, err := json.Marshal(chunkapi.ChunkedInitRequest{
		UploadID: "u1", Filename: "a.bin", TotalSize: 8, ChunkSize: 4, TotalChunks: 2,
		FileChecksum: "sha256:aa", FileModTime: 1700000000000000000,
		Volume: "v1", MetaExtra: map[string]any{"k": "v"},
	})
	if err != nil {
		t.Fatalf("marshal init: %v", err)
	}
	const wantInit = `{"upload_id":"u1","filename":"a.bin","total_size":8,"chunk_size":4,"total_chunks":2,` +
		`"file_checksum":"sha256:aa","file_mod_time":1700000000000000000,"volume":"v1","meta_extra":{"k":"v"}}`
	if string(init) != wantInit {
		t.Fatalf("ChunkedInitRequest 形状漂移：\n got=%s\nwant=%s", init, wantInit)
	}

	done, _ := json.Marshal(chunkapi.ChunkedCompleteRequest{UploadID: "u1"})
	if string(done) != `{"upload_id":"u1"}` {
		t.Fatalf("ChunkedCompleteRequest 形状 = %s", done)
	}

	st, _ := json.Marshal(chunkapi.ChunkStatusResponse{
		Success: true, UploadID: "u1", ReceivedCount: 1, TotalChunks: 2,
		MissingChunks: []int{1}, Stage: "encrypt", EncryptDone: 4, EncryptTotal: 8,
	})
	const wantST = `{"success":true,"upload_id":"u1","received_count":1,"total_chunks":2,` +
		`"missing_chunks":[1],"stage":"encrypt","encrypt_done":4,"encrypt_total":8}`
	if string(st) != wantST {
		t.Fatalf("ChunkStatusResponse 形状漂移：\n got=%s\nwant=%s", st, wantST)
	}
	// 零值：全部 omitempty（含 completed=false）⇒ 只有 success 出现。
	z, _ := json.Marshal(chunkapi.ChunkStatusResponse{})
	if string(z) != `{"success":false}` {
		t.Fatalf("零值 ChunkStatusResponse = %s（其余字段必须 omitempty）", z)
	}
}
