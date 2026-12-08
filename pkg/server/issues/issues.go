// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package issues 是「**待处理事项**」的登记、重试与人工接入机制（server 作用域）。
//
// 为什么需要它：运行期会出现一些**引擎无法自主决策**的存储/传输残留，例如
//   - `dir_meta_ambiguous`：同一容器内有两个目录 meta（改名/移动时旧 meta 删除失败）；
//   - `container_not_indexed`：dir-meta 的 dir_id 不在索引中（移动后索引未重建）；
//   - 旧目录 meta 清理失败、上传失败、转存失败……
//
// 这些情况此前**只写一条 WARN 日志** ⇒ 运维无从感知、也无从重试，问题会长期潜伏。
// 本包把它们**持久化为可查询事项**，并提供：
//  1. **可自动重试**（带退避，有界）⇒ 最终成功（用户要求「最终必须成功」）；
//  2. **不可自主决策的** ⇒ 标 `needs_human`，**不自动重试**，等待人工接入
//     （用户要求「无法自主决策的残留必须能人工感知」）；
//  3. 重试达上限 ⇒ **转人工**（而不是无限重试或静默放弃）；
//  4. 全部事项可经 API/Web UI 查看（含**详细失败原因**）并可人工标记已解决。
//
// 设计约束：时间经 `Options.Clock` 注入（测试可并行、不依赖真实时钟）；存储经 `Store` 注入
// （测试用 `NewMemStore`，生产用文件存储）——**不使用包级可变状态**。
package issues

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// Kind 是事项类型（稳定字符串，供 API/UI 筛选）。
type Kind string

