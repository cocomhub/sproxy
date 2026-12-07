// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// hybrid_download.go 承载下载主流程：入口（Download/DownloadWithWriter/DownloadDriveFile）、
// 源解析降级、manifest 准备、混合下载主循环与分块调度。
package pikpak

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"os"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/hashx"
	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/integrity"
)

// DownloadWithWriter 实现 downloader.WriterDownloader（sink 记账）。
// sinkFactory 非空时，下载完成后把字节重放进 sink 记账（配额语义，对齐内置 HTTP 下载器）。
// 匿名分享路径**整体失败**（resolve 失败/无直链/未知大小）时委托 Fallback 降级下载器
// （设计 §1.2：分享直链任何失败不阻断任务）；无 Fallback 则如实上报错误。
func (d *HybridDownloader) DownloadWithWriter(ctx context.Context, source, destPath string, onProgress downloader.ProgressFunc, sinkFactory downloader.SinkFactory) (*Result, error) {
	// 归一 keepshare 镜像 → 真实分享 URL（否则匿名 resolve 用容器 id 恒 NOT_FOUND）
	source = d.normalizeSource(ctx, source)
	shareID, err := parseShareID(source)
	if err != nil {
		return nil, err
	}
	d.log.Info("hybrid download start", "share", shareID)
	// ① 匿名 resolve（拿分享直链 + 文件元信息）
	meta, err := d.resolver.Resolve(ctx, source)
	if err != nil {
		d.metricsInc(func(m *HybridMetrics) { m.ShareResolveFailed.Add(1) })
		return d.fallbackDownload(ctx, source, destPath, onProgress, sinkFactory,
			fmt.Errorf("hybrid resolve %s: %w", shareID, err))
	}
	// 目标文件：无 spx_target ⇒ 最大视频（既有）；有 ⇒ 按名选中（分卷全套）
	target := pickShareFileByTarget(meta.Files, parseShareTarget(source))
	if target == nil || target.DirectLink == "" {
		if parseShareTarget(source) != "" {
			d.metricsInc(func(m *HybridMetrics) { m.ShareResolveFailed.Add(1) })
			return d.fallbackDownload(ctx, source, destPath, onProgress, sinkFactory,
				fmt.Errorf("hybrid: share %s has no direct link for target %q", shareID, parseShareTarget(source)))
		}
		d.metricsInc(func(m *HybridMetrics) { m.ShareResolveFailed.Add(1) })
		return d.fallbackDownload(ctx, source, destPath, onProgress, sinkFactory,
			fmt.Errorf("hybrid: no share direct link for %s", shareID))
	}
	// 日志卫生：只记目标文件 ID，不记直链 URL（签名 URL 进日志是泄露面，round-7）。
	d.log.Info("hybrid target", "share", shareID, "id", target.ID)

	total := target.Size
	if total <= 0 {
		return d.fallbackDownload(ctx, source, destPath, onProgress, sinkFactory,
			fmt.Errorf("hybrid: unknown total size for %s", shareID))
	}
	// ②-⑥ 分片规划/预分配/并行下载/校验/删除
	dc := &downloadCtx{
		currentTotal: total, lease: NewRestoreLease(d.api, d.pool, d.autoDelete, d.log),
		shareID: shareID, sourceURL: source, target: target, destPath: destPath, onProgress: onProgress,
		chunkProgress: d.chunkProgress,
		accounted:     make(map[string]string),
		startedAt:     time.Now(),
	}
	// 续传进度基准：读 .hybrid manifest 累计已完成 chunk 字节，预置 prog——
	// 恢复时已完成 chunk 被 filterChunks 跳过，若 prog 从 0 起进度回调会从头计数
	// （实际续传是生效的，只是显示从 0 开始）。预置后进度从已完成处继续。
	if _, tok := parseShareIDWithToken(source); tok != "" {
		dc.shareToken = tok // round-11：token 分享的 re-resolve 需带 token
	}
	// 多账号运行时对账（round-14）：CLI 运行期 `sproxy pikpak account add/remove` 写入 secrets
	// 卷后经 RefreshAccounts 生效——与旧下载器 download() 一致（否则 hybrid 池固定为启动快照，
	// F5/接线不对称：CLI 添加账号后旧下载器可用、hybrid 不识别）。List 失败用现有列表继续。
	if d.pool != nil {
		if rerr := d.pool.RefreshAccounts(ctx); rerr != nil {
			d.log.Warn("hybrid refresh accounts", "err", rerr)
		}
	}
	return d.runHybrid(ctx, dc, sinkFactory)
}

