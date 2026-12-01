// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// hybrid.go 是 hybrid 下载器的**门面**：配置/构造/能力查询与主流程入口。
//
// 文件分工（2026-12 拆分，**纯搬移**）：
//
//	hybrid.go          配置、类型、构造、能力查询（Name/Supports/IntegrityMode…）
//	hybrid_download.go 下载主流程（Download/WithWriter/DriveFile、runHybrid*、runChunks）
//	hybrid_progress.go 子块进度掩码与 manifest 节流（markSub*/persistSubMask）
//	hybrid_chunk.go   单块下载/重试/多账号与写入（download*Chunk、restoreAndLink）
//	hybrid_util.go    工具与数据结构（sha256 hasher、ChunkInfo、hybridManifest）
//	hybrid_journal.go 进度 journal 与尾部清理（attach/recover/markChunkDone/零尾）
package pikpak

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/integrity"
	"github.com/cocomhub/sproxy/pkg/netutil"
)

// driveKindFile / driveKindFolder 是网盘文件 kind 值（S1192：消除重复字面量）。
const (
	driveKindFile   = "drive#file"
	driveKindFolder = "drive#folder"
)

// hybridShareRatioMax 是**显式配置**分享区比例的上限（1.0 = 允许全匿名）。
// 注意：`ShareRatio == 0`（默认）走 **auto 模式** —— 以 416 边界探测结果为准
// （用户裁定 2026-10-28：匿名区上限由探测决定，不再固定按 50% 截断）。
const hybridShareRatioMax = 1.0

// 子块续传参数（用户 2026-11-26 裁定）：
//
//   - 续传粒度 = **1 MiB 子块**（chunk 内位图记录完成位点）——中断后只重下缺失子块，
//     不再整 chunk 重下（接近完成时此前会浪费 chunkSize-1MiB）；
//   - chunk 大小 = **2^k MiB 自适应**：取满足 ceil(total/chunk) ≤ 20 的最小 2 的幂
//     （页面一屏 20 行，一行一个 chunk），下限 2MiB、上限 64MiB；
//   - 分享/账号边界允许落在 1 MiB 子块上（见 downloadRun），并**分享优先**。
const (
	hybridSubBlockSize = 1 << 20 // 续传子块 1 MiB
	hybridMinChunkSize = 2 << 20 // chunk 下限 2 MiB
	hybridMaxChunkSize = 64 << 20
	hybridMaxChunkRows = 20 // 页面行数上限（一屏可见）
)

// adaptiveChunkSize 返回满足「chunk 数 ≤ 20 行」的最小 2^k MiB（clamp 到 [2MiB, 64MiB]）。
// total ≤ 0 时返回下限（调用方保证 total > 0）。
func adaptiveChunkSize(total int64) int64 {
	size := int64(hybridMinChunkSize)
	for size < hybridMaxChunkSize && (total+size-1)/size > hybridMaxChunkRows {
		size <<= 1
	}
	return size
}

// subBitCount 返回 chunk 覆盖的子块数（≤64，1MiB/块；尾块计入）。
func subBitCount(length int64) int {
	if length <= 0 {
		return 0
	}
	n := min(int((length+hybridSubBlockSize-1)/hybridSubBlockSize), 64)
	return n
}

// subRuns 返回 chunk 内**未完成**的连续子块区间（按 1MiB 对齐，连续缺失合并成一个 Range）。
func subRuns(c chunk, mask uint64) []chunk {
	n := subBitCount(c.length)
	var out []chunk
	for i := 0; i < n; i++ {
		if mask&(uint64(1)<<uint(i)) != 0 {
			continue
		}
		start := int64(i) * hybridSubBlockSize
		end := min(start+hybridSubBlockSize, c.length)
		j := i + 1
		for j < n && mask&(uint64(1)<<uint(j)) == 0 {
			end = min(int64(j+1)*hybridSubBlockSize, c.length)
			j++
		}
		out = append(out, chunk{offset: c.offset + start, length: end - start})
		i = j - 1
	}
	return out
}

// hybridWorkingSuffix 是下载期临时文件后缀（全部分片完成且权威校验通过后才 rename 到 destPath）。
const hybridWorkingSuffix = ".hybrid.downloading"

// hybridManifestSuffix 是进度文件（manifest）后缀。
const hybridManifestSuffix = ".hybrid"