const (
	// KindDirMetaAmbiguous 同一容器内多个目录 meta（异常布局）——**需人工仲裁**（不自动删）。
	KindDirMetaAmbiguous Kind = "dir_meta_ambiguous"
	// KindDirMetaCleanupFailed 改名/移动后旧目录 meta 删除失败——**可自动重试**。
	KindDirMetaCleanupFailed Kind = "dir_meta_cleanup_failed"
	// KindBlobCleanupFailed 删旧 blob 失败（打标换 meta / 改名删源 meta / 删除文件删分块 /
	// dedup 归零与淘汰 / 回滚清理）——**可自动重试**（删指定路径直到成功）。
	//
	// 为什么单独建 Kind（用户裁定 2026-12-04「彻底杜绝孤儿」）：这些路径此前是
	// `_ = inner.Delete(...)` 静默丢弃，而回收依赖 `GCInterval`（**默认 0 = 禁用**）⇒
	// 只要没人配 `gc_interval`，孤儿就永久累积（远程卷直接吃网盘配额）。
	// `Path` = **卷内 blob 路径**（`container/name`），执行器按卷原生 FS 删除该路径。
	KindBlobCleanupFailed Kind = "blob_cleanup_failed"
	// KindContainerNotIndexed dir-meta 的 dir_id 不在索引中（索引未重建）——**可自动重试**。
	KindContainerNotIndexed Kind = "container_not_indexed"
	// KindUploadFailed 上传/转存失败——**可自动重试**。
	KindUploadFailed Kind = "upload_failed"
	// KindBlobMD5Unconverged 内容已确认在云端（`block_list` 逐块对账通过）但远端 md5 尚未权威
	// ——**可自动重试**：连续上传 2 次（命中秒传触发刷新）→ 退避（默认 5min）后再对账；
	// 达上限转人工。
	//
	// 登记约定：`Volume` = 卷名；**`Path` = 卷内相对路径（rel）** —— 取 rel 而非随机副本路径，
	// 是为让事项 ID（Kind+Volume+Path 派生）**稳定**，同文件重复上报自动合并为一条。
	// 上传时保留的本地副本由执行器按 (volume, rel) 反查（见 cmd/sproxy/blob_reconcile_wiring.go）。
	KindBlobMD5Unconverged Kind = "blob_md5_unconverged"
	// KindBlobMissingUnattributed 表示「缺失分块但**无法归因到文件**」（所属容器不在索引）。
	// 仍属数据缺失，但无法生成可操作事项 ⇒ 单独登记，指引先 `volume refresh` 重建索引。
	KindBlobMissingUnattributed Kind = "blob_missing_unattributed"
	// KindBlobParityMissing 表示**校验(parity)段**缺失：数据仍可读，但该文件失去「丢 1 块可自愈」
	// 的能力（docs/secret-volume.md §3.7.1 缺口②：不能让人以为还有冗余）。
	KindBlobParityMissing Kind = "blob_parity_missing"
	// KindBlobStrayMeta 表示审计发现**索引里没有归属**的存活 meta（历史残留/索引漏登记）。
	//
	// 为什么单独成 kind：这类 meta 引用的块缺失**不能**算到某个活文件头上（否则制造假缺失），
	// 但它本身又是需要清理的垃圾（占空间、误导审计）⇒ 必须**可见且可处置**，而不是只在报告里
	// 留一个数字（真机 2026-12-08：`stray_metas=1` 无任何入口，运维根本看不到）。
	KindBlobStrayMeta Kind = "blob_stray_meta"
	// KindBlobPendingVerify 块已由后端写入调用返回成功，但**远端可见性在写窗口内未收敛**
	// （百度新目录树 Stat 延迟 5–10 分钟，见 docs/external-dependencies.md §7.8）——
	// **可自动重试**：按 (卷, owner) 重新巡检；仍不可见 ⇒ 退避重试；达上限转人工。
	//
	// 为什么必须有执行器（2026-11-17 实测缺口）：此前该类型**只登记不重试** ⇒ 若块实际未落盘
	// （远端 31066），写入仍报成功，直到**读取时**才 500 ✗。有执行器后：重试可自愈（延迟收敛），
	// 真丢块则**达上限转人工**（绝不静默）。
	//
	// 登记约定：`Volume`=卷名、**`Path`=卷内 rel**（稳定，重复上报合并为一条）。
	KindBlobPendingVerify Kind = "blob_pending_verify"
	// KindBlobReadFailed **读取时**发现存储数据不可解密/不可读（缓存失效并回源重试后仍失败）
	// ——**不可自动重试**，直接 `needs_human`。
	//
	// 为什么需要（2026-12-04 真实数据）：WSL 部署实例 3 天日志里
	// `打开文件失败 … 解密 blocklet 失败: message authentication failed` 出现 **138 次**，
	// 「已失效该对象缓存，回源重试一次」之后**仍然失败** ⇒ 文件永久不可读，而当时**只有一行
	// ERROR 日志**：用户在 `/api/issues` 看不到、也无收敛路径（与 `blob_pending_verify` 的
	// 「绝不静默」纪律冲突）。
	//
	// 为什么 retryable=false：MAC 校验失败是**确定性**的——磁盘上的密文/密钥不匹配，重试必然
	// 复现同一结果（自动重试只会制造假进展）。修复只能**从源重传**（本地副本可由上传清单 /
	// blob 对账记录定位）。
	//
	// 登记约定：`Volume`=卷名、**`Path`=卷内 rel**（稳定 ⇒ 同一文件重复读取只累加 Occurrences）。
	KindBlobReadFailed Kind = "blob_read_failed"
	// KindVolumeMetaUndecryptable **卷级**：卷非空，但**所有**容器的目录 meta 都无法解密
	// （错密钥 / 密文损坏）——该卷**所有读取都会失败**，直接 `needs_human`。
	//
	// 为什么需要（2026-12-04 真实数据）：WSL 部署实例 3 天日志里该状态出现 **64 次**，
	// 并由它派生 70+ 条「范围读取失败」。此前只有一行 ERROR：用户只看到「下载 500」，
	// 运维只能翻日志才知道根因是密钥不一致。
	//
	// 登记约定：`Path` **留空**（卷级，每卷一条；不随文件数膨胀）；`Detail` 写容器数与处置建议。
	KindVolumeMetaUndecryptable Kind = "volume_meta_undecryptable"
	// KindBlobChunkMissing **数据分块缺失**：存活 meta 引用的数据分块在盘上不存在
	// （元数据审计 `meta-audit` 的 `missing_chunks` 信号）——文件**不可读/不完整**，直接 `needs_human`。
	//
	// 为什么需要（2026-12-04 真机）：某卷审计报 `missing_chunks=28`（28 个文件），但结果只在
	// 手动 CLI/HTTP 响应里 ⇒ `/api/issues` 看不到「哪些文件需要重传」，运维得自己翻 audit JSON。
	//
	// 为什么 retryable=false：分块缺失无法自愈（没有源就没有数据），修复只能**从源重传**；
	// 自动重试只会制造假进展。
	//
	// 登记约定：`Path`=**逻辑文件 rel**（来自审计的 `missing_owners`，稳定去重）。
	KindBlobChunkMissing Kind = "blob_chunk_missing"
	// KindDirContainerDuplicate 同一逻辑目录存在**多个容器**（历史随机命名遗留的重复容器）——
	// 保留权威容器，其余**数据保留但未挂载**；直接 `needs_human`。
	//
	// 为什么需要（2026-12-04 部署实测）：某实例每次启动打 **363 条** WARN（363 个目录各多出
	// 1 个容器），但只有日志 ⇒ 运维看不到「哪些目录有影子容器」，而落选容器里可能有权威容器
	// 不存在的内容（未挂载 = 用户看不到）。登记事项后可在 `/api/issues` 按目录逐条核对/导出。
	//
	// 为什么 retryable=false：清理必须人工比对（导出/对比后再删），自动重试无意义、自动删除
	// 有数据风险。
	//
	// 登记约定：`Path` = **逻辑目录 rel**（稳定 ⇒ 同一目录重复上报合并为一条）。
	KindDirContainerDuplicate Kind = "dir_container_duplicate"
	// KindCloudDownloadFailed 云端下载任务失败（源不可达/限流/内容不一致等）——**可自动重试**。
	//
	// 为什么需要（2026-11-21 实测）：任务失败后仅留一条日志，且默认 1h 即被清理 ⇒
	// 用户「看不到、也无从重试」。接入事项中心后：按**错误类别**退避重试
	// （source_unreachable/throttled 退避；content_mismatch 换源；disk_full/auth 直接转人工），
	// 达上限转 needs_human，绝不静默放弃。
	//
	// 登记约定：`Volume`=转存目标卷、`Path`=转存目标 rel（稳定 ⇒ 同目标重复上报合并为一条）；
	// `Detail` 写任务 ID、源 URL、错误类别与原文。
	KindCloudDownloadFailed Kind = "cloud_download_failed"
	// KindOther 其它（兜底，登记时必须写明确 Detail）。
	KindOther Kind = "other"
)

