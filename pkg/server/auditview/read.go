// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package auditview

// read.go 是审计读路径的**唯一实现**（列表 / 导出 / 冷段区间读共用）：
// 热段（Journal）+ 冷段（已归档段）归并、按需倒序 + limit、降级原因输出。

import (
	"context"
	"slices"
	"time"

	"github.com/cocomhub/sproxy/pkg/audit"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// Response 是 GET /api/audit 的响应体。
// Events 按时间倒序（最新在前）；Total 为本次返回条数（经 limit 截断后的实际条数）。
type Response struct {
	Events []audit.AuditEvent `json:"events"`
	Total  int                `json:"total"`
	// Partial 表示**历史不完整**（读面契约 2026-12-04）：热段或冷段读取失败被跳过。
	// 审计尤其危险 —— 少一段历史会被当成「当时没发生」。
	Partial bool `json:"partial,omitempty"`
	// PartialReasons 是具体原因（用户可读）。
	PartialReasons []string `json:"partial_reasons,omitempty"`
	// Truncated 表示**本次结果被 limit 截断**（更早的历史还有，继续缩小 since/加大 limit 可取）。
	Truncated bool `json:"truncated,omitempty"`
	// UploadSummary 仅当按 action=upload 查询上传记录时给出。
	UploadSummary *audit.UploadAuditSummary `json:"upload_summary,omitempty"`
}

// FilterFromQuery 把 query 参数映射为统一过滤条件（唯一映射点，两端点共用）。
//   - action：**以 "." 结尾 ⇒ 前缀族**（如 "ai." 命中 "ai.summarize"），否则精确相等；
//   - actor / mesh：精确相等；
//   - timeKey 指定时间参数名（列表 since / 导出 after_ts）。
//
// 返回 (filter, ok)：时间解析失败 ⇒ ok=false（调用方回 400）。
func FilterFromQuery(q map[string][]string, timeKey string) (audit.EntryFilter, bool) {
	get := func(k string) string {
		if v, ok := q[k]; ok && len(v) > 0 {
			return v[0]
		}
		return ""
	}
	f := audit.EntryFilter{
		Action: get("action"), Actor: get("actor"), Mesh: get("mesh"),
		// 卷维度（评审 R13）：此前 Entry.Volume 未接线且过滤器无该维度。
		Volume: get("volume"),
	}
	if s := get(timeKey); s != "" {
		ts, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return f, false
		}
		f.Since = ts
	}
	return f, true
}

// ReadEvents 是读面的**唯一实现**：优先全量落盘历史（合规段族），未装配则回落内存索引。
//   - newestFirst=true（列表）：按时间倒序并应用 limit；
//   - newestFirst=false（导出）：按时间正序全量（供 collector 顺序回放）。
//
// 返回 (events, degraded)：degraded 非空表示**本次读到的历史不完整**（热段或冷段读取失败被跳过）。
// 调用方（/api/audit）必须据此标 partial —— 否则「读不到」与「没有这些事件」无法区分
// （读面契约，2026-12-04；审计尤其危险：少一段历史会被当成「当时没发生」）。
func (s *Service) ReadEvents(ctx context.Context, f audit.EntryFilter, limit int, newestFirst bool) ([]audit.AuditEvent, []string) {
	if s.journal() != nil {
		return s.readFromJournal(ctx, f, limit, newestFirst)
	}
	if svc := s.auditService(); svc != nil {
		lf := f
		if newestFirst {
			lf.Limit = limit
		}
		es := svc.Recent(lf) // 索引最新在前
		if !newestFirst {
			slices.Reverse(es)
		}
		return audit.EventsFromEntries(es), nil
	}
	return []audit.AuditEvent{}, nil
}

// readFromJournal 读**全量历史**：热段（Journal） **+** 冷段（已归档段），按需倒序 + limit。
//
// 冷段经 `audit.QueryCold` 读取（`pkg/sync.FS` + `RangeReader`/流式 ⇒ 远端/加密卷同样适用、
// 按需不整文件下载 ✓）；两段历史都是**升序**（冷 = 更旧，热 = 更新）⇒ 这里做一次归并，
// 使「在线热段」与「已归档冷段」共用**同一读取入口**（导出与查询不各写一套 ✗）。
func (s *Service) readFromJournal(ctx context.Context, f audit.EntryFilter, limit int, newestFirst bool) ([]audit.AuditEvent, []string) {
	hot, degraded := s.readHot(ctx, f, limit, newestFirst)
	// 最新优先且热段已够数 ⇒ 更旧的冷段不可能进入结果 ⇒ 跳过（按需，不做无效 IO ✓）。
	skippable := newestFirst && limit > 0 && len(hot) >= limit
	var cold []audit.Entry
	if !skippable {
		var coldDegraded []string
		cold, coldDegraded = s.readCold(ctx, f, limit, len(hot), newestFirst)
		degraded = append(degraded, coldDegraded...)
	}
	return audit.EventsFromEntries(mergeHotCold(cold, hot, limit, newestFirst)), degraded
}

