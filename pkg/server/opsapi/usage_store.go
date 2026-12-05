// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package opsapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// usage_store.go 是计量报告（roadmap 11.10-⑩）P1 的 UsageStore 纯逻辑层：
// per-owner 周期用量聚合（日/月桶），供配额审计/成本分摊导出（片 2 handler 接线）。
//
// 设计（对齐设计文档 docs/archive/2026-09-24-usage-report.md 片 1）：
//   - RecordUsage(owner, kind, n) 按记录时刻累加进对应「日桶」（key = YYYY-MM-DD）；
//   - 内存环只保留最近 UsageRingRetention 个日桶（跨日/跨月轮转即建新桶 + 弹最旧）；
//   - 周期落盘：Flush 把当月全部日桶序列化为 <persistDir>/<owner>/<YYYY-MM>.json
//     （tmp + Rename 原子写，格式 = {days: {"2026-09-01": {kind: n}}}）；
//   - 载入恢复：NewUsageStore 扫描 <persistDir>/<owner>/<YYYY-MM>.json 恢复各月日桶；
//   - Summary(owner, from, to) 对日期闭区间 [from, to] 跨日/跨月求和（端点语义，
//     报告语义：无数据返回空结果而非 404）；
//   - 落盘失败仅记 Warn——计量是观测面，内存仍可读，绝不阻塞业务（与 audit/share
//     落盘同一「尽力而为」纪律）。
//
// 文件命名契约（片 2 装配依赖）：月快照 = <persistDir>/<owner>/<YYYY-MM>.json，
// 日桶 key = "YYYY-MM-DD"，kind 名如 upload_bytes / download_bytes / requests。

// UsageDay 是某个 owner 在某日的全部 kind 累计（kind → 字节/次数）。
type UsageDay map[string]int64

// UsageMonthFile 是月快照的落盘格式（JSON）。
type UsageMonthFile struct {
	Month string              `json:"month"` // YYYY-MM
	Days  map[string]UsageDay `json:"days"`  // YYYY-MM-DD → {kind: n}
}

// UsageStore 是 per-owner 周期用量聚合存储（内存环 + 周期落盘，thread-safe）。
type UsageStore struct {
	mu sync.RWMutex
	// root 是**默认卷的卷句柄**（nil = 纯内存形态：测试/未装配，不落盘）。
	// 落盘位置 = rootfs.RelJoin(rel, owner)/<YYYY-MM>.json，由卷自己决定是否加密——使用方
	// 不理解「是否加密卷」（非加密卷 = 普通读写；加密卷 = 卷内透明加解密），
	// 同时经 Root 天然继承封印判定（封装卷占用区间写入恒拒）。
	root *storage.Root
	// rel 是台账在 default 卷内的相对目录（生产 = "meta/usage"；测试可为 ""）。
	rel    string
	logger *slog.Logger
	// days: owner → 按日期升序的日桶序列（环，最近 UsageRingRetention 个）。
	// 跨日记录自动追加新日桶；超窗弹最旧。月边界不特殊处理——日桶天然按月分组，
	// Flush/载入以月为文件粒度。
	days map[string][]UsageDayEntry
	// dayIndex: owner → 已建日桶的日期 key（与 days[owner] 等长同序）。
	dayIndex map[string][]string
}

// UsageDayEntry 是环内单个日桶（date = "YYYY-MM-DD"）。
type UsageDayEntry struct {
	Date  string
	Kinds UsageDay
}

// UsageRingRetention 是内存环保留的日桶窗口（约 92 天，跨 3 个自然月）。
// 超过窗口的最旧日桶被弹出（内存有界；历史完整数据以月快照落盘为准）。
const UsageRingRetention = 92

// maxUsageSnapshotBytes 是月快照读取上界（防注入超大 JSON 的 OOM；月快照是
// 「天 × kind」小体量，4MiB 已远超正常形态）。超限 = 视为损坏 → 跳过该文件。
const maxUsageSnapshotBytes = 4 << 20

// NewUsageStore 创建 UsageStore。root 为 nil = 纯内存形态（不落盘不载入）；
// 非 nil 时扫描 rootfs.RelJoin(rel, *) 下的 <YYYY-MM>.json 恢复各 owner 各月日桶（缺失 = 空历史）。
func NewUsageStore(root *storage.Root, rel string, logger *slog.Logger) *UsageStore {
	if logger == nil {
		logger = slog.Default()
	}
	s := &UsageStore{
		root:     root,
		rel:      rootfs.RelDir(rel),
		logger:   logger,
		days:     make(map[string][]UsageDayEntry),
		dayIndex: make(map[string][]string),
	}
	if root != nil {
		s.load()
	}
	return s
}