// Status 是事项状态。
type Status string

const (
	// StatusOpen 待处理（可自动重试）。
	StatusOpen Status = "open"
	// StatusRetrying 正在重试（执行器已接手）。
	StatusRetrying Status = "retrying"
	// StatusResolved 已解决（自动成功或人工处理完成）。
	StatusResolved Status = "resolved"
	// StatusNeedsHuman 需人工接入（引擎无法自主决策，或自动重试已达上限）。
	StatusNeedsHuman Status = "needs_human"
)

// Item 是一条待处理事项。
//
// **Detail 与 LastError 是人工判断的核心依据**：登记方必须写明「发生了什么、为什么引擎不能
// 自己决定、人工需要做什么」——只写"失败"是不够的（用户明确要求"提供详细失败原因便于人工接入"）。
type Item struct {
	ID        string    `json:"id"`   // 稳定 ID（Kind+Volume+Path 派生，同事项重复登记合并）
	Kind      Kind      `json:"kind"` // 类型
	Volume    string    `json:"volume"`
	Path      string    `json:"path"`   // 卷内路径/容器路径（定位用）
	Detail    string    `json:"detail"` // **详细说明**（发生什么 + 为何不能自动决策 + 人工怎么办）
	Source    string    `json:"source"` // 发现来源（如 "startup-scan" / "rename" / "upload"）
	Status    Status    `json:"status"`
	Attempts  int       `json:"attempts"`   // 已自动重试次数
	FirstSeen time.Time `json:"first_seen"` // 首次发现
	LastSeen  time.Time `json:"last_seen"`  // 最近发现
	// Occurrences 是同一事项被重复发现的次数（>1 说明问题持续存在）。
	Occurrences int64 `json:"occurrences"`
	// Retryable=false ⇒ 引擎无法自主决策 ⇒ 直接 needs_human（不自动重试）。
	Retryable   bool      `json:"retryable"`
	NextRetryAt time.Time `json:"next_retry_at"`
	LastError   string    `json:"last_error,omitempty"`
	ResolvedAt  time.Time `json:"resolved_at"`
	Resolution  string    `json:"resolution,omitempty"` // 解决说明（自动/人工，审计用）
}

// RetryFunc 是某类事项的自动重试执行器（返回 nil 表示已解决）。
type RetryFunc func(ctx context.Context, it Item) error

