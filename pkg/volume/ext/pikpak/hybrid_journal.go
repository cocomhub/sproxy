// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// hybrid_journal.go 承载进度 journal：提交/挂载/恢复、掩码合并、分块完成标记、
// 零尾块清理与 manifest 归档。
package pikpak

import (
	"context"
	"encoding/json"
	"math/bits"
	"os"
	"time"
)

// commitJournal 写下载完成的提交记录（失败仅告警：不影响产物已交付的事实）。
func (d *HybridDownloader) commitJournal(ctx context.Context, dc *downloadCtx) {
	if dc == nil || dc.journal == nil {
		return
	}
	if merr := dc.journal.MarkDone(ctx); merr != nil {
		d.log.Warn("hybrid journal mark done failed", "err", merr)
	}
}

// attachJournal 为本次下载开启进度日志并**合并已完成分片**（WAL 先于 manifest 丢失也能续传）。
//
// 源一致性判据：WAL 记录的 share/file/hash/total 与本次目标一致才合并；不一致视为另一次
// 下载（同一目标路径换了源）→ 不合并（避免把旧内容的分片当已完成）。
func (d *HybridDownloader) attachJournal(ctx context.Context, dc *downloadCtx, manifest *hybridManifest) {
	if d.journalFactory == nil {
		return
	}
	key := dc.shareID
	if key == "" {
		key = dc.target.ID
	}
	j, err := d.journalFactory(dc.destPath, key)
	if err != nil || j == nil {
		if err != nil {
			d.log.Warn("hybrid journal unavailable", "err", err)
		}
		return
	}
	dc.journal = j
	d.recoverFromJournal(ctx, dc, manifest, j)
	// 源身份落盘（含 total/chunk 尺寸，供下次恢复校验）。
	if rerr := j.RecordSource(ctx, ProgressState{
		ShareID: dc.shareID, FileID: dc.target.ID, Hash: dc.target.Hash,
		Total: dc.currentTotal, ChunkSize: d.chunkSize,
	}); rerr != nil {
		d.log.Warn("hybrid journal record source failed", "err", rerr)
	}
}

// recoverFromJournal 决定是否把 WAL 已完成分片并入 manifest。
//
// **安全前提**（覆盖审计 2026-10-28）：只有「数据工作文件存在且大小 == total」时，WAL 的
// 分片才是可复用的——否则分片字节已不存在，合并会导致跳过分片 ⇒ 预分配零洞 ⇒ 完整性校验
// 必失败（且每次重试重复该失败，下载永久不可成功）。此时必须 Reset 作废 WAL 并全量重下。
func (d *HybridDownloader) recoverFromJournal(ctx context.Context, dc *downloadCtx, manifest *hybridManifest, j ProgressJournal) {
	st, lerr := j.Load(ctx)
	if lerr != nil {
		d.log.Warn("hybrid journal load failed", "err", lerr)
		return
	}
	switch {
	case st.Finished:
		// 上一轮已交付（提交记录）→ 本次是重新下载：起新代际，避免旧分片干扰。
		d.resetJournal(ctx, j, "previous run finished")
	case !d.journalStateMatches(dc, &st):
		if len(st.Done) > 0 {
			d.log.Warn("hybrid journal source mismatch, discard recovered chunks",
				"journal_total", st.Total, "target_total", dc.currentTotal)
			d.resetJournal(ctx, j, "source mismatch")
		}
	case !workingFileMatches(dc.destPath, dc.currentTotal):
		// 工作文件缺失/尺寸不符 ⇒ WAL 分片不可信（数据已不在）→ 作废并全量重下。
		if len(st.Done) > 0 {
			d.log.Warn("hybrid journal working file missing, discard recovered chunks",
				"done", len(st.Done), "total", dc.currentTotal)
			d.resetJournal(ctx, j, "working file missing")
		}
	default:
		recovered := mergeJournalChunks(manifest, st.Done)
		// 子块位图（1MiB 子块续传的细粒度进度）：并入 manifest 与内存镜像。
		merged := d.mergeJournalMasks(dc, manifest, st.Masks)
		d.pruneRecoveredProgress(dc, manifest)
		if recovered > 0 || merged > 0 {
			writeManifest(dc.destPath, manifest)
			d.log.Info("hybrid journal recovered progress", "chunks", recovered, "sub_blocks", merged,
				"dest", dc.destPath)
		}
	}
}