// DriveFileRequest 是「下载账号网盘里已有文件」的请求（复用 hybrid 账号区分片内核）。
//
// 与分享下载的差别只有一处：文件已在网盘，**全部字节走账号区**（shareEnd = 0）——
// 分片规划/manifest 续传/GCID 权威校验/临时文件原子 rename 完全复用 runHybrid，
// 不另写下载实现（用户裁定 2026-10-28：pikget 生产路径已验证，禁止重复实现）。
type DriveFileRequest struct {
	FileID      string // 账号网盘文件 ID（每 chunk 经 api.DownloadLink 取新 FETCH 直链）
	FileName    string
	Hash        string // 官方 hash（GCID）；非空时做权威校验
	Size        int64
	DestPath    string
	OnProgress  downloader.ProgressFunc
	SinkFactory downloader.SinkFactory
	// 源文件时间（网盘 API 带外；零值 = 未知）。转存产物 mtime 用 ModifiedTime。
	CreatedTime  time.Time
	ModifiedTime time.Time
}

// DownloadDriveFile 用账号区 Range 分片下载账号网盘文件（manifest 断点续传）。
func (d *HybridDownloader) DownloadDriveFile(ctx context.Context, req DriveFileRequest) (*Result, error) {
	if req.FileID == "" || req.Size <= 0 || req.DestPath == "" {
		return nil, fmt.Errorf("hybrid drive: invalid request (id=%q size=%d dest=%q)", req.FileID, req.Size, req.DestPath)
	}
	dc := &downloadCtx{
		currentTotal: req.Size,
		lease:        NewRestoreLease(d.api, d.pool, d.autoDelete, d.log),
		shareID:      "", // drive 模式无分享身份（manifest 源身份用 FileID）
		sourceURL:    "",
		target: &ShareFile{ID: req.FileID, Name: req.FileName, Hash: req.Hash, Size: req.Size,
			CreatedTime: req.CreatedTime, ModifiedTime: req.ModifiedTime},
		destPath:      req.DestPath,
		onProgress:    req.OnProgress,
		chunkProgress: d.chunkProgress,
		accounted:     make(map[string]string),
		startedAt:     time.Now(),
	}
	// drive 模式：文件 id 已在网盘 → 直接复用（不转存、不删副本）。
	dc.reusedID = req.FileID
	return d.runHybridWithShareEnd(ctx, dc, req.SinkFactory, 0)
}

// normalizeSource 归一分享源（keepshare 镜像 → 真实 mypikpak URL）；失败时原样返回
// （调用方后续 resolve 报错可见；下载器不能阻断非分享 URL 的通用路径）。
func (d *HybridDownloader) normalizeSource(ctx context.Context, source string) string {
	if d.normalizer == nil {
		return source
	}
	out, err := d.normalizer.NormalizeShareSource(ctx, source)
	if err != nil {
		d.log.Warn("hybrid keepshare 归一失败（按原样继续，resolve 会报 NOT_FOUND）", "err", err)
		return source
	}
	if out != source {
		d.log.Info("hybrid share source normalized", "from", source[:min(len(source), 90)], "to", out[:min(len(out), 90)])
	}
	return out
}

