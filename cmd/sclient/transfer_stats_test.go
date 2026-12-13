// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/client"
)

// TestTransferStats_AddFileAndFinalize 验证文件明细累加 + 平均速率汇总。
func TestTransferStats_AddFileAndFinalize(t *testing.T) {
	t.Parallel()
	s := NewTransferStats()
	s.AddFile("a.txt", 100, time.Second)
	s.AddFile("b.txt", 50, 500*time.Millisecond)
	s.Finalize()

	if s.FileCount != 2 {
		t.Fatalf("FileCount = %d, want 2", s.FileCount)
	}
	if s.TotalBytes != 150 {
		t.Fatalf("TotalBytes = %d, want 150", s.TotalBytes)
	}
	// 平均速率 = 150 B / 1.5s = 100 B/s
	if s.AvgRate != 100 {
		t.Fatalf("AvgRate = %v, want 100", s.AvgRate)
	}
	if len(s.Files) != 2 {
		t.Fatalf("Files 长度 = %d, want 2", len(s.Files))
	}
	if s.Files[0].Rate != 100 {
		t.Fatalf("Files[0].Rate = %v, want 100", s.Files[0].Rate)
	}
	if s.Files[1].Rate != 100 {
		t.Fatalf("Files[1].Rate = %v, want 100", s.Files[1].Rate)
	}
}

// TestTransferStats_ZeroElapsed 验证零耗时文件不除零（rate/avg 均为 0）。
func TestTransferStats_ZeroElapsed(t *testing.T) {
	t.Parallel()
	s := NewTransferStats()
	s.AddFile("instant.txt", 10, 0)
	s.Finalize()

	if s.AvgRate != 0 {
		t.Fatalf("零耗时 AvgRate = %v, want 0（不除零）", s.AvgRate)
	}
	if s.Files[0].Rate != 0 {
		t.Fatalf("零耗时 Files[0].Rate = %v, want 0", s.Files[0].Rate)
	}
}

// TestTransferStats_ZeroBytes 验证 0 字节文件速率为 0。
func TestTransferStats_ZeroBytes(t *testing.T) {
	t.Parallel()
	s := NewTransferStats()
	s.AddFile("empty.txt", 0, time.Second)
	s.Finalize()

	if s.AvgRate != 0 {
		t.Fatalf("0 字节 AvgRate = %v, want 0", s.AvgRate)
	}
	if s.TotalBytes != 0 {
		t.Fatalf("TotalBytes = %d, want 0", s.TotalBytes)
	}
	if s.Files[0].Rate != 0 {
		t.Fatalf("0 字节 Files[0].Rate = %v, want 0", s.Files[0].Rate)
	}
}

// TestTransferStats_SetChunkSuccessRate 验证分块成功率计算（全成功/部分失败/无效输入）。
func TestTransferStats_SetChunkSuccessRate(t *testing.T) {
	t.Parallel()

	s := NewTransferStats()
	s.SetChunkSuccessRate(4, 0)
	if s.ChunkSuccessRate == nil || *s.ChunkSuccessRate != 100 {
		t.Fatalf("全成功成功率 = %v, want 100", s.ChunkSuccessRate)
	}

	s2 := NewTransferStats()
	s2.SetChunkSuccessRate(4, 1)
	if s2.ChunkSuccessRate == nil || *s2.ChunkSuccessRate != 75 {
		t.Fatalf("3/4 成功率 = %v, want 75", s2.ChunkSuccessRate)
	}

	s3 := NewTransferStats()
	s3.SetChunkSuccessRate(0, 0)
	if s3.ChunkSuccessRate != nil {
		t.Fatalf("totalChunks=0 应保持 nil, got %v", s3.ChunkSuccessRate)
	}
}

// TestTransferStats_FormatLine 验证表格统计行内容（分块成功率段/非分块省略/服务端任务）。
func TestTransferStats_FormatLine(t *testing.T) {
	t.Parallel()

	s := NewTransferStats()
	s.AddFile("a.txt", 1024*1024, time.Second)
	s.SetChunkSuccessRate(4, 0)
	s.Finalize()
	line := s.FormatLine()
	for _, want := range []string{"耗时", "速率", "文件 1", "分块成功率 100.0%"} {
		if !strings.Contains(line, want) {
			t.Fatalf("统计行缺 %q: %s", want, line)
		}
	}

	// 非分块：不出现成功率段
	s2 := NewTransferStats()
	s2.AddFile("b.txt", 10, time.Second)
	s2.Finalize()
	if strings.Contains(s2.FormatLine(), "分块成功率") {
		t.Fatalf("非分块不应含成功率段: %s", s2.FormatLine())
	}

	// 服务端任务：速率 N/A + 任务数
	s3 := NewTransferStats()
	s3.ServerSideTask = true
	s3.Requests = 3
	s3.AddFile("cloud-download", 0, 2*time.Second)
	s3.Finalize()
	line3 := s3.FormatLine()
	for _, want := range []string{"N/A", "任务 3 个", "服务端任务"} {
		if !strings.Contains(line3, want) {
			t.Fatalf("服务端任务行缺 %q: %s", want, line3)
		}
	}
}