// dropZeroTailBlocks 剔除「位图记为完成、但数据尾部连续为零」的子块（未 flush/零洞），
// 返回被剔除的块数。每块只读尾部一个窗口（与 dropZeroTailChunks 同一扫描器）。
func (d *HybridDownloader) dropZeroTailBlocks(dc *downloadCtx, m *hybridManifest) int {
	if m == nil || len(m.Blocks) == 0 || dc.chunkSize <= 0 {
		return 0
	}
	spans := subBlockSpans(m, dc)
	if len(spans) == 0 {
		return 0
	}
	suspect, err := ScanZeroTail(WorkingPath(dc.destPath), spans, ZeroScanOptions{})
	if err != nil {
		d.log.Warn("hybrid sub-block zero-tail scan failed, trust masks", "err", err)
		return 0
	}
	if len(suspect) == 0 {
		return 0
	}
	clearZeroBlockBits(dc, m, suspect)
	return len(suspect)
}

// pruneRecoveredProgress 剔除「记录为完成、但磁盘上是零洞」的恢复进度（分片 + 子块）。
//
// WAL 只保证**记录**落盘，数据未必已 flush（预分配位置仍是零）；流式打点还会把「刚写完、
// 尚未落盘」的 1MiB 记为完成。不剔除就会跳过零洞 ⇒ 最终 GCID 必失败，只能靠
// ResetOnGCIDMismatch 整文件重下（每次重试重复）。
func (d *HybridDownloader) pruneRecoveredProgress(dc *downloadCtx, manifest *hybridManifest) {
	if dropped := d.dropZeroTailChunksReturning(dc.destPath, manifest); len(dropped) > 0 {
		dc.manifestMu.Lock()
		for _, off := range dropped {
			delete(dc.masks, off)
			delete(manifest.Blocks, off)
		}
		dc.manifestMu.Unlock()
	}
	if cleared := d.dropZeroTailBlocks(dc, manifest); cleared > 0 {
		writeManifest(dc.destPath, manifest)
		d.log.Warn("hybrid journal sub-blocks dropped (zero tail, will re-download)", "count", cleared)
	}
}

// subBlockSpans 把位图里已完成的子块展开为扫描区间（尾部抽样用）。
func subBlockSpans(m *hybridManifest, dc *downloadCtx) []ChunkSpan {
	spans := make([]ChunkSpan, 0, len(m.Blocks))
	for off, mask := range m.Blocks {
		n := subBitCount(min(dc.chunkSize, dc.currentTotal-off))
		for i := range n {
			if mask&(uint64(1)<<uint(i)) == 0 {
				continue
			}
			start := off + int64(i)*hybridSubBlockSize
			if start >= dc.currentTotal {
				continue
			}
			spans = append(spans, ChunkSpan{Offset: start, Length: min(hybridSubBlockSize, dc.currentTotal-start)})
		}
	}
	return spans
}

// clearZeroBlockBits 清掉可疑子块的完成位（manifest 与内存镜像同步）。
func clearZeroBlockBits(dc *downloadCtx, m *hybridManifest, suspect []ZeroTailSuspect) {
	dc.manifestMu.Lock()
	defer dc.manifestMu.Unlock()
	for _, s := range suspect {
		chunkOff := s.Offset / dc.chunkSize * dc.chunkSize
		idx := (s.Offset - chunkOff) / hybridSubBlockSize
		if idx < 0 || idx >= 64 {
			continue
		}
		bit := ^(uint64(1) << uint(idx))
		m.Blocks[chunkOff] &= bit
		dc.masks[chunkOff] &= bit
	}
}

// mergeJournalMasks 把 WAL 的子块位图并入 manifest.Blocks 与 dc.masks（按位 OR，取更完整的一侧）。
// 返回合并（新增或扩大）的 chunk 数。调用方随后统一 writeManifest。
func (d *HybridDownloader) mergeJournalMasks(dc *downloadCtx, manifest *hybridManifest, masks map[int64]uint64) int {
	if len(masks) == 0 {
		return 0
	}
	dc.manifestMu.Lock()
	defer dc.manifestMu.Unlock()
	if manifest.Blocks == nil {
		manifest.Blocks = map[int64]uint64{}
	}
	if dc.masks == nil {
		dc.masks = map[int64]uint64{}
	}
	merged := 0
	var addedBytes int64
	for off, mask := range masks {
		if manifest.Chunks[off] > 0 {
			continue // 整块已完成，位图无意义
		}
		prev := manifest.Blocks[off]
		next := prev | mask
		if next != prev {
			merged++
			addedBytes += int64(bits.OnesCount64(next&^prev)) * hybridSubBlockSize
		}
		manifest.Blocks[off] = next
		dc.masks[off] |= mask
	}
	if addedBytes > 0 {
		// 进度基准同步（prepareManifest 在 WAL 合并**之前**计算过 done）：把 WAL 恢复的
		// 子块字节补进进度，避免续传时进度条倒退（钳制到总大小）。
		if cur := dc.prog.Load() + addedBytes; cur < dc.currentTotal {
			dc.prog.Store(cur)
		} else {
			dc.prog.Store(dc.currentTotal)
		}
	}
	return merged
}