// RetryResult 是一次重试轮次的统计。
type RetryResult struct {
	Ran       int
	Succeeded int
	Failed    int
	Deferred  int // 无执行器 ⇒ 转人工
}

// ListFilter 是查询条件（API/UI 用；零值 = 全部）。
type ListFilter struct {
	Status         Status
	Kind           Kind
	Volume         string
	UnresolvedOnly bool
	// Query 是大小写不敏感的**文本搜索**（匹配 id / volume / path / kind / status / detail / last_error）。
	//
	// 为什么放在服务端（2026-12-05）：Web UI 原先把关键字过滤放在前端，但列表是一次性取回的
	// —— 数据量一大就只能对**已取回的子集**过滤（"假筛选"），而且服务端一旦引入 limit，
	// 前端过滤会直接漏数据。过滤必须与分页在同一侧。
	Query string
}

// Options 是 Manager 的可注入依赖（**不使用包级可变状态**）。
type Options struct {
	// Clock 返回当前时间（默认 time.Now）。注入以便测试并行、可推进虚拟时钟。
	Clock func() time.Time
	// Store 是持久化后端（默认 NewMemStore()；生产用 NewFileStore）。
	Store Store
	// ItemTimeout 是**单条执行**的超时（默认 3m）：一条卡住的执行器不得吃掉整轮 tick
	// （真机 2026-12-08：源码解析/网盘 API 连续超时，单条把整轮拖到 45 分钟，25 条要跑十几小时）。
	ItemTimeout time.Duration
	// RetryBackoff 是首次重试的退避间隔（默认 5m），后续按 2^n 递增（有上限）。
	RetryBackoff time.Duration
	// MaxAttempts 是自动重试次数上限（默认 5）；达到后转 needs_human。
	MaxAttempts int
	// MaxBackoff 是退避上限（默认 1h）。
	MaxBackoff time.Duration
	// TickBudget 是**单次 RunDue 最多执行的事项数**（默认 0 = 不限，保持既有语义）。
	//
	// 为什么需要（2026-12-02 实测缺陷）：`RunDue` 串行遍历 `Due()`，而「待复核」
	// （`blob_pending_verify`，单条最多 90s 等远端可见）这类慢项会有数百条同时到期
	// ⇒ 一个 tick 要跑数小时，**其他 kind 被饿死**（实测 5 条 `blob_md5_unconverged`
	// 的 attempts 恒 0、last_seen 停在一小时前）。设置预算后 tick 到点即返回，
	// 未处理项留给下个 tick（配合 `dueInterleaved` 的按 kind 轮转，保证跨 kind 公平）。
	TickBudget int
}

func (o Options) withDefaults() Options {
	if o.Clock == nil {
		o.Clock = time.Now
	}
	if o.Store == nil {
		o.Store = NewMemStore()
	}
	if o.RetryBackoff <= 0 {
		o.RetryBackoff = 5 * time.Minute
	}
	if o.ItemTimeout <= 0 {
		o.ItemTimeout = 3 * time.Minute
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 5
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = time.Hour
	}
	return o
}

// Manager 是事项登记/重试/查询的唯一入口（并发安全）。
type Manager struct {
	opts Options

	mu    sync.Mutex
	items map[string]*Item
	// loadErr 记录持久化载入失败（不阻断运行，但会在列表里暴露一个 `KindOther` 事项）。
	loadErr error
}

// New 构造 Manager 并从 Store 载入既有事项（失败不致命，但会登记一条可感知的事项）。
func New(opts Options) *Manager {
	opts = opts.withDefaults()
	m := &Manager{opts: opts, items: map[string]*Item{}}
	if saved, err := opts.Store.Load(); err != nil {
		m.loadErr = err
	} else {
		for i := range saved {
			it := saved[i]
			m.items[it.ID] = &it
		}
	}
	return m
}

// ErrNotApplicable 由**执行器**返回，表示「本事项不适用自动修复」（如该卷未启用 erasure、
// 或该卷没有可用于解析的来源）。语义：
//   - **立即转 needs_human**（不再退避重试）——继续重试只会产生同样的结论；
//   - **不累加 Attempts**（不算失败，避免把「配置不适用」显示成「反复失败」）。
//
// 为什么需要（2026-12-06）：`blob_chunk_missing` 的执行器在「卷未启用 parity 且未开启来源解析」
// 时只能返回普通错误 ⇒ 引擎按退避重试到上限才转人工（白跑 N 轮、日志噪声、`attempts` 虚高）。
var ErrNotApplicable = errors.New("issues: 该事项不适用自动处理")