// readHot 读热段：最新优先走 `ReadTail`（新段优先、收满即停），否则 `ReadContext`（锁外解析）。
func (s *Service) readHot(ctx context.Context, f audit.EntryFilter, limit int, newestFirst bool) ([]audit.Entry, []string) {
	var (
		es  []audit.Entry
		err error
	)
	if newestFirst && limit > 0 {
		es, err = s.journal().ReadTail(ctx, f, limit)
	} else {
		es, err = s.journal().ReadContext(ctx, f)
	}
	if err != nil {
		s.warn("审计热段读取失败（忽略热段继续冷段）", err)
		return nil, []string{"热段（journal）读取失败，最近事件可能缺失"}
	}
	return es, nil
}

// readCold 读冷段，并把**剩余预算**下推（0 = 不设限，用于导出/正序全量）。
func (s *Service) readCold(ctx context.Context, f audit.EntryFilter, limit, hotLen int, newestFirst bool) ([]audit.Entry, []string) {
	coldFS := s.coldFS()
	if coldFS == nil {
		return nil, nil
	}
	var cache *audit.ColdMetaCache
	if svc := s.auditService(); svc != nil {
		cache = svc.ColdMetaCache()
	}
	return ReadColdFrom(ctx, coldFS, f, ColdRead{Limit: limit, HotLen: hotLen, NewestFirst: newestFirst, Cache: cache}, s.warn)
}

// coldRead 收敛冷段读取参数（S107：避免继续加函数参数）。
type ColdRead struct {
	// Limit 是总条目预算（0 = 不设限，用于导出/正序全量）。
	Limit int
	// HotLen 是热段已返回的条数（用于把剩余预算下推给冷段）。
	HotLen int
	// NewestFirst 决定读法（true ⇒ 尾读；false ⇒ 最旧优先扫描）。
	NewestFirst bool
	// Cache 是冷段元数据缓存（可空）。
	Cache *audit.ColdMetaCache
}

// ReadColdFrom 是读冷段的**可注入内核**（fs + warn 作参数 ⇒ 失败路径可确定性单测）。
func ReadColdFrom(ctx context.Context, coldFS syncpkg.FS, f audit.EntryFilter, o ColdRead, warn func(string, error)) ([]audit.Entry, []string) {
	budget := 0
	if o.Limit > 0 && o.Limit-o.HotLen > 0 {
		budget = o.Limit - o.HotLen
	}
	// 方向决定读法（评审 R13 正确性 + 有界性）：
	//   · newest-first + limit ⇒ **尾读**。`QueryCold` 逐段**从头**读且「收满即停」⇒ 最新段条目数
	//     超过预算时返回该段**最旧**的 N 条（最新条目被截掉）⇒ 结果集错误；
	//   · 其余（升序导出/不限量）⇒ 最旧优先扫描。
	if o.NewestFirst {
		es, err := audit.ReadTailColdCached(ctx, coldFS, []string{""}, f, budget, o.Cache)
		if err != nil {
			warn("审计冷段尾读失败（忽略冷段继续）", err)
			return nil, []string{"冷段（归档）读取失败，更早的历史可能缺失"}
		}
		return es, nil
	}
	es, err := audit.QueryColdCached(ctx, coldFS, []string{""}, f, budget, o.Cache)
	if err != nil {
		warn("审计冷段读取失败（忽略冷段继续）", err)
		return nil, []string{"冷段（归档）读取失败，更早的历史可能缺失"}
	}
	return es, nil
}

// mergeHotCold 归并热/冷（冷更旧）+ 倒序 + 截断。
func mergeHotCold(cold, hot []audit.Entry, limit int, newestFirst bool) []audit.Entry {
	merged := make([]audit.Entry, 0, len(cold)+len(hot))
	merged = append(merged, cold...)
	merged = append(merged, hot...)
	if newestFirst {
		slices.Reverse(merged)
	}
	if limit > 0 && len(merged) > limit {
		merged = merged[:limit]
	}
	return merged
}