// fallbackDownload 匿名路径整体失败时委托降级下载器（设计 §1.2）；无降级则返回原错误。
func (d *HybridDownloader) fallbackDownload(ctx context.Context, source, destPath string, onProgress downloader.ProgressFunc, sinkFactory downloader.SinkFactory, err error) (*Result, error) {
	if d.fallback == nil {
		return nil, err
	}
	d.metricsInc(func(m *HybridMetrics) { m.FallbackTotal.Add(1) }) // round-8：整任务降级可观测
	d.log.Warn("hybrid anonymous path failed, delegating to fallback downloader", "err", err)
	if wd, ok := d.fallback.(downloader.WriterDownloader); ok {
		return wd.DownloadWithWriter(ctx, source, destPath, onProgress, sinkFactory)
	}
	return d.fallback.Download(ctx, source, destPath, onProgress)
}

// runHybrid 执行混合下载主体（分享区 + 账号区分片并行）。

// hybridSinkReplay 把已落盘文件重放进 sink（配额记账；失败清理转存副本）。
func (d *HybridDownloader) hybridSinkReplay(ctx context.Context, dc *downloadCtx, sinkFactory downloader.SinkFactory) error {
	fi, statErr := os.Stat(dc.destPath)
	if statErr != nil {
		return fmt.Errorf("hybrid stat for sink: %w", statErr)
	}
	sink, sinkErr := sinkFactory(discardWriter{}, fi.Size(), false)
	if sinkErr != nil {
		return sinkErr
	}
	if replayErr := replayFileIntoSink(dc.destPath, sink); replayErr != nil {
		sink.Finish(false, 0)
		dc.lease.Release(ctx) // 🟡：sink 重放失败也清理转存（AutoDelete 语义）
		return replayErr
	}
	sink.Finish(true, 0)
	return nil
}

// prepareManifest 加载/创建 manifest 并预置续传进度基准（已完成 chunk/子块字节入 prog）。
// chunkSize 为 in/out：manifest 已记录几何 ⇒ 沿用旧值（续传必须同几何）；否则回填新值。
func (d *HybridDownloader) prepareManifest(dc *downloadCtx, shareEnd int64, chunkSize *int64) *hybridManifest {
	manifest := d.loadValidManifest(dc.destPath, dc.shareID, dc.target)
	if manifest != nil {
		if manifest.ChunkSize > 0 {
			*chunkSize = manifest.ChunkSize // 续传沿用旧几何（防 offset 错位跳过错误区间）
		} else {
			manifest.ChunkSize = *chunkSize // 旧 manifest 无几何：沿用本次（与旧行为一致）
		}
	}
	// 两文件配套出现：开始下载立刻创建空 manifest——中断/退出也 .hybrid 与
	// .hybrid.downloading 成对存在（直观可续）。已有同源 manifest 保留（崩溃续传）。
	if manifest == nil {
		manifest = d.initManifest(dc, shareEnd, *chunkSize)
	} else if manifest.ChunkSize != *chunkSize {
		*chunkSize = manifest.ChunkSize
	}
	// 子块位图内存镜像（续传只补缺失子块）。
	dc.manifestMu.Lock()
	dc.masks = make(map[int64]uint64, len(manifest.Blocks))
	maps.Copy(dc.masks, manifest.Blocks)
	dc.manifest = manifest // 内存镜像复用（后续写盘不再全量读盘）
	dc.manifestMu.Unlock()
	// 续传进度基准：整块完成 + 部分完成的子块字节都计入（进度不从 0 重来）。
	var done int64
	for _, ln := range manifest.Chunks {
		done += ln
	}
	for off, mask := range manifest.Blocks {
		// 子块完成字节按 **chunk 实际长度**钳制（尾块不足 1MiB 时不再虚增进度）。
		chunkLen := *chunkSize
		if remain := dc.currentTotal - off; remain < chunkLen {
			chunkLen = remain
		}
		if chunkLen <= 0 {
			continue
		}
		got := int64(bits.OnesCount64(mask)) * hybridSubBlockSize
		done += min(got, chunkLen)
	}
	if done > dc.currentTotal {
		done = dc.currentTotal
	}
	dc.prog.Store(done)
	return manifest
}