// ErrObsolete 由执行器返回，表示「该事项已不成立」（目标文件已被改名/移动/删除，
// 或复核发现已无问题）⇒ Manager **自动闭环**（不是失败、不转人工、不占后续 tick）。
//
// 与 ErrNotApplicable 的区别：后者是「能力/配置层面做不了」需人工介入；本哨兵是
// 「问题本身消失了」，闭环即可（真机 2026-12-07：`修复分块失败（文件不在索引）` 每轮空转）。
var ErrObsolete = errors.New("issues: 该事项已失效")

// Report 登记（或合并）一条事项并返回其当前状态。
//
// 语义：
//   - 同一 (Kind,Volume,Path) ⇒ **同一 ID**，重复登记只累加 `Occurrences` 并刷新 `LastSeen/Detail`
//     （避免重试循环里条目无限增长）；
//   - `Retryable=false` ⇒ 直接 `needs_human`（**不自动重试**），并安排后续人工处理；
//   - 已是 `resolved`/`needs_human` 的事项**重新出现**时按规则复位：resolved ⇒ 重新 open（问题复现），
//     needs_human ⇒ 保持人工状态（人工未处理前不自动重试）。
func (m *Manager) Report(it Item) Item {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.opts.Clock()
	if it.ID == "" {
		it.ID = itemID(it.Kind, it.Volume, it.Path)
	}
	cur, ok := m.items[it.ID]
	if !ok {
		it.FirstSeen = now
		it.LastSeen = now
		it.Occurrences = 1
		if it.Retryable {
			it.Status = StatusOpen
			it.NextRetryAt = now.Add(m.opts.RetryBackoff)
		} else {
			it.Status = StatusNeedsHuman
		}
		cp := it
		m.items[it.ID] = &cp
		m.persistLocked()
		return cp
	}

	// 合并：刷新描述与计数；保留既有生命周期字段。
	cur.LastSeen = now
	cur.Occurrences++
	if it.Detail != "" {
		cur.Detail = it.Detail
	}
	if it.Source != "" {
		cur.Source = it.Source
	}
	cur.Retryable = it.Retryable
	switch cur.Status {
	case StatusResolved:
		// 问题复现 ⇒ 复位为待处理（保留累计次数便于观察反复发生的顽固问题）。
		cur.Status = statusForRetryable(it.Retryable)
		cur.ResolvedAt = time.Time{}
		cur.Resolution = ""
		cur.Attempts = 0
		if it.Retryable {
			cur.NextRetryAt = now.Add(m.opts.RetryBackoff)
		}
	case StatusNeedsHuman:
		// 人工未处理前不自动重试；仅更新描述。
	default:
		if !it.Retryable {
			cur.Status = StatusNeedsHuman
			cur.NextRetryAt = time.Time{}
		}
	}
	cp := *cur
	m.persistLocked()
	return cp
}

// Reopen 把事项重新排队（needs_human / resolved ⇒ 可重试）。
//
// 场景（真机 2026-12-07）：运维补齐了自动修复能力（配置备份目录/账号区）后，此前因
// 「不适用」而转人工的事项需要**一键重排**——旧做法是先人工 resolve、再触发全量审计重报，
// 语义既不诚实（标记成"已解决"）也绕远路。
//
// 返回值：false ⇒ 事项不存在。
func (m *Manager) Reopen(id string, force bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[id]
	if !ok {
		return false
	}
	now := m.opts.Clock()
	if force {
		// 运维补齐能力后，事项的 `Retryable=false` 可能已**过期**（审计上报时按当时能力写的）
		// ⇒ 只有显式 force 才允许改写，避免默认把「本质上不可自愈」的问题变成无限重试。
		it.Retryable = true
	}
	it.Status = statusForRetryable(it.Retryable)
	it.Attempts = 0
	it.LastError = ""
	it.ResolvedAt = time.Time{}
	it.Resolution = ""
	it.LastSeen = now
	if it.Retryable {
		it.NextRetryAt = now.Add(m.opts.RetryBackoff)
	} else {
		it.NextRetryAt = time.Time{}
	}
	m.persistLocked()
	return true
}