// resetJournal 作废 WAL 历史进度（失败仅告警：最坏情况是下次仍不复用——不会静默损坏）。
func (d *HybridDownloader) resetJournal(ctx context.Context, j ProgressJournal, reason string) {
	if rerr := j.Reset(ctx); rerr != nil {
		d.log.Warn("hybrid journal reset failed", "reason", reason, "err", rerr)
	}
}

// journalStateMatches 校验 WAL 进度与本次下载是同一份内容。
func (d *HybridDownloader) journalStateMatches(dc *downloadCtx, st *ProgressState) bool {
	if st == nil {
		return false
	}
	if st.Total > 0 && st.Total != dc.currentTotal {
		return false
	}
	if st.FileID != "" && dc.target.ID != "" && st.FileID != dc.target.ID {
		return false
	}
	if st.Hash != "" && dc.target.Hash != "" && st.Hash != dc.target.Hash {
		return false
	}
	// 分块几何不一致（2026-11-27 审查）：manifest 缺失时本次按自适应几何规划，而 WAL 的分片
	// 记录属于旧几何——offset 语义不再是同一区间。**小几何 WAL + 大几何规划**会让一个未完成
	// 的大分片被整块跳过（该段是零洞）⇒ GCID 必失败、每次重试重复，只能靠 ResetOnGCIDMismatch
	// 兜底重下。此处直接判"不可信"⇒ 作废 WAL，按新几何从零下（可预测、无静默损坏）。
	if st.ChunkSize > 0 && dc.chunkSize > 0 && st.ChunkSize != dc.chunkSize {
		return false
	}
	return true
}

// mergeJournalChunks 把 WAL 已完成分片并入 manifest；返回新增条数。
func mergeJournalChunks(manifest *hybridManifest, done map[int64]int64) int {
	if manifest == nil || len(done) == 0 {
		return 0
	}
	if manifest.Chunks == nil {
		manifest.Chunks = map[int64]int64{}
	}
	added := 0
	for off, ln := range done {
		if _, ok := manifest.Chunks[off]; ok {
			continue
		}
		manifest.Chunks[off] = ln
		added++
	}
	return added
}

// markChunkDone 原子记录 chunk 完成（追加到 manifest；首次记录源身份），并写进度 WAL。
func (d *HybridDownloader) markChunkDone(ctx context.Context, dc *downloadCtx, c chunk, src manifestSource) {
	dc.manifestMu.Lock()
	m := d.manifestLocked(dc, src)
	if m.Chunks == nil {
		m.Chunks = map[int64]int64{}
	}
	m.Chunks[c.offset] = c.length
	delete(m.Blocks, c.offset) // 整块完成 ⇒ 子块位图不再需要
	m.Source = src
	dc.subDirty = 0
	dc.lastPersistAt = time.Now()
	useJournal := dc.journal != nil
	if !useJournal {
		// 无 WAL（CLI 极简装配）：manifest 是唯一恢复依据 ⇒ 必须落盘。
		writeManifest(dc.destPath, m)
		dc.manifestWrites++
	}
	dc.manifestMu.Unlock()
	if !useJournal {
		return
	}
	// 有 WAL：**只追加一条记录**，不重写 manifest（2026-11-27 用户裁定：下载是连续操作，
	// 进程内只用内存；文件只在崩溃恢复时被读，绝大多数任务整个生命周期都读不到）。
	// 锁外执行：audit 写入可能 fsync，不应阻塞其它分片的 manifest 更新。
	if jerr := dc.journal.ChunkDone(ctx, c.offset, c.length); jerr != nil {
		// **只 Warn 一次**（持续故障时每块都 Warn 会刷屏，淹没真正的诊断信息）。
		dc.manifestMu.Lock()
		alreadyDegraded := dc.journalDegraded
		dc.manifestMu.Unlock()
		if !alreadyDegraded {
			d.log.Warn("hybrid journal chunk save failed, degrade to manifest writes", "offset", c.offset, "err", jerr)
		}
		d.manifestFallback(dc)
	}
}