// verifyHybridGCID 对临时文件做 GCID 权威复算（候选分块命中官方 hash → true）。
// 未命中 → 清理转存副本（G4：失败不留 6GB 空间）并返回错误（不冒充成功）。
func (d *HybridDownloader) verifyHybridGCID(ctx context.Context, dc *downloadCtx) (bool, error) {
	if dc.target.Hash == "" {
		return false, nil // 无权威 hash：不校验（回落本地自洽）
	}
	matched, gerr := integrity.VerifyGCIDStats(dc.working, integrity.GCIDCandidates, dc.target.Hash, d.gcidStats)
	if gerr != nil {
		return false, fmt.Errorf("hybrid gcid verify: %w", gerr)
	}
	if !matched {
		dc.lease.Release(ctx) // G4：校验失败也清理转存副本（AutoDelete 语义）
		return false, fmt.Errorf("hybrid integrity check failed: %w (file gcid != target %s)", ErrIntegrityMismatch, dc.target.Hash)
	}
	d.log.Info("hybrid integrity verified (gcid match)")
	return true, nil
}

func (d *HybridDownloader) runHybrid(ctx context.Context, dc *downloadCtx, sinkFactory downloader.SinkFactory) (*Result, error) {
	// 416 边界探测再分界：shareEnd = min(探测边界, total×shareRatio)。
	// 分享直链实际可下 ~55%（实测 750MB/1.28GB），但恒 ≤0.5 上限（防 PikPak 收紧）；
	// 探测边界 < ratio 上限时用探测值（分享区可下更多免配额）。
	shareEnd := d.computeShareEnd(ctx, dc.target, dc.currentTotal)
	res, err := d.runHybridWithShareEnd(ctx, dc, sinkFactory, shareEnd)
	if err == nil || !errors.Is(err, ErrIntegrityMismatch) || !d.resetOnMismatch {
		return res, err
	}
	// **GCID 失配 ⇒ 残留续传状态可能已被污染，必须清掉从零重下**（2026-11-25 事故）。
	// 事故经过：任务跨重启反复续传同一 .hybrid 工作文件 + manifest；被标记"已完成"的分块不再重取，
	// 最终字节与权威 GCID 不符（同源同参数，清状态重下即通过 ⇒ 证明是状态污染而非内容变化）。
	// 只重试一次：仍失配则交由上层按 content_mismatch 保留产物 + 转人工（不静默）。
	d.log.Warn("hybrid gcid mismatch，清理续传状态后从零重下", "dest", dc.destPath)
	if cerr := resetHybridState(dc.destPath); cerr != nil {
		return nil, fmt.Errorf("%w（清理残留续传状态失败: %v）", err, cerr)
	}
	dc.prog.Store(0)
	dc.chunkOffsets = nil
	return d.runHybridWithShareEnd(ctx, dc, sinkFactory, shareEnd)
}

// resetHybridState 清理混合下载的**续传状态**：工作文件（含预分配空洞）+ manifest。
//
// 为什么需要（2026-11-25）：manifest 把"曾写入过的分块"视为已完成；一旦某次写入的字节有误
// （崩溃/断线/账号回落异常），后续所有续传都会跳过该分块 ⇒ 永远拼不出正确内容。
// GCID 失配是"内容不可信"的强信号，此时唯一可靠做法是丢弃状态从头再来。
func resetHybridState(destPath string) error {
	working := WorkingPath(destPath)
	if err := os.Remove(working); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove working %s: %w", working, err)
	}
	if mp := ManifestPath(destPath); mp != "" {
		if err := os.Remove(mp); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove manifest %s: %w", mp, err)
		}
	}
	return nil
}

