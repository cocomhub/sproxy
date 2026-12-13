// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// TestReportError_MergesPartialStats 锁定 `--json` 部分失败时**错误对象里带 stats**：
// 脚本一次就能拿到「成功哪些 + 为什么失败」，不必解析 stderr。
func TestReportError_MergesPartialStats(t *testing.T) {
	t.Parallel()
	st := NewTransferStats()
	st.AddFileDetail("/l/a.bin", "dir/a.bin", 4, time.Millisecond, "")
	st.Finalize()
	setPartialStats(st)

	var out, errOut bytes.Buffer
	reportError(errors.New("批量下载：1/2 个文件失败"), true, true, &out, &errOut)
	if errOut.Len() != 0 {
		t.Fatalf("reported=true 不应再打 stderr：%q", errOut.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("stdout 必须是单个 JSON 文档：%v（%q）", err, out.String())
	}
	if doc["success"] != false || doc["error"] == nil {
		t.Fatalf("错误对象字段不符：%v", doc)
	}
	statsDoc, ok := doc["stats"].(map[string]any)
	if !ok {
		t.Fatalf("应合并 stats：%v", doc)
	}
	if statsDoc["file_count"].(float64) != 1 {
		t.Fatalf("stats.file_count 不符：%v", statsDoc)
	}
	// **取走即清空**：下一次错误输出不应重复带上上一轮的 stats。
	if takePartialStats() != nil {
		t.Fatal("stats 应已被取走")
	}
	var out2 bytes.Buffer
	reportError(errors.New("x"), true, true, &out2, &errOut)
	var doc2 map[string]any
	if err := json.Unmarshal(out2.Bytes(), &doc2); err != nil {
		t.Fatalf("第二个文档：%v", err)
	}
	if _, has := doc2["stats"]; has {
		t.Fatalf("不应重复带 stats：%v", doc2)
	}
}

// TestReportError_TextModeUnaffected 锁定文本模式行为不变（错误照常写 stderr）。
func TestReportError_TextModeUnaffected(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	reportError(errors.New("boom"), false, false, &out, &errOut)
	if out.Len() != 0 {
		t.Fatalf("文本模式 stdout 不应有输出：%q", out.String())
	}
	if !bytes.Contains(errOut.Bytes(), []byte("sclient: boom")) {
		t.Fatalf("stderr 应有错误行：%q", errOut.String())
	}
}