// TestTransferStats_JSON 验证 JSON 输出字段（脚本可解析契约）。
func TestTransferStats_JSON(t *testing.T) {
	t.Parallel()
	s := NewTransferStats()
	s.AddFile("a.txt", 100, time.Second)
	s.Finalize()

	// **结构体序列化是唯一事实源**（`JSONFormatter.PrintTransferStats` 就是 `Encode(stats)`）：
	// 字段名由 struct tag 决定，不再维护第二份手写 map（历史漂移：手写 map 有 `elapsed_ns`，
	// 生产实际输出的是 `elapsed_sec`）。
	raw, merr := json.Marshal(s)
	if merr != nil {
		t.Fatalf("marshal: %v", merr)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("stats JSON 解析失败: %v", err)
	}
	for _, k := range []string{"file_count", "total_bytes", "elapsed_sec", "avg_rate_bps", "files"} {
		if _, ok := decoded[k]; !ok {
			t.Fatalf("JSON 缺字段 %q: %s", k, raw)
		}
	}
	files, ok := decoded["files"].([]any)
	if !ok || len(files) != 1 {
		t.Fatalf("files 应为 1 条明细, got %v", decoded["files"])
	}
}

// TestTransferStats_ConcurrentAddFile 并发写入统计（upload/download --jobs>1）必须安全且不丢条目。
func TestTransferStats_ConcurrentAddFile(t *testing.T) {
	t.Parallel()
	s := NewTransferStats()
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s.AddFile(fmt.Sprintf("f%d", i), 10, time.Millisecond)
		}(i)
	}
	wg.Wait()
	s.Finalize()
	if s.FileCount != 32 {
		t.Fatalf("并发 AddFile 应保留 32 条，实得 %d", s.FileCount)
	}
	if s.TotalBytes != 320 {
		t.Fatalf("字节总数应为 320，实得 %d", s.TotalBytes)
	}
}

// TestTransferStats_FinalizeSortsByPath 锁定统计输出**稳定顺序**（2026-12-11）：
// `--jobs` 并发下 AddFile 是完成顺序（不确定）⇒ `--json` 的 files 数组此前每次不同。
func TestTransferStats_FinalizeSortsByPath(t *testing.T) {
	t.Parallel()
	st := NewTransferStats()
	for _, p := range []string{"c.txt", "a.txt", "b.txt"} {
		st.AddFile(p, 1, time.Millisecond)
	}
	st.Finalize()
	want := []string{"a.txt", "b.txt", "c.txt"}
	for i, w := range want {
		if st.Files[i].Path != w {
			t.Fatalf("顺序不符：%v", st.Files)
		}
	}
	// 重复 Finalize 顺序不变（elapsed 会变，只断顺序）。
	st.Finalize()
	for i, w := range want {
		if st.Files[i].Path != w {
			t.Fatalf("重复 Finalize 后顺序变化：%v", st.Files)
		}
	}
}

// TestTransferStats_Skipped 锁定 `--skip-existing` 的统计口径：
// 跳过数单独计数，文本行追加「跳过 N」，JSON 带 `skipped` 字段。
func TestTransferStats_Skipped(t *testing.T) {
	t.Parallel()
	st := NewTransferStats()
	st.AddFile("a.txt", 10, time.Millisecond)
	st.AddSkipped("b.txt")
	st.AddSkipped("c.txt")
	st.Finalize()
	line := st.FormatLine()
	if !strings.Contains(line, "跳过 2") || !strings.Contains(line, "文件 1") {
		t.Fatalf("文本统计不符：%s", line)
	}
	var doc map[string]any
	if rawC, err := json.Marshal(st); err != nil {
		t.Fatalf("marshal: %v", err)
	} else if err := json.Unmarshal(rawC, &doc); err != nil {
		t.Fatalf("JSON: %v", err)
	}
	if doc["skipped"].(float64) != 2 || doc["file_count"].(float64) != 1 {
		t.Fatalf("JSON 统计不符：%v", doc)
	}
}

