// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/client"
)

// FileStat 是单个文件的传输统计明细。
type FileStat struct {
	Path    string  `json:"path"`
	Bytes   int64   `json:"bytes"`
	Elapsed float64 `json:"elapsed_sec"`
	Rate    float64 `json:"rate_bps"`
	// Outcome 是服务端给出的上传成功语义（created/replaced/unchanged）；
	// 下载/服务端任务无此语义 ⇒ 省略（脚本解析零破坏）。
	Outcome string `json:"outcome,omitempty"`
	// Remote 是**远端路径**（两侧都填）：脚本对账（"这个远端文件传/下了吗"）应统一用它，
	// 而不是 `path`（`path` 在 upload 是远端、在 download 是本地 —— 历史语义，保持不变）。
	Remote string `json:"remote,omitempty"`
}

// TransferStats 汇总一次 upload/download/cloud-download 命令的传输统计。
// 供 --json 脚本解析与表格统计行展示。
type TransferStats struct {
	// FileCount 是传输的文件数。
	FileCount int `json:"file_count"`
	// Skipped 是 `--skip-existing` 下因目标已存在而跳过的文件数（不计入 FileCount/失败）。
	Skipped int `json:"skipped,omitempty"`
	// SkippedFiles 是被跳过的**具体文件**（脚本可据此审计「哪些没传/没下」）。
	// 只记路径，不重复计入 Files（`Files` 只含真正传输过的条目）。
	SkippedFiles []string `json:"skipped_files,omitempty"`
	// TotalBytes 是所有文件传输的总字节数。
	TotalBytes int64 `json:"total_bytes"`
	// Elapsed 是整个命令的总耗时（秒）。
	Elapsed float64 `json:"elapsed_sec"`
	// AvgRate 是平均速率（B/s，Elapsed=0 时为 0）。
	AvgRate float64 `json:"avg_rate_bps"`
	// Files 是逐文件明细。
	Files []FileStat `json:"files"`
	// ChunkSuccessRate 是分块传输的成功率（0-100，仅分块传输且数据可得时非 nil）。
	// 普通上传/下载为 nil（字段省略，脚本解析者零破坏）。
	ChunkSuccessRate *float64 `json:"chunk_success_rate,omitempty"`
	// ServerSideTask 标记服务端任务（cloud-download）：本地无传输速率，速率展示 N/A。
	ServerSideTask bool `json:"server_side_task,omitempty"`
	// Requests 是服务端任务的请求/任务数（cloud-download 提交数）。
	Requests int `json:"requests,omitempty"`

	// mu 保护并发写入（`upload/download --jobs>1` 时多个 worker 同时 AddFile）。
	mu sync.Mutex
	// started 记录命令开始时间（内部用，不入 JSON）。
	started time.Time
	// accElapsed 累加各文件实测耗时（内部用，AvgRate 基准；不入 JSON）。
	accElapsed time.Duration
}

// NewTransferStats 创建传输统计收集器，并记录命令开始时间。
func NewTransferStats() *TransferStats {
	return &TransferStats{started: time.Now()}
}

// AddFile 追加一个文件的传输明细（bytes 与 elapsed 由调用方实测提供）。
func (s *TransferStats) AddFile(path string, bytes int64, elapsed time.Duration) {
	s.AddFileWithOutcome(path, bytes, elapsed, "")
}

// AddFileWithOutcome 与 AddFile 相同，额外记录服务端的上传结果语义（created/replaced/unchanged）：
// `unchanged` 表示内容已存在（零传输），是用户最想确认的「秒传」信号。
func (s *TransferStats) AddFileWithOutcome(path string, bytes int64, elapsed time.Duration, outcome string) {
	s.AddFileDetail(path, "", bytes, elapsed, outcome)
}

