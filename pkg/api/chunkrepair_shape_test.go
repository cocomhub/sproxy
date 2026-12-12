// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

// chunkrepair_shape_test.go 钉住 `ChunkRepairRequest` 的**逐字节线上形状**。
//
// 为什么要字节级断言：该结构此前在 SDK 与服务端**各定义一份**（7 字段），tag 已漂移
// （客户端 `source_url`/`backup_dir` 带 `omitempty`，服务端不带）。收敛后只剩一份定义，
// 但「哪些字段默认不出现在线上」仍是契约 —— 一旦有人加/去掉 omitempty，服务端与
// 第三方客户端的解析行为都可能变化（例如把「未提供 backup_dir」变成 `"backup_dir":""`）。

import (
	"encoding/json"
	"testing"
)

// TestChunkRepairRequest_ZeroValueShape：零值只输出 3 个必现字段，可选字段全部消失。
func TestChunkRepairRequest_ZeroValueShape(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(ChunkRepairRequest{})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"path":"","source":"","dry_run":false}`
	if string(b) != want {
		t.Fatalf("零值形状 = %s，want %s", b, want)
	}
}

// TestChunkRepairRequest_FullShape：全部字段给出时键名与顺序固定（服务端按 json 解码，
// 但 e2e/前端快照依赖稳定键名）。
func TestChunkRepairRequest_FullShape(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(ChunkRepairRequest{
		Path:           "jav/a.mkv",
		Source:         "/tmp/a.mkv",
		FromVolumeCopy: true,
		FromParity:     true,
		SourceURL:      "https://example.com/a.mkv",
		BackupDir:      "/backup",
		DryRun:         true,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"path":"jav/a.mkv","source":"/tmp/a.mkv","from_volume_copy":true,` +
		`"from_parity":true,"source_url":"https://example.com/a.mkv","backup_dir":"/backup","dry_run":true}`
	if string(b) != want {
		t.Fatalf("完整形状 = %s，want %s", b, want)
	}
}

// TestChunkRepairRequest_DecodesOptionalAbsent：可选字段缺失可解码为零值
// （服务端按「未提供」处理 ⇒ 拒绝无备份的修复，而不是 panic/静默放行）。
func TestChunkRepairRequest_DecodesOptionalAbsent(t *testing.T) {
	t.Parallel()
	var req ChunkRepairRequest
	if err := json.Unmarshal([]byte(`{"path":"p","source":"s"}`), &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if req.BackupDir != "" || req.SourceURL != "" || req.FromParity || req.FromVolumeCopy || req.DryRun {
		t.Fatalf("缺失字段必须为零值: %+v", req)
	}
}