// TestTransferStats_StructJSONTags 锁定 `PrintTransferStats`（**结构体序列化**）的字段名：
// `FileCount` 必须 `file_count`、`Skipped` 必须 `skipped`。
//
// 回归（2026-12-11）：`Skipped` 误写成 `json:"file_count"` ⇒ 与 FileCount 撞名，
// `--json` 里既没有 `skipped`、`file_count` 的值也被覆盖。
func TestTransferStats_StructJSONTags(t *testing.T) {
	t.Parallel()
	st := NewTransferStats()
	st.AddFile("a.txt", 1, time.Millisecond)
	st.AddSkipped("b.txt")
	st.Finalize()
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if doc["file_count"].(float64) != 1 {
		t.Fatalf("file_count 应为已传输文件数 1：%v", doc["file_count"])
	}
	if doc["skipped"].(float64) != 1 {
		t.Fatalf("skipped 应为 1：%v", doc["skipped"])
	}
}

// TestOutcomeLabel 锁定上传结果语义的用户可读括注（未知/空 ⇒ 空串，不打印噪声）。
func TestOutcomeLabel(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		client.UploadOutcomeCreated:   "（新建）",
		client.UploadOutcomeReplaced:  "（覆盖旧文件）",
		client.UploadOutcomeUnchanged: "（内容已存在，零传输）",
		"":                            "",
		"other":                       "",
	}
	for in, want := range cases {
		if got := outcomeLabel(in); got != want {
			t.Fatalf("outcomeLabel(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// TestTransferStats_UnchangedCount 锁定「秒传」统计：outcome=unchanged 的文件单独计数，
// 文本行追加「| 秒传 N」，JSON 的 files[].outcome 保留原值。
func TestTransferStats_UnchangedCount(t *testing.T) {
	t.Parallel()
	st := NewTransferStats()
	st.AddFileWithOutcome("new.bin", 10, time.Millisecond, client.UploadOutcomeCreated)
	st.AddFileWithOutcome("same.bin", 10, time.Millisecond, client.UploadOutcomeUnchanged)
	st.AddFileWithOutcome("same2.bin", 10, time.Millisecond, client.UploadOutcomeUnchanged)
	st.Finalize()
	if n := st.unchangedCount(); n != 2 {
		t.Fatalf("秒传数应为 2：%d", n)
	}
	if line := st.FormatLine(); !strings.Contains(line, "秒传 2") || !strings.Contains(line, "文件 3") {
		t.Fatalf("统计行缺秒传：%s", line)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var doc struct {
		Files []FileStat `json:"files"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(doc.Files) != 3 || doc.Files[1].Outcome != client.UploadOutcomeUnchanged {
		t.Fatalf("files[].outcome 应保留：%+v", doc.Files)
	}
}

// TestTransferStats_SkippedFiles 锁定跳过的**具体文件清单**（脚本审计「哪些没传/没下」）。
func TestTransferStats_SkippedFiles(t *testing.T) {
	t.Parallel()
	st := NewTransferStats()
	st.AddFile("ok.bin", 4, time.Millisecond)
	st.AddSkipped("b.bin")
	st.AddSkipped("a.bin") // 乱序登记：Finalize 后必须稳定排序
	st.Finalize()
	if st.Skipped != 2 || len(st.SkippedFiles) != 2 {
		t.Fatalf("跳过计数/清单不符：%d %v", st.Skipped, st.SkippedFiles)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var doc struct {
		SkippedFiles []string   `json:"skipped_files"`
		Files        []FileStat `json:"files"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(doc.SkippedFiles) != 2 || doc.SkippedFiles[0] != "a.bin" || doc.SkippedFiles[1] != "b.bin" {
		t.Fatalf("skipped_files 应按路径稳定排序：%v", doc.SkippedFiles)
	}
	// 跳过的文件**不**进 files[]（files 只含真正传输的条目）。
	if len(doc.Files) != 1 || doc.Files[0].Path != "ok.bin" {
		t.Fatalf("files 不应含跳过项：%+v", doc.Files)
	}
}

// TestFileStat_RemoteField 锁定 `files[].remote`：**两侧都填远端路径**，脚本对账统一用它。
//
// 背景：`path` 的历史语义不一致（upload=远端、download=本地）⇒ 脚本要分命令处理。
// `remote` 是增量字段（`path` 语义不变，零破坏）。
func TestFileStat_RemoteField(t *testing.T) {
	t.Parallel()
	st := NewTransferStats()
	st.AddFileDetail("/local/a.bin", "dir/a.bin", 4, time.Millisecond, "")
	st.Finalize()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var doc struct {
		Files []FileStat `json:"files"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(doc.Files) != 1 || doc.Files[0].Remote != "dir/a.bin" || doc.Files[0].Path != "/local/a.bin" {
		t.Fatalf("remote/path 不符：%+v", doc.Files)
	}
	// 未提供 remote ⇒ JSON 省略（零破坏）。
	st2 := NewTransferStats()
	st2.AddFile("x.bin", 1, time.Millisecond)
	st2.Finalize()
	raw2, _ := json.Marshal(st2)
	if strings.Contains(string(raw2), `"remote"`) {
		t.Fatalf("未提供 remote 时应省略：%s", raw2)
	}
}
