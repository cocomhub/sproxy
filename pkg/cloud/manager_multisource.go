// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloud

import (
	"fmt"
	"slices"

	"github.com/cocomhub/sproxy/internal/hashx"
	"github.com/cocomhub/sproxy/pkg/downloader"
)

// verifyExpectedChecksum 在**转存之前**校验产物 checksum 是否等于期望值（2026-11-21）。
//
// 为什么（成功率关键）：修复场景要求"重下内容必须与原内容逐字节一致"，否则修完仍是坏文件，
// 而既有完整性管道只判断"下载器自报 vs 语义校验"，无法表达调用方的**期望值**。
// 空 `ExpectedChecksum` = 不额外校验（零回归）。
// 语义（2026-11-24 修正）：调用方给了期望值 **就必须校验**——
// 下载器未提供 checksum 时**本地补算**（sha256 流式读 destPath），仍拿不到则判失败（fail-closed）。
// 早期实现"无 checksum 即跳过"是 fail-open：实测用错误期望值提交的探针任务被误判 completed ✗。
func (m *CloudDownloadManager) verifyExpectedChecksum(task *CloudTask, result *downloaderResultView, destPath string) error {
	if task == nil {
		return nil
	}
	m.mu.RLock()
	want := task.ExpectedChecksum
	m.mu.RUnlock()
	if want == "" {
		return nil // 未指定期望值：沿用既有完整性管道（零回归）
	}
	got := ""
	if result != nil {
		got = result.Checksum
	}
	if got == "" && destPath != "" {
		sum, err := hashx.SHA256File(destPath)
		if err != nil {
			return fmt.Errorf("内容校验失败：无法计算产物 checksum（期望 %s）: %w", want, err)
		}
		got = sum
	}
	if got == "" {
		return fmt.Errorf("内容校验失败：期望 %s，但产物 checksum 不可得（拒绝放行）", want)
	}
	if got == want {
		return nil
	}
	return fmt.Errorf("内容校验失败：期望 checksum %s，实际 %s（将按 content_mismatch 换源重试）", want, got)
}

// normalizeTaskSourceList 把「主源 + 备选」归一为**完整源列表**（主源固定 index 0，
// 其余按输入顺序去重追加）。约定：FallbackSources 与 SourceIndex 配套（index 指向当前源）。
// 内部调用方常传含主源的全量列表，HTTP/CLI 入口只传追加的 fallback_urls —— 两种输入都
// 归一为全量，避免只传一个备选时 len=1 使 rotateSourceLocked 恒失败、或传两个备选时
// next=1 跳过第一个备选。
func normalizeTaskSourceList(primary string, extra []string) []string {
	out := make([]string, 0, len(extra)+1)
	seen := make(map[string]struct{}, len(extra)+1)
	add := func(u string) {
		if u == "" {
			return
		}
		if _, ok := seen[u]; ok {
			return
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	add(primary)
	for _, u := range extra {
		add(u)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// rotateSourceLocked 在重试前轮换来源（调用方持 m.mu）。
//
// 触发条件（设计 §3.4）：上一次失败归类属于**源类问题**（unreachable/throttled）或内容不一致，
// 且还有备选源。轮换后把 `SourceIndex` 前移并写回 URL；`Diagnostics.Attempts` 归零（新源重新计数），
// 但保留 `LastErrorClass` 供观测。
//
// 返回 true 表示发生了轮换（调用方应持久化任务后再 resume）。
func (t *CloudTask) rotateSourceLocked() bool {
	if len(t.FallbackSources) == 0 || t.Diagnostics == nil {
		return false
	}
	switch t.Diagnostics.LastErrorClass {
	case ErrClassSourceUnreachable, ErrClassThrottled, ErrClassContentMismatch:
	default:
		return false
	}
	next := t.SourceIndex + 1
	if next >= len(t.FallbackSources) {
		return false
	}
	t.SourceIndex = next
	t.URL = t.FallbackSources[next]
	t.Diagnostics.Attempts = 0
	return true
}

// downloaderResultView 是校验所需的最小视图（避免本文件依赖完整 downloader.Result 结构）。
type downloaderResultView struct {
	Checksum string
}

// resultViewOf 把下载器结果映射为校验视图（nil 安全）。
func resultViewOf(r *downloader.Result) *downloaderResultView {
	if r == nil {
		return nil
	}
	return &downloaderResultView{Checksum: r.Checksum}
}

// sha256FileHex 流式计算文件 sha256（不整文件入内存）。

// forceRotateSourceLocked 强制轮换到下一个备选源（**人工**动作，不看失败归类）。
// 与 rotateSourceLocked 的区别：后者只对源类失败自动触发；本函数由用户显式选择「换源重试」。
// 返回是否发生轮换（调用方持 m.mu）。
func (t *CloudTask) forceRotateSourceLocked() bool {
	next := t.SourceIndex + 1
	if next >= len(t.FallbackSources) {
		return false
	}
	t.SourceIndex = next
	t.URL = t.FallbackSources[next]
	if t.Diagnostics != nil {
		t.Diagnostics.Attempts = 0
	}
	return true
}

// adoptURL 采用新的源 URL（人工换链接重试）：新 URL 置为当前源，旧 URL 与既有备选源
// 依次排到后面，`SourceIndex` 归零（此后 rotate_source 可回到旧源）。
//
// 断点保留由调用方（retry_download 语义）保证；内容正确性由下载器的 GCID/期望校验兜底
// （不一致 ⇒ 现有的 content_mismatch 换源/重置路径处理）。
func (t *CloudTask) adoptURL(newURL string) {
	if newURL == "" || newURL == t.URL {
		return
	}
	list := []string{newURL}
	for _, u := range t.FallbackSources {
		if u != "" && u != newURL {
			list = append(list, u)
		}
	}
	if t.URL != "" && t.URL != newURL {
		found := slices.Contains(list, t.URL)
		if !found {
			list = append(list, t.URL)
		}
	}
	t.FallbackSources = list
	t.SourceIndex = 0
	t.URL = newURL
	if t.Diagnostics != nil {
		t.Diagnostics.Attempts = 0 // 新源重新计数
	}
}