// runHybridWithShareEnd 是 runHybrid 的主体（shareEnd 由调用方给定）：
// 分享下载用 computeShareEnd 结果；账号网盘文件下载（DownloadDriveFile）传 0（全账号区）。
func (d *HybridDownloader) runHybridWithShareEnd(ctx context.Context, dc *downloadCtx, sinkFactory downloader.SinkFactory, shareEnd int64) (*Result, error) {
	integrityVerified := false // GCID 权威复算命中标记（Result 三态用）
	// 写盘目标：临时文件 destPath + ".hybrid.downloading"（分片 WriteAt 全落这里，
	// 完成并校验通过后才 rename 到最终 destPath）。manifest 随临时文件（destPath+".hybrid"
	// 不变——源身份/恢复逻辑零改动）。
	dc.working = WorkingPath(dc.destPath)
	// WorkPaths 超长名会把文件名拆成「子目录 + 文件段」→ 子目录可能尚不存在，
	// 下载开始前先 MkdirAll（preallocate 打开文件前目录必须存在）。
	if err := ensureWorkDir(dc.working); err != nil {
		return nil, err
	}
	// chunk 几何：显式配置优先；0 ⇒ 按总大小自适应（≤20 行）。续传时沿用 manifest 记录的几何。
	chunkSize := d.chunkSize
	if chunkSize <= 0 {
		chunkSize = adaptiveChunkSize(dc.currentTotal)
	}
	dc.shareEnd = shareEnd
	dc.onChunk = downloader.ChunkProgressFrom(ctx)
	// 崩溃恢复：读 manifest（源身份 + 工作文件一致性 + 零尾扫描），缺失则创建空 manifest
	// （两文件配套），续传进度基准预置 prog。抽 helper 控制认知复杂度。
	// **必须在 preallocate 之前**：预分配会让「工作文件存在且大小=total」恒真——先分配再校验，
	// 「成品已改名 + manifest 残留」这类异常状态会通过校验 → 跳过全部缺失分片 →
	// 产出大小正确但内容残缺的文件（静默损坏）。
	manifest := d.prepareManifest(dc, shareEnd, &chunkSize)
	dc.chunkSize = chunkSize
	d.log.Info("hybrid plan", "total", dc.currentTotal, "share_end", shareEnd, "chunk", chunkSize)
	chunks := planChunks(0, dc.currentTotal, shareEnd, chunkSize)
	d.log.Info("hybrid chunks", "count", len(chunks))
	dc.chunkOffsets = make([]int64, 0, len(chunks))
	for _, c := range chunks {
		dc.chunkOffsets = append(dc.chunkOffsets, c.offset)
	}
	// 进度日志（audit WAL）：恢复已完成分片 + 后续逐片落盘（用户裁定 2026-10-28）。
	// 失败不阻断下载（日志是增强能力，manifest 仍是主路径）。
	d.attachJournal(ctx, dc, manifest)
	if dc.journal != nil {
		defer func() { _ = dc.journal.Close() }()
	}
	if err := preallocate(dc.working, dc.currentTotal); err != nil {
		return nil, fmt.Errorf("hybrid preallocate: %w", err)
	}
	if err := d.runChunks(ctx, dc, chunks, shareEnd, manifest); err != nil {
		// G4：失败路径也清理已转存副本（AutoDelete 语义——失败任务不留 6GB 空间占用）。
		dc.lease.Release(ctx)
		return nil, err
	}
	d.log.Info("hybrid chunks done")
	checksum, err := hashx.SHA256File(dc.working)
	if err != nil {
		return nil, fmt.Errorf("hybrid hash: %w", err)
	}
	// C2 最终完整性校验：**GCID 权威复算**（PikPak file hash 是 GCID = sha1(concat(sha1(分块)))）。
	// 抽 helper 控制认知复杂度（gocognit）——命中权威 → ModeAuthority；未命中 → 报错。
	var verifyErr error
	integrityVerified, verifyErr = d.verifyHybridGCID(ctx, dc)
	if verifyErr != nil {
		return nil, verifyErr
	}
	// 校验通过 → 临时文件原子 rename 到最终 destPath（同目录原子；跨 FS 回退 copy+remove）。
	if err := os.Rename(dc.working, dc.destPath); err != nil {
		return nil, fmt.Errorf("hybrid finalize rename: %w", err)
	}
	// 定稿后才清 manifest（此前在 verify 之前删 → 校验失败即丢续传信息，重跑只能全量重下）。
	removeManifest(dc.destPath)
	// 提交记录（必须在产物落定之后）：恢复协调器据此跳过已完成下载。
	d.commitJournal(ctx, dc)
	// sink 记账：sinkFactory 非空时把已落盘文件重放进 sink（配额语义）。
	if sinkFactory != nil {
		if serr := d.hybridSinkReplay(ctx, dc, sinkFactory); serr != nil {
			return nil, serr
		}
	}
	dc.lease.Release(ctx)
	// 注意：Checksum 是**本地落盘文件的 SHA-256**（自证文件未被篡改/续传拼错），
	// 不是源身份哈希（源身份校验用 GCID 与 target.Hash 比对，已在上方 verify 完成）。
	// 消费方若拿本字段比对源 hash 会误判——仅作本地完整性指纹。
	res := &Result{Size: dc.currentTotal, Checksum: checksum, ChecksumAlgorithm: downloader.IntegrityChecksumSHA256,
		ModTime:           sourceModTime(dc.target, dc.startedAt),
		SourceCreatedTime: sourceCreatedTime(dc.target),
		StartedAt:         dc.startedAt,
		FinishedAt:        time.Now(),
		AnonymousBytes:    dc.anonBytes.Load(),
		AccountBytes:      dc.acctBytes.Load()}
	res.BytesPerSecond = averageBPS(res.StartedAt, res.FinishedAt, res.AnonymousBytes+res.AccountBytes)
	// 完整性三态（与旧 PikpakDownloader finalizeDownload 一致）：
	//   GCID 权威命中（① 态）→ ModeAuthority + 带外权威 hash——语义校验管道据此
	//   识别 hybrid 产出为权威可信，不再重复复算；
	//   未命中 → 显式 ModeLocalOnly（② 态本地自洽，由语义校验器兜底）——
	//   不保持零值 ModeUnknown（语义不明，审计面不一致）。
	if dc.target.Hash != "" && integrityVerified {
		res.Integrity = downloader.ModeAuthority
		res.AuthorityHash = dc.target.Hash
		res.AuthorityHashAlgorithm = downloader.IntegrityAlgPikpakGCID // 下载方声明
	} else {
		res.Integrity = downloader.ModeLocalOnly
	}
	return res, nil
}