// persistDegraded 在「WAL 不可用（持续失败）」时按**节流**写 manifest。
//
// 为什么需要（2026-11-27 审查）：`manifestFallback` 是**一次性**兜底——回落写完一次完整
// manifest 后，后续分片仍继续尝试 WAL；若 WAL **持续**失败，则**每个**分片都整文件重写
// manifest ⇒ 回到 #1342 要消除的 O(n²) 写放大（64 GiB / 1 MiB 子块 ⇒ 65536 次全量重写）。
//
// 降级后按与「无 WAL」路径**同一节流**（8 块 / 5s）写：进度仍然不丢（崩溃最多丢节流窗口内
// 的几块），写放大回到 O(n)。调用方必须持 dc.manifestMu。
func (d *HybridDownloader) persistDegraded(dc *downloadCtx) {
	if dc.manifest == nil {
		return
	}
	dc.subDirty++
	if dc.subDirty < subMaskPersistEvery && time.Since(dc.lastPersistAt) < subMaskPersistInterval {
		return
	}
	dc.subDirty = 0
	dc.lastPersistAt = time.Now()
	writeManifest(dc.destPath, dc.manifest)
	dc.manifestWrites++
}

// manifestFallback 在 WAL 写失败时把内存进度补写到 manifest（防止"只追加"路径丢恢复依据）。
func (d *HybridDownloader) manifestFallback(dc *downloadCtx) {
	dc.manifestMu.Lock()
	defer dc.manifestMu.Unlock()
	wasDegraded := dc.journalDegraded
	dc.journalDegraded = true
	if dc.manifest == nil {
		return
	}
	if !wasDegraded {
		// 首次降级：立刻写一次完整 manifest（把此前只存在于内存/WAL 的进度落盘，不留窗口）。
		writeManifest(dc.destPath, dc.manifest)
		dc.manifestWrites++
		return
	}
	// 持续降级：按节流写（否则每块全量重写 ⇒ O(n²) 回归）。
	d.persistDegraded(dc)
}

// removeManifest 完成时删除 manifest。
func removeManifest(destPath string) {
	_ = os.Remove(ManifestPath(destPath))
}

// reResolveLink 重新 resolve 拿新直链，并核对新目标与首次 target 一致（C3）。
// 返回新直链；不一致（ID/hash/size 变化）返回空（调用方放弃重试）。
func (d *HybridDownloader) reResolveLink(ctx context.Context, dc *downloadCtx) string {
	// round-8 Minor：RefreshLink 轻量重取**单文件**直链（shareDetail 一次 + 单 file_info），
	// 不再全量重列所有文件（大分享每次 chunk 重试 O(N)）；round-11：带 shareToken（token 分享）。
	link, hash, err := d.resolver.RefreshLink(ctx, dc.shareID, dc.target.ID, dc.shareToken)
	if err != nil {
		d.log.Warn("hybrid re-resolve failed, abort retry", "share", dc.shareID, "file", dc.target.ID, "err", err)
		return ""
	}
	// C3：重取后核对新直链内容一致（分享被换 → 拒绝重试，防与已成功 chunk 拼接混合损坏）。
	if dc.target.Hash != "" && hash != "" && hash != dc.target.Hash {
		d.log.Warn("hybrid re-resolve hash changed, abort retry", "old_hash", dc.target.Hash, "new_hash", hash)
		return ""
	}
	return link
}