// Due 返回**到期且可自动重试**的事项（open/retrying 且 Retryable 且 NextRetryAt<=now）。
func (m *Manager) Due(_ context.Context, now time.Time) []Item {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Item
	for _, it := range m.items {
		if !it.Retryable || (it.Status != StatusOpen && it.Status != StatusRetrying) {
			continue
		}
		if it.NextRetryAt.After(now) {
			continue
		}
		out = append(out, *it)
	}
	sortItems(out)
	return out
}

// RunDue 对到期事项执行重试。
//
// execs：Kind → 执行器。**未注册执行器的 Kind 不会被静默跳过**，而是转 `needs_human`
// （避免"以为是自动重试、其实永远没跑"）。
func (m *Manager) RunDue(ctx context.Context, now time.Time, execs map[Kind]RetryFunc) RetryResult {
	due := dueInterleaved(m.Due(ctx, now))
	budget := m.opts.TickBudget
	var res RetryResult
	for _, it := range due {
		if ctx.Err() != nil {
			return res
		}
		if budget > 0 && res.Ran >= budget {
			// 预算用尽：**不要**把这条记为失败/延迟（它只是没轮到），留给下个 tick。
			res.Deferred += len(due) - res.Ran
			return res
		}
		fn := execs[it.Kind]
		if fn == nil {
			m.markNeedsHuman(it.ID, fmt.Sprintf("无自动处理能力（未注册 %s 的执行器）⇒ 需人工接入", it.Kind))
			res.Deferred++
			continue
		}
		res.Ran++
		m.markRetrying(it.ID)
		// **单条独立超时**：一条卡住不影响本轮其余事项（外层 ctx 取消仍然整体停止）。
		ictx, cancel := context.WithTimeout(ctx, m.opts.ItemTimeout)
		err := fn(ictx, it)
		itemTimedOut := errors.Is(ictx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		cancel()
		if itemTimedOut {
			// **本条超时**是真实信号（源站过慢/卡死）⇒ 计入 attempt 并退避，最终转人工；
			// 与「进程关停取消」区分：后者只延后、不烧额度（否则一次超时源会永久 open）。
			res.Failed++
			m.recordFailure(it.ID, fmt.Errorf("单条执行超时（item_timeout=%s）: %w", m.opts.ItemTimeout, err), now)
			continue
		}
		if err != nil {
			m.classifyRunError(it.ID, err, now, &res)
			continue
		}
		res.Succeeded++
		m.markResolved(it.ID, "自动重试成功")
	}
	return res
}

// classifyRunError 把执行器错误分三类（抽成方法以控 RunDue 的认知复杂度）：
//
//  1. **仍不可见**（`syncpkg.ErrStillInvisible`）≠ 失败（用户裁定 2026-12-01）：百度对已写入对象的
//     元数据/列举可见性可能长期滞后（实测 `ls -l` 报 31066，但文件完整可读、SHA-256 与 meta 一致）
//     ⇒ 只退避重排、**不累加 Attempts**，避免被「迟迟不可见」耗尽额度后永久弃置；
//  2. **已失效**（`ErrObsolete`）⇒ 自动闭环（问题已消失，不是失败）；
//  3. **被取消/超时**（`context.Canceled/DeadlineExceeded`）⇒ 只延后，不累加 Attempts；
//  4. **不适用自动处理**（`ErrNotApplicable`）⇒ 立即转人工（不计失败、不消耗额度）；
//  5. 其余 ⇒ 真失败，累加 attempts 并退避（达上限转人工）。
func (m *Manager) classifyRunError(id string, err error, now time.Time, res *RetryResult) {
	if errors.Is(err, syncpkg.ErrStillInvisible) {
		res.Deferred++
		m.deferStillInvisible(id, err, now)
		return
	}
	if errors.Is(err, ErrObsolete) {
		res.Succeeded++
		m.markResolved(id, "事项已失效（目标已不存在或问题已消失）")
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		// 进程关停/重启打断 ⇒ 只延后，**不累加 Attempts**（否则几次重启就把重试额度烧光）。
		res.Deferred++
		m.deferStillInvisible(id, err, now)
		return
	}
	if errors.Is(err, ErrNotApplicable) {
		res.Deferred++
		m.markNeedsHuman(id, err.Error())
		return
	}
	res.Failed++
	m.recordFailure(id, err, now)
}

// Get 按 ID 取事项。
func (m *Manager) Get(id string) (Item, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[id]
	if !ok {
		return Item{}, false
	}
	return *it, true
}

// List 返回按「未解决优先 → 最近发现倒序」排序的事项。
func (m *Manager) List(f ListFilter) []Item {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Item, 0, len(m.items))
	for _, it := range m.items {
		if !f.match(it) {
			continue
		}
		out = append(out, *it)
	}
	sortItems(out)
	return out
}

