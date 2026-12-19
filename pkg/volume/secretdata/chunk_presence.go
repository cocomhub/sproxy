// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_presence.go：**写后「全块可见」断言**（2026-12-04）。
//
// 为什么需要：某卷 28 个文件各缺 **1** 个数据分块，证据链指向「meta 提交之后**块才消失**」
// （meta 覆盖整文件、缺失块索引散落、非尾截断；该卷 GC 关闭、无 erasure）——
// 而此前的写后校验只校验「写到的那份内容」（md5/block_list），**不校验 meta 里其余分块
// 是否都还在** ⇒ 单块消失可以完全静默，直到用户读取失败。
//
// 断言策略（刻意保守，避免误报）：
//   - **只在容器已存在时调用**（新建容器树有 5–10 分钟远端可见性延迟 ⇒ 立即断言必误报）；
//   - 列举**一次**容器即可比对全部分块名（成本 1 次 list，不是 N 次 stat）；
//   - 列举失败/不支持 ⇒ **跳过**（Debug）：无法判定 ≠ 缺失；
//   - 真的缺失 ⇒ Error 日志 + 登记 `blob_chunk_missing`（needs_human，不可自愈）；
//   - 断言**不改变调用方结果**（写已经提交成功；断言只负责「绝不静默」）。

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/sleepctx"
	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// assertChunksPresent 断言 meta 声明的分块（含 meta blob 自身）都能在容器列举里看到。
//
// container 必须是**已存在**的容器（调用方负责判断：本次写没有新建容器）。mm 为 nil 时跳过。
func (s *SecretdataFS) assertChunksPresent(ctx context.Context, rel, container, metaName string, mm *shardseal.Meta) {
	if s == nil || mm == nil || container == "" {
		return
	}
	if len(mm.Chunks) == 0 && metaName == "" {
		return
	}
	missing, err := s.missingChunksOnce(ctx, container, metaName, mm)
	if err != nil {
		// 无法判定（网络/限流/后端不支持）⇒ 跳过：断言只报「确认缺失」。
		slog.Debug("secretdata: 写后全块断言跳过（容器列举失败，无法判定）",
			"rel", rel, "container", container, "error", err)
		return
	}
	if len(missing) == 0 {
		return
	}
	// **疑似缺失 ⇒ 有界重试**（生产实测 2026-12-04）：容器**已存在**时列举仍可能看不到刚写的块
	// （上传可见性最终一致，实测「断言时缺、数分钟后在」）⇒ 立即报会刷 ERROR 并把 `blob_chunk_missing`
	// （needs_human，不可自愈）事项写进运维清单，掩盖真正丢失。
	// 正常路径（块可见）**零额外开销**；只有疑似缺失才付这几秒。
	for _, delay := range s.retryDelays() {
		if !sleepctx.Wait(ctx, delay) {
			return // 请求已取消：放弃断言（写本身已成功）
		}
		missing, err = s.missingChunksOnce(ctx, container, metaName, mm)
		if err != nil {
			slog.Debug("secretdata: 写后全块断言重试无法判定，放弃",
				"rel", rel, "container", container, "error", err)
			return
		}
		if len(missing) == 0 {
			return
		}
	}
	s.reportMissingChunks(rel, container, missing)
}

// reportMissingChunks 记录「写后确认缺失」：Error 日志 + `blob_chunk_missing` 事项（needs_human）。
//
// 为什么 retryable=false：分块缺失没有源就无法自愈，自动重试只会制造假进展；
// 交人工按事项清单重传（`tools/blob-restore/restore.py`）。
func (s *SecretdataFS) reportMissingChunks(rel, container string, missing []string) {
	samples := missing
	if len(samples) > 3 {
		samples = samples[:3]
	}
	slog.Error("secretdata: 写后断言发现分块缺失（写入已提交，但容器里找不到这些块）",
		"rel", rel, "container", container, "missing", len(missing),
		"samples", strings.Join(samples, ","))
	// retryable 随部署能力（同读路径）：配了自动修复 ⇒ 让引擎尝试自愈；否则 needs_human。
	s.reportStorageIssue(issueKindBlobChunkMissing, rel, truncateIssueDetail(
		"写入提交后容器列举确认缺失 "+itoa(len(missing))+" 个分块（该文件将不可读/不完整）；"+
			"分块缺失无法自愈，需从源重传或 `sclient volume repair-chunks`；样例: "+strings.Join(samples, ",")),
		s.opts.AutoRepairChunks)
}

// itoa 避免为单个数字引入 strconv 依赖（值域极小）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// assertEntryChunksPresent 是 commitLocked 的便捷入口：仅在**本次写没有新建容器**时断言
// （新建容器树存在 5–10 分钟可见性延迟 ⇒ 立即断言会把「还没可见」误报成「缺失」）。
func (s *SecretdataFS) assertEntryChunksPresent(ctx context.Context, wc writeCtx, e *metaEntry) {
	// **仅收敛档**：v1 随机档的 blob 名每次重写都不同，「按名核对」没有修复意义，
	// 且会给每次写都加一次容器列举（真机 windows 高并发写测试曾因此暴露 rename 竞态噪声）。
	if !s.convergent {
		return
	}
	if len(wc.created) > 0 {
		return
	}
	// 容器可能由**更早的失败写/并发写**创建（本次 wc.created 为空，但仍在可见性窗口内）——
	// 真机实测会因此把「还没可见」误报成缺块（t3.txt 案例）。窗口内跳过，交由周期审计复核。
	s.mu.RLock()
	inWindow := s.inContainerVisibilityWindow(wc.container)
	s.mu.RUnlock()
	if inWindow {
		slog.Debug("secretdata: 写后全块断言跳过（容器仍在远端可见性宽限期）", "container", wc.container)
		return
	}
	s.assertChunksPresent(ctx, wc.rel, e.dirSeg, e.metaName, e.meta)
}

// 编译期确认：断言用到的列举能力存在（防未来把 listInner 改名后静默失效）。
var _ = syncpkg.Entry{}

// retryDelays 返回本 FS 的复核退避（实例级注入优先；nil ⇒ 包级默认）。
func (s *SecretdataFS) retryDelays() []time.Duration {
	if s.presenceRetryDisabled {
		return nil
	}
	if len(s.presenceRetryDelays) > 0 {
		return s.presenceRetryDelays
	}
	return chunkPresenceRetryDelays
}

// chunkPresenceRetryDelays 是「疑似缺失」后的重试间隔（指数退避，总量 ≈7s）。
//
// 依据：生产实测某块在断言时刻不可见、数分钟后可见 ⇒ 需要一个短窗口让上传可见性收敛。
// 只在**已发现疑似缺失**时生效，正常写入零开销。
var chunkPresenceRetryDelays = []time.Duration{2 * time.Second, 5 * time.Second}

// missingChunksOnce 列举一次容器并返回缺失的分块名（含 meta blob）。
func (s *SecretdataFS) missingChunksOnce(ctx context.Context, container, metaName string, mm *shardseal.Meta) ([]string, error) {
	entries, err := s.listInner(ctx, container)
	if err != nil {
		return nil, err
	}
	have := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		if !e.IsDir {
			have[e.Name] = struct{}{}
		}
	}
	missing := make([]string, 0, 4)
	for _, ch := range mm.Chunks {
		if ch.FileName == "" {
			continue
		}
		if _, ok := have[ch.FileName]; !ok {
			missing = append(missing, ch.FileName)
		}
	}
	if metaName != "" {
		if _, ok := have[metaName]; !ok {
			missing = append(missing, metaName)
		}
	}
	return missing, nil
}