// computeShareEnd 计算分享区边界：min(416 探测边界, total×shareRatio)。
// computeShareEnd 计算匿名分享区边界 shareEnd。
//
// 语义（用户裁定 2026-10-28）：
//   - **auto 模式（ShareRatio=0，默认）**：探测结果即边界（整文件可匿名 ⇒ shareEnd=total，
//     不浪费账号配额）；探测失败才回落 defaultShareRatioFallback×total；
//   - 显式比例模式：min(探测边界, ratio×total)（配置即上限）。
func (d *HybridDownloader) computeShareEnd(ctx context.Context, target *ShareFile, total int64) int64 {
	probed, perr := d.probeBoundary(ctx, target.DirectLink, total)
	if perr != nil {
		fallback := min(int64(float64(total)*d.shareRatio), total)
		d.log.Warn("hybrid boundary probe failed, use ratio fallback", "err", perr, "share_end", fallback)
		return fallback
	}
	if d.autoRatio {
		d.log.Info("hybrid boundary auto-probed", "total", total, "share_end", probed)
		return probed
	}
	shareEnd := min(int64(float64(total)*d.shareRatio), total)
	if probed < shareEnd {
		shareEnd = probed
		d.metricsInc(func(m *HybridMetrics) { m.BoundaryOvershoot.Add(1) })
	}
	d.log.Info("hybrid boundary probed", "total", total, "probed", probed, "share_end", shareEnd)
	return shareEnd
}

// loadValidManifest 读 manifest 并校验可用性（C4 源身份 + 工作文件一致性）：
//   - 源身份不一致（不同分享/文件）→ 归档旧 manifest，返回 nil（全量重下）；
//   - 工作文件缺失或大小 != total（用户实测状态：数据文件被改名成最终名后 manifest 残留）→
//     归档 manifest，返回 nil——绝不能凭 manifest 假装续传：跳过缺失分片会产出
//     「大小正确但内容残缺」的文件（静默损坏），且最终校验失败后反复重试。
//
// 归档（而非删除）到 .hybrid.stale：保留源身份/分片清单证据，rebuild 命令可据此定点修复。
func (d *HybridDownloader) loadValidManifest(destPath, shareID string, target *ShareFile) *hybridManifest {
	m := loadManifest(destPath)
	if m == nil {
		return nil
	}
	if !m.SourceMatches(shareID, target) {
		d.archiveManifest(destPath, "manifest source mismatch, full re-download", "manifest_source", m.Source.ShareID)
		return nil
	}
	if !workingFileMatches(destPath, m.Total) {
		d.archiveManifest(destPath, "working file missing or size mismatch, full re-download",
			"total", m.Total, "working", WorkingPath(destPath))
		return nil
	}
	// 记录一致还不够：磁盘上可能有「被跳过但未写入」的零洞（预分配让大小恒等于目标，
	// 崩溃/断电时 manifest 可能先于数据落盘）——零尾扫描剔除，交由本次下载补齐（自愈）。
	d.dropZeroTailChunks(destPath, m)
	return m
}

// dropZeroTailChunks 剔除「manifest 记录完成但磁盘上尾部连续为零」的分片（未写完）。
// 直接信任 manifest 会跳过这些块 → 大小正确但内容残缺（静默损坏）＋校验反复失败。
// 剔除后 markChunkDone 会重新记录，本次下载补下这些块。
func (d *HybridDownloader) dropZeroTailChunks(destPath string, m *hybridManifest) {
	d.dropZeroTailChunksReturning(destPath, m)
}

// dropZeroTailChunksReturning 同 dropZeroTailChunks，但返回被剔除的 chunk offset
// （WAL 合并路径要据此清掉对应的子块掩码，否则会被当作"部分完成"跳过重新下载）。
func (d *HybridDownloader) dropZeroTailChunksReturning(destPath string, m *hybridManifest) []int64 {
	if m == nil || len(m.Chunks) == 0 {
		return nil
	}
	// 用 manifest 自己记录的块长度（不是下载器当前 chunkSize——旧 manifest 可能是别的大小）。
	spans := make([]ChunkSpan, 0, len(m.Chunks))
	for off, ln := range m.Chunks {
		if ln <= 0 || off < 0 || off >= m.Total {
			continue
		}
		spans = append(spans, ChunkSpan{Offset: off, Length: min(ln, m.Total-off)})
	}
	suspect, err := ScanZeroTail(WorkingPath(destPath), spans, ZeroScanOptions{})
	if err != nil {
		d.log.Warn("hybrid manifest zero-tail scan failed, trust manifest", "err", err)
		return nil
	}
	if len(suspect) == 0 {
		return nil
	}
	dropped := make([]int64, 0, len(suspect))
	for _, s := range suspect {
		delete(m.Chunks, s.Offset)
		dropped = append(dropped, s.Offset)
	}
	d.log.Warn("hybrid manifest chunks dropped (zero tail, will re-download)", "count", len(suspect))
	writeManifest(destPath, m)
	return dropped
}