// Stats 返回各状态计数（UI 概览用）。
func (m *Manager) Stats() map[Status]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[Status]int{}
	for _, it := range m.items {
		out[it.Status]++
	}
	return out
}

// Resolve 由**人工**标记已解决（记录说明，供审计）；返回是否命中。
func (m *Manager) Resolve(id, note string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[id]
	if !ok {
		return false
	}
	if note == "" {
		note = "人工标记已解决"
	}
	it.Status = StatusResolved
	it.ResolvedAt = m.opts.Clock()
	it.Resolution = note
	it.NextRetryAt = time.Time{}
	m.persistLocked()
	return true
}

// ---------------------------------------------------------------------------
// 内部
// ---------------------------------------------------------------------------

// markResolved 内部：置为已解决（note 区分自动/人工）。
func (m *Manager) markResolved(id, note string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it, ok := m.items[id]; ok {
		it.Status = StatusResolved
		it.ResolvedAt = m.opts.Clock()
		it.Resolution = note
		it.NextRetryAt = time.Time{}
		it.LastError = ""
		m.persistLocked()
	}
}

// markRetrying 内部：标记执行器已接手（区分"已排队"与"正在跑"，便于 UI 呈现）。
func (m *Manager) markRetrying(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it, ok := m.items[id]; ok {
		it.Status = StatusRetrying
		m.persistLocked()
	}
}

// recordFailure 内部：记录失败；达上限 ⇒ 转人工（**有界**，绝不无限重试）。
// deferStillInvisible 处理「重校验时对象仍不可见」：**只退避重排，不累加 Attempts**。
//
// 与 recordFailure 的区别（用户裁定 2026-12-01）：
//   - recordFailure：真失败 ⇒ Attempts++，达上限转 needs_human；
//   - deferStillInvisible：**元数据延迟**（非内容丢失）⇒ 保持 open、刷新 LastError/NextRetryAt，
//     Attempts **不变** ⇒ 重试额度不会被耗尽，事项永远不会因为"迟迟不可见"而转人工弃置。
func (m *Manager) deferStillInvisible(id string, err error, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[id]
	if !ok {
		return
	}
	it.LastError = err.Error()
	it.LastSeen = now
	it.Status = StatusOpen
	it.NextRetryAt = now.Add(m.backoffFor(it.Attempts))
	m.persistLocked()
}

func (m *Manager) recordFailure(id string, err error, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[id]
	if !ok {
		return
	}
	it.Attempts++
	it.LastError = err.Error()
	it.LastSeen = now
	if it.Attempts >= m.opts.MaxAttempts {
		it.Status = StatusNeedsHuman
		it.NextRetryAt = time.Time{}
		m.persistLocked()
		return
	}
	it.Status = StatusOpen
	it.NextRetryAt = now.Add(m.backoffFor(it.Attempts))
	m.persistLocked()
}

// markNeedsHuman 内部：转人工并写明原因。
func (m *Manager) markNeedsHuman(id, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it, ok := m.items[id]; ok {
		it.Status = StatusNeedsHuman
		it.NextRetryAt = time.Time{}
		it.LastError = reason
		m.persistLocked()
	}
}

// backoffFor 返回第 n 次重试后的退避（指数增长，上限 MaxBackoff）。
func (m *Manager) backoffFor(attempts int) time.Duration {
	d := m.opts.RetryBackoff
	for i := 1; i < attempts; i++ {
		d *= 2
		if d >= m.opts.MaxBackoff {
			return m.opts.MaxBackoff
		}
	}
	return d
}

// persistLocked 落盘（调用方持锁）。**持久化失败不致命**：错误会被记录为委托事项，
// 绝不因为"审计存储不可写"而中断业务（否则审计反而成为故障源）。
func (m *Manager) persistLocked() {
	if m.opts.Store == nil {
		return
	}
	items := make([]Item, 0, len(m.items))
	for _, it := range m.items {
		items = append(items, *it)
	}
	if err := m.opts.Store.Save(items); err != nil {
		m.loadErr = err
	}
}