// AddFileDetail 记录一条传输明细（`remote` 为空 ⇒ JSON 省略该字段）。
func (s *TransferStats) AddFileDetail(path, remote string, bytes int64, elapsed time.Duration, outcome string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	secs := elapsed.Seconds()
	rate := 0.0
	if secs > 0 && bytes > 0 {
		rate = float64(bytes) / secs
	}
	s.Files = append(s.Files, FileStat{Path: path, Bytes: bytes, Elapsed: secs, Rate: rate, Outcome: outcome, Remote: remote})
	s.TotalBytes += bytes
	s.accElapsed += elapsed
}

// SetChunkSuccessRate 设置分块传输成功率（totalChunks<=0 时忽略，保持 nil）。
func (s *TransferStats) SetChunkSuccessRate(totalChunks, failedChunks int) {
	if totalChunks <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ok := max(totalChunks-failedChunks, 0)
	rate := float64(ok) * 100 / float64(totalChunks)
	s.ChunkSuccessRate = &rate
}

// Finalize 在命令结束时汇总（补齐 FileCount/Elapsed/AvgRate）。
// AvgRate 基于各文件实测耗时累加（accElapsed）而非墙钟——测试可注入确定耗时；
// 墙钟 Elapsed 仅用于命令总耗时展示。
func (s *TransferStats) Finalize() {
	s.mu.Lock()
	defer s.mu.Unlock()
	// **按路径稳定排序**（2026-12-11）：`--jobs` 并发下 Files 是完成顺序（不确定）
	// ⇒ `--json` 的 files 数组每次不同，脚本/diff 不可复现。排序后输出与并发度无关。
	sort.SliceStable(s.Files, func(i, j int) bool { return s.Files[i].Path < s.Files[j].Path })
	// `skipped_files` 同理：并发下是完成顺序（不确定）⇒ 排序后 `--json` 可复现（脚本/diff 友好）。
	slices.Sort(s.SkippedFiles)
	s.FileCount = len(s.Files)
	s.Elapsed = time.Since(s.started).Seconds()
	acc := s.accElapsed.Seconds()
	if acc > 0 && s.TotalBytes > 0 {
		s.AvgRate = float64(s.TotalBytes) / acc
	}
}

// FormatLine 生成表格模式的一行统计摘要。
func (s *TransferStats) FormatLine() string {
	if s.ServerSideTask {
		// 服务端任务：不假装本地有传输速率（任务在服务端跑）。
		return fmt.Sprintf("耗时 %.1fs | 速率 N/A | 任务 %d 个 | 服务端任务",
			s.Elapsed, s.Requests)
	}
	line := fmt.Sprintf("耗时 %.1fs | 速率 %s/s | 文件 %d",
		s.Elapsed, client.FormatByte(s.AvgRate), s.FileCount)
	if s.Skipped > 0 {
		line += fmt.Sprintf(" | 跳过 %d", s.Skipped)
	}
	if n := s.unchangedCount(); n > 0 {
		line += fmt.Sprintf(" | 秒传 %d", n)
	}
	if s.ChunkSuccessRate != nil {
		line += fmt.Sprintf(" | 分块成功率 %.1f%%", *s.ChunkSuccessRate)
	}
	return line
}

// AddSkipped 记录一个被跳过的文件（`--skip-existing`）。
func (s *TransferStats) AddSkipped(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Skipped++
	s.SkippedFiles = append(s.SkippedFiles, path)
}

// unchangedCount 统计「内容已存在、零传输」的文件数（服务端 outcome=unchanged）。
func (s *TransferStats) unchangedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, f := range s.Files {
		if f.Outcome == client.UploadOutcomeUnchanged {
			n++
		}
	}
	return n
}

// outcomeLabel 把服务端上传语义翻成用户可读的中文括注（未知/空 ⇒ 空串，不打印噪声）。
func outcomeLabel(outcome string) string {
	switch outcome {
	case client.UploadOutcomeCreated:
		return "（新建）"
	case client.UploadOutcomeReplaced:
		return "（覆盖旧文件）"
	case client.UploadOutcomeUnchanged:
		return "（内容已存在，零传输）"
	default:
		return ""
	}
}