// load 扫描持久化目录恢复历史日桶（启动恢复；目录不存在视为空历史）。
// 只载入最近 UsageRingRetention 个日桶（防历史目录巨大导致内存暴涨）。
func (s *UsageStore) load() {
	ownerDirs, err := s.root.ReadDir(s.rel)
	if err != nil {
		if !os.IsNotExist(err) {
			s.logger.Warn("用量持久化目录读取失败，跳过恢复", "dir", s.rel, "error", err.Error())
		}
		return
	}
	for _, od := range ownerDirs {
		if !od.IsDir() {
			continue
		}
		s.loadOwner(od.Name())
	}
}

// loadOwner 恢复单个 owner 目录下的月快照文件（目录读取失败视为空历史）。
func (s *UsageStore) loadOwner(owner string) {
	monthFiles, ferr := s.root.ReadDir(rootfs.RelJoin(s.rel, owner))
	if ferr != nil {
		return
	}
	for _, mf := range monthFiles {
		if mf.IsDir() || !strings.HasSuffix(mf.Name(), ".json") {
			continue
		}
		s.loadMonthFile(owner, mf.Name())
	}
}

// loadMonthFile 载入单个 owner 月快照（读取/解析失败跳过并告警；成功把该月各日桶入环）。
func (s *UsageStore) loadMonthFile(owner, fileName string) {
	var file UsageMonthFile
	rc, rerr := rootfs.OpenUserVisibleRead(s.root, rootfs.RelJoin(s.rel, owner)+"/"+fileName)
	if rerr != nil {
		s.logger.Warn("用量月快照读取失败，跳过", "owner", owner, "file", fileName, "error", rerr.Error())
		return
	}
	data, rdErr := io.ReadAll(io.LimitReader(rc, maxUsageSnapshotBytes+1))
	_ = rc.Close()
	if rdErr != nil || len(data) > maxUsageSnapshotBytes {
		s.logger.Warn("用量月快照读取失败，跳过", "owner", owner, "file", fileName, "error", rdErr)
		return
	}
	if uerr := json.Unmarshal(data, &file); uerr != nil {
		s.logger.Warn("用量月快照解析失败，跳过", "owner", owner, "file", fileName, "error", uerr.Error())
		return
	}
	dates := make([]string, 0, len(file.Days))
	for d := range file.Days {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	for _, d := range dates {
		s.appendDayLocked(owner, UsageDayEntry{Date: d, Kinds: file.Days[d]})
	}
}

// appendDayLocked 把日桶追加进 owner 的环（保持按日期升序），超窗弹最旧。
// 调用方须已持 s.mu（load 与载入路径用）。
func (s *UsageStore) appendDayLocked(owner string, entry UsageDayEntry) {
	s.days[owner] = append(s.days[owner], entry)
	s.dayIndex[owner] = append(s.dayIndex[owner], entry.Date)
	if len(s.days[owner]) > UsageRingRetention {
		s.days[owner] = s.days[owner][1:]
		s.dayIndex[owner] = s.dayIndex[owner][1:]
	}
}

// findDayLocked 返回 owner 环内日期为 date 的日桶下标（不存在返回 -1）。
// 调用方须已持 s.mu（RLock 亦可——不修改结构）。
func (s *UsageStore) findDayLocked(owner, date string) int {
	idx := s.dayIndex[owner]
	for pos, i := range slices.Backward(idx) {
		if i == date {
			return pos
		}
	}
	return -1
}

// RecordUsage 按当前时间记录 owner 的一次用量（kind = upload_bytes 等，n 字节/次数）。
// 线程安全；跨日自动建新日桶（日轮转），月边界无特殊逻辑（日桶按月分组落盘）。
func (s *UsageStore) RecordUsage(owner, kind string, n int64) {
	s.RecordUsageAt(owner, kind, n, time.Now())
}

// RecordUsageAt 按指定时间记录（测试/回放友好；生产路径 = RecordUsage 当前时间）。
// 语义：同日累计进同一日桶；跨日建新日桶并弹最旧（内存环窗口）。
func (s *UsageStore) RecordUsageAt(owner, kind string, n int64, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	date := at.Format(timeLayoutDate)
	if i := s.findDayLocked(owner, date); i >= 0 {
		s.days[owner][i].Kinds[kind] += n
		return
	}
	s.appendDayLocked(owner, UsageDayEntry{
		Date:  date,
		Kinds: UsageDay{kind: n},
	})
}

// Daily 返回 owner 在指定日（"YYYY-MM-DD"）的 kind 累计快照；无数据返回空 map。
func (s *UsageStore) Daily(owner, date string) UsageDay {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if i := s.findDayLocked(owner, date); i >= 0 {
		out := make(UsageDay, len(s.days[owner][i].Kinds))
		maps.Copy(out, s.days[owner][i].Kinds)
		return out
	}
	return UsageDay{}
}

// UsageSummary 是 Summary 的聚合结果（端点语义：无数据返回空结果而非错误）。
type UsageSummary struct {
	Owner string   `json:"owner"`
	From  string   `json:"from"` // YYYY-MM-DD（含）
	To    string   `json:"to"`   // YYYY-MM-DD（含）
	Days  int      `json:"days"`
	Kinds UsageDay `json:"kinds"` // 跨日/跨月求和
}

// Summary 对 [from, to] 闭区间跨日/跨月求和（owner 全部 kind）。
// from > to 或日期非法返回空结果（报告语义，非 400——校验归 handler 层）。
func (s *UsageStore) Summary(owner, from, to string) UsageSummary {
	sum := UsageSummary{Owner: owner, From: from, To: to, Kinds: UsageDay{}}
	fromT, ferr := time.Parse(timeLayoutDate, from)
	toT, terr := time.Parse(timeLayoutDate, to)
	if ferr != nil || terr != nil || fromT.After(toT) {
		return sum
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := 0; i < len(s.days[owner]); i++ {
		d, perr := time.Parse(timeLayoutDate, s.days[owner][i].Date)
		if perr != nil {
			continue
		}
		if d.Before(fromT) || d.After(toT) {
			continue
		}
		sum.Days++
		for k, v := range s.days[owner][i].Kinds {
			sum.Kinds[k] += v
		}
	}
	return sum
}

// Flush 把内存环中全部日桶按 owner/月分组原子落盘为
// <persistDir>/<owner>/<YYYY-MM>.json（tmp + Rename）。
// 未装配持久化目录（persistDir 空）= no-op。落盘失败返回错误（调用方记 Warn，
// 内存仍可读，绝不阻断业务）。
func (s *UsageStore) Flush() error {
	if s.root == nil {
		return nil
	}
	s.mu.RLock()
	// 按 owner 分组：owner → month → {date: kinds}（快照副本，锁外落盘）。
	grouped := s.groupDaysLocked()
	s.mu.RUnlock()

	for owner, months := range grouped {
		for month, days := range months {
			if err := s.writeMonthSnapshot(owner, month, days); err != nil {
				return err
			}
		}
	}
	return nil
}

// groupDaysLocked 把内存环按 owner/月分组为落盘快照副本（调用方须已持 s.mu RLock）。
func (s *UsageStore) groupDaysLocked() map[string]map[string]map[string]UsageDay {
	grouped := make(map[string]map[string]map[string]UsageDay)
	for owner, entries := range s.days {
		for _, e := range entries {
			month := e.Date[:7] // "YYYY-MM-DD" → "YYYY-MM"
			if grouped[owner] == nil {
				grouped[owner] = make(map[string]map[string]UsageDay)
			}
			if grouped[owner][month] == nil {
				grouped[owner][month] = make(map[string]UsageDay)
			}
			grouped[owner][month][e.Date] = cloneUsageDay(e.Kinds)
		}
	}
	return grouped
}

// writeMonthSnapshot 原子写单个月快照（tmp + Rename；Windows 语义：Rename 覆盖
// 已存在目标——与 share/credentials 落盘同款）。
func (s *UsageStore) writeMonthSnapshot(owner, month string, days map[string]UsageDay) error {
	data, err := json.Marshal(UsageMonthFile{Month: month, Days: days})
	if err != nil {
		return err
	}
	dirRel := rootfs.RelJoin(s.rel, owner)
	if err := rootfs.EnsureDir(s.root, dirRel, 0o755); err != nil {
		return err
	}
	rel := dirRel + "/" + month + ".json"
	tmpRel := rel + ".tmp"
	// 经卷句柄写（卷决定是否加密）+ tmp→rename 原子替换。
	w, werr := rootfs.WriteUserVisible(s.root, tmpRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if werr != nil {
		return werr
	}
	if _, cerr := w.Write(data); cerr != nil {
		_ = w.Close()
		_ = s.root.Remove(tmpRel) // 失败清理临时文件（尽力而为）
		return cerr
	}
	if cerr := w.Close(); cerr != nil {
		_ = s.root.Remove(tmpRel)
		return cerr
	}
	if rerr := s.root.AtomicRename(tmpRel, rel); rerr != nil {
		_ = s.root.Remove(tmpRel)
		return rerr
	}
	return nil
}

// cloneUsageDay 深拷贝日桶（并发快照安全）。
func cloneUsageDay(in UsageDay) UsageDay {
	out := make(UsageDay, len(in))
	maps.Copy(out, in)
	return out
}

// UsageCSVEscape 转义 CSV 字段：含逗号/引号/换行的字段加引号包裹，
// 字段内引号翻倍（RFC 4180）。
func UsageCSVEscape(field string) string {
	if !strings.ContainsAny(field, ",\"\n\r") {
		return field
	}
	return `"` + strings.ReplaceAll(strings.ReplaceAll(field, `"`, `""`), "\r\n", "\n") + `"`
}

// timeLayoutDate 是用量按天分片文件名的日期格式（与装配层 errors.go 的 timeLayoutDate 同值；
// 本域自带一份是因为 usage_store 随本包下放后**不得**反向依赖 pkg/server，R6）。
const timeLayoutDate = "2006-01-02"