// LoadError 返回最近一次持久化/载入错误（nil = 无）。
func (m *Manager) LoadError() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadErr
}

// ErrNotFound 用于 API 层区分"事项不存在"。
var ErrNotFound = errors.New("issues: 事项不存在")

// statusForRetryable 返回新事项的初始状态。
func statusForRetryable(retryable bool) Status {
	if retryable {
		return StatusOpen
	}
	return StatusNeedsHuman
}

// itemID 由 (Kind,Volume,Path) 派生**稳定 ID**（同事项重复登记必须合并）。
// ItemID 返回事项的稳定 ID（Kind+Volume+Path 派生）。供装配层在「已用其它手段修好」时
// 定位并 resolve 对应事项（例如 `repair-chunks` 成功后闭环 `blob_chunk_missing`）。
func ItemID(k Kind, vol, p string) string { return itemID(k, vol, p) }

func itemID(k Kind, vol, p string) string {
	sum := sha256.Sum256([]byte(string(k) + "\x00" + vol + "\x00" + p))
	return string(k) + ":" + hex.EncodeToString(sum[:])[:16]
}

// match 判断事项是否满足筛选条件。
func (f ListFilter) match(it *Item) bool {
	if f.Status != "" && it.Status != f.Status {
		return false
	}
	if f.Kind != "" && it.Kind != f.Kind {
		return false
	}
	if f.Volume != "" && it.Volume != f.Volume {
		return false
	}
	if f.UnresolvedOnly && it.Status == StatusResolved {
		return false
	}
	if f.Query != "" && !itemMatchesQuery(it, f.Query) {
		return false
	}
	return true
}

// itemMatchesQuery 判断事项是否命中文本查询（大小写不敏感）。
//
// 覆盖用户在 UI 上看得见的字段：id / 卷 / 路径 / 类型 / 状态 / 说明 / 最近错误。
// 用简单的子串匹配（不需要分词；数据量是"待人工处理"量级）。
func itemMatchesQuery(it *Item, q string) bool {
	needle := strings.ToLower(strings.TrimSpace(q))
	if needle == "" {
		return true
	}
	hay := strings.ToLower(strings.Join([]string{
		it.ID, it.Volume, it.Path, string(it.Kind), string(it.Status), it.Detail, it.LastError,
	}, " "))
	return strings.Contains(hay, needle)
}

// sortItems 排序：未解决优先（needs_human → open/retrying → resolved），同组按最近发现倒序。
// dueInterleaved 把到期的待办（已按 Status/LastSeen 排序）**按 kind 轮转交织**。
//
// 为什么（2026-12-02 实测缺陷）：`RunDue` 串行执行，而不同 kind 的单条耗时差异巨大
// （`blob_md5_unconverged` 的 RepairOne 秒级；`blob_pending_verify` 的 ReverifyEntry
// 最多等 90s 远端可见）。若按 LastSeen 全序执行，慢 kind 的数百条旧项会占满整个 tick
// ⇒ 快 kind 的新项被**饿死**（实测 5 条 attempts 恒 0）。按 kind 交织后，任何 kind 的
// 前若干条都能在 tick 早期得到处理；再配合 `Options.TickBudget` 限制 tick 总长度。
func dueInterleaved(items []Item) []Item {
	if len(items) <= 1 {
		return items
	}
	byKind := make(map[Kind][]Item, 4)
	order := make([]Kind, 0, 4)
	for _, it := range items {
		if _, ok := byKind[it.Kind]; !ok {
			order = append(order, it.Kind)
		}
		byKind[it.Kind] = append(byKind[it.Kind], it)
	}
	if len(order) <= 1 {
		return items
	}
	out := make([]Item, 0, len(items))
	for {
		progressed := false
		for _, k := range order {
			q := byKind[k]
			if len(q) == 0 {
				continue
			}
			out = append(out, q[0])
			byKind[k] = q[1:]
			progressed = true
		}
		if !progressed {
			return out
		}
	}
}

func sortItems(items []Item) {
	weight := func(s Status) int {
		switch s {
		case StatusNeedsHuman:
			return 0
		case StatusOpen, StatusRetrying:
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		wi, wj := weight(items[i].Status), weight(items[j].Status)
		if wi != wj {
			return wi < wj
		}
		return items[i].LastSeen.After(items[j].LastSeen)
	})
}