// runChunks 并行执行所有 chunk：**分享区与账号区分池并行**（互不阻塞）——
// 分享直链 CDN 对连续 Range 限速（实测每请求 ~4s），账号区单独 pool 可同时下，
// 避免账号区被分享区排队阻塞（总时长 ≈ max(分享区, 账号区) 而非两者之和）。
func (d *HybridDownloader) runChunks(ctx context.Context, dc *downloadCtx, chunks []chunk, shareEnd int64, manifest *hybridManifest) error {
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	// fail-fast：首个分片失败即取消其余分片——不再白耗带宽/账号配额，也避免「部分分片继续写盘
	// 但任务已注定失败」；已下分片仍在 manifest（可续传）。
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	chunks = filterChunks(chunks, manifest) // 崩溃恢复：跳过已完成
	d.emitPendingChunks(dc, chunks)         // per-chunk pending 事件（进度条先行注册行）
	// **每 source 单 worker 并发**（用户明示）：同一 source（share 匿名直链/单账号直链）
	// 内部限速（CDN/账号级），并发无叠加收益；**不同 source 之间真正并行**。
	// 实现：share 源 sem(1) + acct 源 sem(1)（单账号/未细分账号）；多账号时
	// downloadAccountChunkMulti 内再按账号 Select 后 per-account 串行（不同账号并发）。
	// 首个错误记录 + fail-fast 取消（闭包抽离，降认知复杂度）。
	recordErr := func(c chunk, cerr error) {
		mu.Lock()
		first := firstErr == nil
		if first {
			firstErr = &ChunkError{Offset: c.offset, Length: c.length, Err: cerr}
		}
		mu.Unlock()
		if first {
			cancel() // 首个失败即取消其余分片（不再白耗带宽/配额）
		}
	}
	shareSem := make(chan struct{}, 1)
	acctSem := make(chan struct{}, 1)
	// **先 spawn 全部 goroutine**，各自在 goroutine 内 acquire 对应池——循环内同步
	// acquire（FIFO 阻塞）会把账号 chunk 排在分享 chunk 之后（顺序化）。
	// 现在 share 满时循环立即推进到账号 chunk，双源真正并行（总时长 ≈ max(分享, 账号)）。
	for _, c := range chunks {
		wg.Add(1)
		sem := shareSem
		if c.offset >= shareEnd {
			sem = acctSem
		}
		go func(c chunk, sem chan struct{}) {
			defer wg.Done()
			d.runChunkWithSem(cctx, dc, c, shareEnd, sem, recordErr)
		}(c, sem)
	}
	wg.Wait()
	return firstErr
}