// writeManifest 落盘 manifest（错误忽略：进度文件问题只影响续传效率，不影响正确性）。
// writeManifest 原子写进度文件（tmp + rename）。
//
// 为什么必须原子（2026-11-27 审查）：此前是 `os.WriteFile`（截断 + 写入），崩溃/断电/被强杀
// 落在写入中途 ⇒ manifest 变成**截断的非法 JSON** ⇒ 下次 `loadManifest` 解析失败返回 nil ⇒
// 已完成的分片全部丢失（数小时的下载白跑）。tmp + rename 保证「要么旧版本、要么新版本」。
func writeManifest(destPath string, m *hybridManifest) {
	if m == nil {
		return
	}
	data, err := json.Marshal(m)
	if err != nil {
		return
	}
	path := ManifestPath(destPath)
	tmp := path + manifestTmpSuffix
	if werr := os.WriteFile(tmp, data, 0o644); werr != nil {
		_ = os.Remove(tmp)
		return
	}
	if rerr := os.Rename(tmp, path); rerr != nil {
		_ = os.Remove(tmp) // rename 失败清理 tmp；正式文件保持旧版本（不损坏）
	}
}

// manifestTmpSuffix 是 manifest 原子写的临时后缀（崩溃残留由 loadManifest 顺手清理）。
const manifestTmpSuffix = ".tmp"

// workingFileMatches 判断工作文件（临时文件）存在且大小与 manifest.Total 一致。
func workingFileMatches(destPath string, total int64) bool {
	if total <= 0 {
		return false
	}
	fi, err := os.Stat(WorkingPath(destPath))
	return err == nil && !fi.IsDir() && fi.Size() == total
}

// archiveManifest 把当前 manifest 归档为 .hybrid.stale（覆盖上一个归档）并告警——
// 保留进度证据供诊断/rebuild，不静默丢弃。
func (d *HybridDownloader) archiveManifest(destPath, reason string, args ...any) {
	d.log.Warn("hybrid "+reason, args...)
	_ = os.Rename(ManifestPath(destPath), StaleManifestPath(destPath)) // 仅留证据：失败不改变主流程（已 Warn）
}

// driveFileID 返回 FileMeta 的 ID（nil 安全，日志用）。

// idempotentRestored 幂等检查：网盘已有同名同大小且 hash 一致的转存 → 复用并记录，返回 (link, true)。
// 收敛：判据唯一实现在 restore_idempotent.go 的 checkRestoreCopy（与旧下载器共用）。
// acctName 为账号名（"" = 当前会话/单账号），用于按账号登记 AutoDelete 副本（多账号 Release 逐会话删）。
func (d *HybridDownloader) idempotentRestored(ctx context.Context, dc *downloadCtx, acctName string) (link, id string, ok bool) {
	rc := checkRestoreCopy(ctx, d.api, resolvedFileFromTarget(dc.target))
	if !rc.OK || rc.File == nil {
		return "", "", false
	}
	existing := rc.File
	// hash 双方都有且不等 → 拒绝复用（不同文件，防内容错配）。
	if dc.target.Hash != "" && existing.Hash != "" && existing.Hash != dc.target.Hash {
		d.log.Warn("hybrid restore skip rejected: hash mismatch",
			"id", existing.ID, "target_hash", dc.target.Hash, "drive_hash", existing.Hash)
		return "", "", false
	}
	// NH-P1 加固：只登记确认是 restore 副本的文件供 AutoDelete 删除（用户自有文件
	// 同内容 → 只复用、绝不登记删除——判据在 restore_idempotent.go 唯一实现）。
	if rc.IsRestoreCopy {
		dc.lease.TrackIn(acctName, existing.ID) // restore 副本（AutoDelete 时按账号会话 Release 永久删）
		// 已知限制（2026-10-05 评审记录，非本轮引入）：并发任务共享同一分享时，两任务可能
		// 都 idempotent 命中同一 restore 副本并各自 Track——先完成方 Release 删除后，
		// 后完成方在途 chunk 会失败。属跨任务协调问题（需 per-task 租约/删除引用计数）。
	} else {
		d.log.Info("hybrid restore reuse (non-restore-copy, skip delete registration)",
			"id", existing.ID, "name", existing.Name)
	}
	// 取直链（每次重取新链接防 TTL 过期；复用既有副本不 Track 删除——副本非本次新建）。
	link, lerr := d.api.DownloadLink(ctx, existing.ID)
	if lerr != nil {
		return "", "", false
	}
	return link, existing.ID, true
}