// hybridStaleSuffix 是失效 manifest 的归档后缀（源身份不一致/工作文件缺失时归到此，保留证据）。
const hybridStaleSuffix = ".hybrid.stale"

// hybridChunkAttempts 是单分片总尝试次数（取链与下载共用；**取链失败同样退避重试**——
// 2026-10-11 实测：单次 FETCH 取链 TLS 握手超时曾让 1.3GB 任务整单失败）。
const hybridChunkAttempts = 3

// defaultChunkRetryBackoff 是分片重试退避基数（指数 + 抖动）。
const defaultChunkRetryBackoff = 500 * time.Millisecond

// maxWorkNameBytes 是单个文件名（含后缀）的字节上限：NTFS/ext4 限制 255 字节。
// 工作/清单文件要在此上限内，且**不丢失任何信息**——超长基名「从中间截断成目录」：
// 前半段作为子目录，后半段（含扩展名）作为文件名，两段拼接即完整原名。
//
// 实测背景：keepshare 长 URL + 中文 spx_target → cloudfilename 生成 ~250B 文件名，
// 再加 .hybrid.downloading（19B）超限（file name too long）。
const maxWorkNameBytes = 255

// workDirSplit 把超长基名拆成（目录段序列, 文件名段）：目录段**逐级递归拆分**（每段
// ≤ maxNameSegBytes），文件段持有最后一段（含扩展名，加后缀 ≤255）。全部段按序拼接
// == 原基名（**零信息丢失**，UTF-8 边界安全）。任意长度都可承载——目录天然不受单
// 文件名 255 限制，多段目录串行叠加。
//
// 返回 (dirSegs, fileSeg)：dirSegs 为空表示无需拆分（原名已够短）。
func workDirSplit(base string) ([]string, string) {
	if len(base)+len(hybridWorkingSuffix) <= maxWorkNameBytes {
		return nil, base // 短名：平铺不建子目录
	}
	// 文件段预算 = 255 - 工作后缀长（保证工作文件名 ≤255）。
	budget := max(maxWorkNameBytes-len(hybridWorkingSuffix), 1)
	// 尾部（含扩展名）整段保留为文件段：扩展名不应被拆进目录（失去落盘语义）。
	// 注意：扩展名本身超预算（异常长，如 URL 参数被当成 ext）→ **不剥 tail**（置空），
	// 否则 tail==base 会让 base 被切光后又重复拼回（拼接长度翻倍）。
	tail := ""
	if ext := path.Ext(base); len(ext) > 0 && len(ext) < budget {
		tail = base[len(base)-len(ext):]
		base = base[:len(base)-len(ext)]
	}
	var dirs []string
	for len(base) > 0 && len(base)+len(tail)+len(hybridWorkingSuffix) > maxWorkNameBytes {
		// 每段取可承载量的一半（远离 255；UTF-8 安全切）。
		seg := min(len(base), maxNameSegBytes)
		seg = max(utf8SafeCut(base, seg),
			// 极端单字节场景兜底
			1)
		dirs = append(dirs, base[:seg])
		base = base[seg:]
	}
	fileSeg := base + tail
	if fileSeg == "" {
		fileSeg = "download" // 兜底（理论不可达）
	}
	return dirs, fileSeg
}

// maxNameSegBytes 是目录段单段字节上限（≤255；取 240 留余量，保证段与段之间即使
// 系统加分隔符也不撞限）。
const maxNameSegBytes = 240