// emitPendingChunks 为待下载分片发 pending 事件（per-chunk 回调；pikget 据此注册所有分片行）。
func (d *HybridDownloader) emitPendingChunks(dc *downloadCtx, chunks []chunk) {
	if dc.chunkProgress == nil {
		return
	}
	for _, c := range chunks {
		dc.chunkProgress(ChunkInfo{
			Index: dc.chunkIndex(c.offset), Offset: c.offset, Length: c.length,
			Source: d.chunkSource(dc, c), Phase: "pending", Done: 0, Total: c.length,
		})
	}
}

// runChunkWithSem 在并发槽内下载单个分片：取槽（响应 fail-fast 取消）→ 下载 → 错误上报。
func (d *HybridDownloader) runChunkWithSem(cctx context.Context, dc *downloadCtx, c chunk, shareEnd int64, sem chan struct{}, onErr func(chunk, error)) {
	if !acquireOrDone(cctx, sem) {
		return // fail-fast 已取消：未开始的分片直接跳过（不发事件）
	}
	defer func() { <-sem }()
	if cerr := d.downloadOneChunk(cctx, dc, c, shareEnd); cerr != nil {
		d.metricsInc(func(m *HybridMetrics) { m.AccountSegmentFailed.Add(1) })
		onErr(c, cerr)
	}
}