// utf8SafeCut 返回不超过 n 且不劈开 UTF-8 字符的切点。
func utf8SafeCut(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

// WorkPaths 返回（工作文件, 清单文件, 目录）路径。
// 超长基名「从中间截断成目录」：目录段作为**逐级子目录**（保留原名各段），文件段作为
// 实际文件名（保留原名尾部 + 扩展名）——全段拼接即完整原名，零信息丢失、不超 255。
func WorkPaths(destPath string) (working, manifest, dir string) {
	dir = filepath.Dir(destPath)
	dirs, name := workDirSplit(filepath.Base(destPath))
	for _, d := range dirs {
		dir = filepath.Join(dir, d)
	}
	return filepath.Join(dir, name+hybridWorkingSuffix),
		filepath.Join(dir, name+hybridManifestSuffix), dir
}

// WorkingPath 返回下载期临时文件路径（分片 WriteAt 目标；全部完成并校验通过后 rename 到 destPath）。
func WorkingPath(destPath string) string {
	w, _, _ := WorkPaths(destPath)
	return w
}

// StaleManifestPath 返回失效 manifest 的归档路径（保留进度证据，rebuild 修复命令可参考）。
func StaleManifestPath(destPath string) string {
	w, _, _ := WorkPaths(destPath)
	return w + hybridStaleSuffix
}

// ManifestPath 返回进度文件（manifest）路径——与 CLI/rebuild 共用同一命名，不重复硬编码。
func ManifestPath(destPath string) string {
	_, m, _ := WorkPaths(destPath)
	return m
}

// ChunkError 是分片级失败（带 offset/length）——CLI 据此提示「缺哪一片/可续传」，
// 不再只给一句网络错误。
type ChunkError struct {
	Offset int64 // 分片起始偏移
	Length int64 // 分片长度
	Err    error // 底层错误（errors.Is/As 可追溯 ctx/网络哨兵）
}

// Error 实现 error（含偏移与底层原因）。
func (e *ChunkError) Error() string {
	return fmt.Sprintf("hybrid chunk @%d+%d: %v", e.Offset, e.Length, e.Err)
}

// Unwrap 暴露底层错误（ctx 取消/网络错误/业务哨兵可被 errors.Is/As 识别）。
func (e *ChunkError) Unwrap() error { return e.Err }

// HybridMetrics 是混合下载指标（并入 CloudMetrics）。
type HybridMetrics struct {
	ShareResolveFailed   atomic.Int64 // 分享直链 resolve 失败
	ShareSegmentFailed   atomic.Int64 // 分享段 chunk 失败（转账号段）
	AccountSegmentFailed atomic.Int64 // 账号段 chunk 失败
	DowngradeTotal       atomic.Int64 // 分享段 → 账号段 降级次数
	FallbackTotal        atomic.Int64 // **整任务**委托降级下载器次数（round-8：与 chunk 级
	// 降级区分，运维可观测「匿名路径整体失效」）
	ShareBytesSaved   atomic.Int64 // 分享区实际下载字节（免账号配额）
	AccountBytesUsed  atomic.Int64 // 账号区实际下载字节（多账号分片总量，运维可观测配额分摊）
	BoundaryOvershoot atomic.Int64 // 416 边界误判（分享区超限）
}

// HybridCounters 返回 hybrid 计数指标（供 cloud Prometheus 导出）。
func (m *HybridMetrics) HybridCounters() map[string]int64 {
	if m == nil {
		return nil
	}
	return map[string]int64{
		"pikpak_hybrid_share_resolve_failed":   m.ShareResolveFailed.Load(),
		"pikpak_hybrid_share_segment_failed":   m.ShareSegmentFailed.Load(),
		"pikpak_hybrid_account_segment_failed": m.AccountSegmentFailed.Load(),
		"pikpak_hybrid_downgrade_total":        m.DowngradeTotal.Load(),
		"pikpak_hybrid_fallback_total":         m.FallbackTotal.Load(),
		"pikpak_hybrid_share_bytes_saved":      m.ShareBytesSaved.Load(),
		"pikpak_hybrid_account_bytes_used":     m.AccountBytesUsed.Load(),
		"pikpak_hybrid_boundary_overshoot":     m.BoundaryOvershoot.Load(),
	}
}

// HybridConfig 是 HybridDownloader 配置。
type HybridConfig struct {
	Resolver   *ShareResolver
	API        *API
	HTTPClient *http.Client
	ChunkSize  int64 // 默认 64MB
	// ShareRatio 是分享区比例上限：0（默认）= **auto**（以 ProbeAnonymousLimit 探测结果为准，
	// 探测失败回落 50%）；>0 = 显式上限（与探测取小，clamp (0,1]）。
	ShareRatio  float64
	Concurrency int  // 并行 chunk 数（默认 4）
	AutoDelete  bool // 完成后永久删转存（释放 6GB 空间）
	// ResetOnGCIDMismatch: GCID 失配时清理续传状态并从零重下一次（2026-11-25 事故）。
	// 默认 false（Rebuild 的升级全量重建依赖既有行为）；sproxy 云端下载路径显式开启。
	ResetOnGCIDMismatch bool
	Logger              *slog.Logger
	Metrics             *HybridMetrics
	// ChunkRetryBackoff 是分片取链/下载失败的重试退避基数（指数 + 抖动）；<=0 → 默认 500ms。
	ChunkRetryBackoff time.Duration
	// ChunkProgress 是 per-chunk 进度回调（nil = 不回调）。pikget 用它逐行显示每个分片
	// （编号/来源链/状态/进度/速率）。下载开始前会为每个 chunk 发一次 pending 事件。
	ChunkProgress ChunkProgressFunc
	// GCIDStats 是 GCID 校验命中统计（决策用：官方分块粒度规律）。nil=不统计。
	GCIDStats *integrity.GCIDVerifyStats
	// AccountPool 是多账号会话文件池（配额轮换 + 转存副本按账号分摊）。
	// nil = 单账号现状（账号区全部 chunk 走当前登录态/单 API）。非 nil 时账号区
	// chunk 按 Select round-robin 分配到多账号，每账号转存一次副本后并行 FETCH 下载。
	AccountPool *AccountPool
	// JournalFactory 返回**进度日志**（audit WAL；用户裁定 2026-10-28）：
	// 分片完成即落盘，进程重启后可恢复已完成分片（manifest 丢失/被改名也能续传），
	// 下载成功后写提交记录（MarkDone）供恢复协调器跳过。nil = 不启用（仅 manifest）。
	// 参数：destPath（最终目标路径）、sourceKey（分享 id / 网盘文件 id）。
	JournalFactory func(destPath, sourceKey string) (ProgressJournal, error)
	// Fallback 是**匿名分享路径整体失败**时的降级下载器（如旧 PikpakDownloader 完整账号下载）。
	// 设计 §1.2：分享直链任何失败不阻断任务——resolve 失败/无直链/未知大小时委托降级
	// （chunk 级降级已内建：分享段失败转账号段）。nil = 无降级（失败如实上报）。
	Fallback downloader.Downloader
}

// HybridDownloader 是分享直链前段 + 账号流量后段的混合下载器。
// 分片并行：分享区 [0, shareEnd) 匿名直链下载 + 账号区 [shareEnd, total) 转存后 FETCH 直链下载。
// 每 chunk 独立 Range → os.WriteAt 写入预分配文件 → 全部成功 = 文件完整。
type HybridDownloader struct {
	resolver        *ShareResolver
	api             *API
	client          *http.Client
	chunkSize       int64
	shareRatio      float64
	autoRatio       bool // ShareRatio==0：匿名区上限以探测结果为准
	resetOnMismatch bool // 见 HybridConfig.ResetOnGCIDMismatch
	concurrency     int
	autoDelete      bool
	log             *slog.Logger
	metrics         *HybridMetrics
	journalFactory  func(destPath, sourceKey string) (ProgressJournal, error)
	chunkProgress   ChunkProgressFunc          // per-chunk 进度回调（pikget 逐行显示；nil=不回调）
	pool            *AccountPool               // 多账号会话池（nil = 单账号现状）
	acctSems        map[string]chan struct{}   // 每账号 1 个 sem（同账号串行，不同账号并发）
	acctSemMu       sync.Mutex                 // 保护 acctSems
	gcidStats       *integrity.GCIDVerifyStats // GCID 校验命中统计（nil=不统计）
	fallback        downloader.Downloader      // 匿名路径整体失败的降级下载器（设计 §1.2；nil=无降级）
	chunkBackoff    time.Duration              // 分片重试退避基数（0 = 默认；见 chunkRetryDelay）
	normalizer      *ShareSourceNormalizer     // keepshare 镜像归一（nil = 原样用）
	// 注意：本实例是注册表单例（cloud manager 并发任务共享）——
	// **只保留只读配置**；单次下载私有状态（lease/currentTotal/reusedID）放 downloadCtx，
	// 每次 Download 调用独立创建，防跨任务数据污染（🔴 Critical 修复）。
}

// downloadCtx 是单次下载的私有状态（每次 Download 调用独立，非实例共享）。
// 修复：并发任务共享单例实例时，restore 释放/currentTotal 跨任务污染
// （任务 B 账号区拿走任务 A 的转存文件 → 静默混合损坏）。
type downloadCtx struct {
	currentTotal int64         // 本次下载总大小（进度回调）
	lease        *RestoreLease // 转存副本释放（单一机制，round-10：收归 deleteRestoredPermanent）
	reusedID     string        // 缓存 idempotent/owned **未登记**命中的文件 ID（round-7 性能：
	// 避免每账号 chunk 重跑全盘 walk；round-8 改为 ID 而非直链——每次 DownloadLink 重取
	// 新链接防 TTL 过期。不登记即不删，NH-P1 不变）
	reusedMu   sync.Mutex       // 保护 reusedID（round-11 Critical：并发账号 chunk 无锁读写竞态）
	manifestMu sync.Mutex       // manifest 写串行化（markChunkDone/markSub）
	masks      map[int64]uint64 // chunk offset → 已完成子块位图（内存镜像，与 manifest.Blocks 同步）
	// manifest 是**内存镜像**（2026-11-27 性能修复）：此前每次 markChunkDone/persistSubMask
	// 都 `loadManifest` 全量读盘 + JSON 解析——64GiB 文件（1MiB 子块 ⇒ 65536 次）累计读放大
	// 达数十 GB（O(n²)）。改为下载期只读写一次：内存对象随位图一起增量更新。
	manifest        *hybridManifest
	subDirty        int             // 自上次写盘以来新完成的子块数（节流用）
	lastPersistAt   time.Time       // 上次写盘时间（节流用）
	manifestWrites  int             // manifest 写盘次数（测试观测用）
	journalWrites   int             // WAL 子块记录次数（测试观测用）
	journalDegraded bool            // WAL 写失败已回落到 manifest（观测/诊断用）
	journal         ProgressJournal // 进度日志（audit WAL；nil = 仅 manifest）
	// 单次下载不变上下文（Sonar S107 收敛，2026-10-05）：shareID/target/destPath/prog/
	// onProgress 本是下载期常量，从函数签名收进 dc——函数签名降回 ≤7 参数。
	shareID    string
	sourceURL  string // 原始分享 URL（供 manifest 记录，CLI 恢复用）
	shareToken string // /s/<id>/<token> 的子路径 token（round-11：RefreshLink 重取需带 token，
	// 否则 token 分享中途重试 shareDetail 缺 token → 降级）
	target *ShareFile
	// destPath 是**最终目标路径**（用户请求的落盘位置）。
	// 下载期真实写盘目标是 destPath + ".hybrid.downloading"（临时文件）——分片 WriteAt 全部落在
	// 临时文件；全部 chunk 成功并完整性校验通过后才 rename 到 destPath。
	// 好处：文件未完成时直观可见（.hybrid.downloading 后缀），中断/失败不会残留看似完整的文件；
	// 成功 rename 原子完成（同目录 rename，跨文件系统时回退 copy+remove）。
	// 崩溃恢复：manifest 与预分配都作用在 .hybrid.downloading 临时文件上（续传天然对齐）。
	destPath      string
	working       string // 下载期写盘目标 = destPath + ".hybrid.downloading"（见 openWorking）
	prog          atomic.Int64
	onProgress    downloader.ProgressFunc
	chunkProgress ChunkProgressFunc            // per-chunk 回调（pikget 逐行显示每个分片）
	onChunk       downloader.ChunkProgressFunc // ctx 级分块进度（sproxy 云端按任务隔离）
	chunkOffsets  []int64                      // 所有 chunk offset（升序，编号映射）
	chunkSize     int64                        // 本次分片几何（manifest 缺省时写入）
	shareEnd      int64                        // 分享区边界（chunk 来源判定）
	// 下载审计统计（用户裁定 2026-10-28）：起止时刻 + 分通道字节（并发分片原子累加）。
	// 统计口径：chunk **成功**时的完整长度（重试/续传跳过的块不计入本次会话字节）。
	startedAt time.Time
	anonBytes atomic.Int64
	acctBytes atomic.Int64
	// 多账号分片（round-12）：accounted 记录已转存副本的账号（name→转存文件 ID），
	// 每账号首次选中时 Use 转存一次，后续该账号的 chunk 复用直链（避免 N×重复转存占空间）。
	accounted map[string]string
	acctMu    sync.Mutex // 保护 accounted
}

// NewHybridDownloader 创建混合下载器。
// Resolver 可为 nil（**drive-only 模式**：DownloadDriveFile 下载账号网盘已有文件，
// 不需要分享解析）；分享下载（Download）必须提供 Resolver——由调用方保证。
func NewHybridDownloader(cfg HybridConfig) (*HybridDownloader, error) {
	if cfg.API == nil {
		return nil, fmt.Errorf("hybrid: api required")
	}
	// chunkSize == 0 ⇒ **自适应**（按总大小取满足 ≤20 行的 2^k MiB，见 adaptiveChunkSize）；
	// >0 ⇒ 显式指定（可小于 1MiB 子块——此时整 chunk 就是 1 个子块）。
	chunk := cfg.ChunkSize
	// ShareRatio<=0 → auto（探测权威，失败回落 defaultShareRatioFallback）；
	// >0 → 显式上限（clamp 到 (0, hybridShareRatioMax]）。
	ratio := cfg.ShareRatio
	autoRatio := ratio <= 0
	if autoRatio {
		ratio = defaultShareRatioFallback
	} else if ratio > hybridShareRatioMax {
		ratio = hybridShareRatioMax
	}
	conc := cfg.Concurrency
	if conc <= 0 {
		conc = 4
	}
	client := cfg.HTTPClient
	if client == nil {
		// 分享直链 CDN 限速 ~1MB/s（预览级）：16MB chunk 需 ~16s，并发下更慢；
		// Timeout 15min 防慢请求被误杀，IdleTimeout 30s 防半途卡死。
		// R19 门禁：Transport 用 netutil.IsolatedTransport() 基座（默认调校：拨号/TLS/连接池）
		// + 覆写 IdleConnTimeout，不裸构造 &http.Transport。
		tr := netutil.IsolatedTransport()
		tr.IdleConnTimeout = 30 * time.Second
		client = httpc.NewHTTPClient(httpc.Options{
			Transport:     tr,
			ClientTimeout: 15 * time.Minute,
		})
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &HybridDownloader{
		resolver: cfg.Resolver, api: cfg.API, client: client,
		chunkSize: chunk, shareRatio: ratio, autoRatio: autoRatio, concurrency: conc, autoDelete: cfg.AutoDelete,
		resetOnMismatch: cfg.ResetOnGCIDMismatch,
		log:             log, metrics: cfg.Metrics, pool: cfg.AccountPool, fallback: cfg.Fallback,
		chunkProgress:  cfg.ChunkProgress,
		gcidStats:      cfg.GCIDStats,
		chunkBackoff:   cfg.ChunkRetryBackoff,
		journalFactory: cfg.JournalFactory,
		normalizer:     NewShareSourceNormalizer(client),
		acctSems:       make(map[string]chan struct{}),
	}, nil
}

// HybridCounters 转发到实例 metrics（供 Prometheus 导出；metrics 可为 nil）。
// 修复（🟠3）：writeHybridMetrics 断言 HybridCounters() 需在 **下载器实例**上实现
// （此前只在 HybridMetrics 上，断言恒失败 → 指标永不导出）。
func (d *HybridDownloader) HybridCounters() map[string]int64 {
	if d.metrics == nil {
		return nil
	}
	return d.metrics.HybridCounters()
}

// Name 返回下载器名（注册表用）。
func (d *HybridDownloader) Name() string { return "pikpak-hybrid" }

// GCIDStats 返回 GCID 校验统计（metrics 导出用；nil=未装配）。
func (d *HybridDownloader) GCIDStats() *integrity.GCIDVerifyStats { return d.gcidStats }

// IntegrityMode 声明完整性归属：hybrid 走 GCID 权威复算（① 态），
// 未命中时回落本地自洽（② 态）——与旧 PikpakDownloader 语义一致。
func (d *HybridDownloader) IntegrityMode() downloader.IntegrityMode { return downloader.ModeLocalOnly }

// Supports 判断是否支持该 source（mypikpak/keepshare 分享 URL）。
func (d *HybridDownloader) Supports(source string) bool {
	_, err := parseShareID(source)
	return err == nil
}

// Download 混合下载：分享直链前段 + 账号流量后段（分片并行）。
func (d *HybridDownloader) Download(ctx context.Context, source, destPath string, onProgress downloader.ProgressFunc) (*Result, error) {
	return d.DownloadWithWriter(ctx, source, destPath, onProgress, nil)
}