// acquireOrDone 获取并发槽；ctx 结束时返回 false（fail-fast 后未开始的分片直接跳过）。
func acquireOrDone(ctx context.Context, sem chan struct{}) bool {
	select {
	case sem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// downloadOneChunk 单个 chunk：**按 1MiB 子块区间驱动**（只下未完成子块）。
//
// 子块续传（用户 2026-11-26）：chunk 内位图记录已完成子块 ⇒ 中断后仅补缺失子块，
// 不再整 chunk 重下（接近完成时此前浪费可达 chunkSize-1MiB）。
// 每个未完成**连续区间**合并成一次 Range 请求（减少请求数）；区间跨越分享/账号边界时
// 按边界拆成两段分别下载（边界允许落在子块内部，**分享优先**）。
func (d *HybridDownloader) downloadOneChunk(ctx context.Context, dc *downloadCtx, c chunk, shareEnd int64) error {
	idx := dc.chunkIndex(c.offset)
	d.chunkPhase(dc, idx, c, "downloading", 0, nil)
	runs := subRuns(c, dc.subMask(c.offset))
	var done int64
	for _, run := range runs {
		if cerr := d.downloadRun(ctx, dc, run, shareEnd); cerr != nil {
			if ctx.Err() != nil {
				// fail-fast 取消的兄弟分片：区别于真失败（进度条显示 cancelled，不误报 failed）。
				d.chunkPhase(dc, idx, c, "cancelled", done, cerr)
			} else {
				d.chunkPhase(dc, idx, c, "failed", done, cerr)
			}
			return cerr
		}
		done += run.length
		d.markSub(ctx, dc, c, run) // 位图落盘；整块完成时转 Chunks + WAL
		d.chunkPhase(dc, idx, c, "downloading", done, nil)
	}
	d.chunkPhase(dc, idx, c, "done", c.length, nil)
	return nil
}

// downloadRun 下载一个未完成子块区间：按 shareEnd 拆分并**分享优先**（分享能下的一律走分享，
// 只有分享不可达的字节才走账号）。
func (d *HybridDownloader) downloadRun(ctx context.Context, dc *downloadCtx, run chunk, shareEnd int64) error {
	runEnd := run.offset + run.length
	switch {
	case runEnd <= shareEnd:
		return d.downloadSegment(ctx, dc, run, true)
	case run.offset >= shareEnd:
		return d.downloadSegment(ctx, dc, run, false)
	default:
		// 边界落在该区间内部：前半分享、后半账号（**边界可落在 1MiB 子块内部**）。
		sharePart := chunk{offset: run.offset, length: shareEnd - run.offset}
		acctPart := chunk{offset: shareEnd, length: runEnd - shareEnd}
		if err := d.downloadSegment(ctx, dc, sharePart, true); err != nil {
			return err
		}
		return d.downloadSegment(ctx, dc, acctPart, false)
	}
}

// downloadSegment 下载一段字节：share=true 走匿名分享直链（失败降级账号），false 走账号区。
func (d *HybridDownloader) downloadSegment(ctx context.Context, dc *downloadCtx, seg chunk, share bool) error {
	if !share {
		if err := d.downloadAccountChunk(ctx, dc, seg); err != nil {
			return err
		}
		dc.acctBytes.Add(seg.length)
		return nil
	}
	if err := d.downloadShareChunk(ctx, dc, seg); err == nil {
		dc.anonBytes.Add(seg.length) // 匿名（免账号配额）通道
		return nil
	} else {
		d.metricsInc(func(m *HybridMetrics) { m.ShareSegmentFailed.Add(1); m.DowngradeTotal.Add(1) })
		d.log.Warn("hybrid share segment failed, downgrade to account", "offset", seg.offset, "err", err)
	}
	if err := d.downloadAccountChunk(ctx, dc, seg); err != nil {
		return err
	}
	dc.acctBytes.Add(seg.length) // 分享区降级到账号通道
	return nil
}

// subMask 返回 chunk 已完成子块位图（内存镜像；nil 安全）。
func (dc *downloadCtx) subMask(offset int64) uint64 {
	dc.manifestMu.Lock()
	defer dc.manifestMu.Unlock()
	return dc.masks[offset]
}

// markStreamedSubBlocks 把**本次已完整写入**的 1MiB 子块记入位图（流式打点）。
//
// seg 是当前正在写的区间（chunk 或按分享/账号边界拆出的段），done 是它已写入的字节数。
// 只标记**完全落在已写范围内**的子块：跨越段边界/未写满的子块留给 run 结束时的 markSub，
// 因此本函数永不"提前"把半个子块当完成。
func (d *HybridDownloader) markStreamedSubBlocks(dc *downloadCtx, seg chunk, done int64) {
	if dc == nil || done <= 0 || dc.chunkSize <= 0 {
		return
	}
	writtenEnd := seg.offset + done
	// 全局 1MiB 网格（chunkSize 是 2^k MiB ⇒ chunk 偏移对齐网格，子块网格与全文件一致）。
	first := (seg.offset + hybridSubBlockSize - 1) / hybridSubBlockSize * hybridSubBlockSize
	for start := first; start+hybridSubBlockSize <= writtenEnd; start += hybridSubBlockSize {
		d.markSubAbs(dc, start)
	}
}
