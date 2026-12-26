// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// scan_resume.go：装配期索引全量扫描的**断点续扫**（2026-12-27）。
//
// 背景：远程卷（secretdata over 网盘）容器深、文件 meta 多时，首扫/重启恢复可达数分钟到
// 数十分钟，且大量外部调用易触发网盘限流（31034）。若进程中途重启/被杀，原实现从零重来，
// 重复下载/解密全部 meta。
//
// 方案（复用既有索引快照 + 审计 WAL，不新造持久化/恢复框架）：
//   - Phase 0（容器树列举）完成即写 `<IndexSnapshotPath>.scan`（Partial=true,
//     ScanPhase=containers，仅含容器清单）⇒ 重启直接跳过 dirContainers 递归列举；
//   - Phase 1（目录 meta 扫描）按批并发推进，周期写 Phase=dir_metas 检查点（DirScans +
//     已完成容器列表）⇒ 重启跳过已完成容器的列目录/解密；
//   - Phase 2（路径解析）完成后把目录状态写到同一 `.scan`（Partial=true, Phase=file_metas）；
//   - 文件 meta 阶段**按容器顺序**推进（降低跨容器并发突发；单容器内仍由 loadGate 限并发），
//     每 `scanCheckpointEvery` 个容器刷新一次 Partial 检查点；同时通过审计作用域
//     （ScanJournal）记录 done/total 进度；
//   - 全部完成后写完整索引快照、删除 `.scan`、对审计作用域 MarkDone；
//   - 中断/重启后 loadIndex 发现 `.scan` 有效 ⇒ 应用已完成的索引条目，直接跳过已完成容器，
//     从剩余容器继续（不重扫容器树/目录阶段）。
//
// 安全语义：Partial 检查点**只用于续扫**，绝不作为可用索引直接服务（完整快照路径显式
// 拒绝 Partial）。续扫开始时仍校验顶层容器目录集合（root match）与版本/密钥指纹/算法档位；
// 续扫完成后的完整快照沿用既有顶层集合 + 抽样 Stat 校验。

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"sort"
	"sync"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// scanCheckpointPhaseContainers 是容器树列举完成后的检查点阶段名（跳过 Phase 0 重启直接续扫）。
const scanCheckpointPhaseContainers = "containers"

// scanCheckpointPhaseDirMetas 是 Phase 1 目录 meta 扫描中的检查点阶段名（跳过已完成容器）。
const scanCheckpointPhaseDirMetas = "dir_metas"

// scanCheckpointPhaseFileMetas 是目录阶段完成后的检查点阶段名（文件 meta 扫描中）。
const scanCheckpointPhaseFileMetas = "file_metas"

// defaultScanCheckpointEvery 是默认检查点间隔（容器数）。
// 选 16：快照写出是 gzip+GCM 的本地操作（剥离冷 meta 后体积小），过密无谓 IO，过疏中断
// 后重扫容器多（每个容器最多数十个文件 meta 远端读取）。
const defaultScanCheckpointEvery = 16

// partialScanPath 返回断点续扫检查点路径（ScanCheckpointPath 优先；否则 IndexSnapshotPath+".scan"）。
func (s *SecretdataFS) partialScanPath() string {
	if s.opts.ScanCheckpointPath != "" {
		return s.opts.ScanCheckpointPath
	}
	if s.opts.IndexSnapshotPath == "" {
		return ""
	}
	return s.opts.IndexSnapshotPath + ".scan"
}

// resumableScanEnabled 报告本卷是否启用断点续扫（需要检查点路径且允许快照；
// normalize_names 等要求全量重扫的模式自动禁用）。
func (s *SecretdataFS) resumableScanEnabled() bool {
	return !s.opts.scanResumeDisabled && s.partialScanPath() != "" && s.snapshotAllowed()
}

// checkpointInterval 返回检查点容器间隔：测试注入 scanCheckpointEvery 优先；
// 生产默认至少 16 且按总容器数自适应（约每 1/8 一次，最多 ~8 次全量检查点写出），
// 避免大卷扫描时每 16 容器就序列化/加密/落盘整份快照造成 O(N²) 写放大。
func (s *SecretdataFS) checkpointInterval(total int) int {
	if s.opts.scanCheckpointEvery > 0 {
		return s.opts.scanCheckpointEvery
	}
	every := defaultScanCheckpointEvery
	if total > 0 {
		if adaptive := (total + 7) / 8; adaptive > every {
			every = adaptive
		}
	}
	return every
}

// scanJournalSave 记录扫描进度（失败只告警：审计/进度记录不阻断数据面扫描）。
func (s *SecretdataFS) scanJournalSave(ctx context.Context, phase string, done, total int) {
	j := s.opts.ScanJournal
	if j == nil {
		return
	}
	if err := j.Save(ctx, phase, done, total); err != nil {
		slog.Warn("secretdata: 扫描进度写入失败（仅告警，继续扫描）", "phase", phase, "done", done, "total", total, "error", err)
	}
}

// scanJournalDone 写扫描完成提交记录（仅成功完成后调用）。
func (s *SecretdataFS) scanJournalDone(ctx context.Context) {
	j := s.opts.ScanJournal
	if j == nil {
		return
	}
	if err := j.MarkDone(ctx); err != nil {
		slog.Warn("secretdata: 扫描完成提交记录写入失败（仅告警）", "error", err)
	}
}

// writeScanContainersCheckpoint 在容器树列举完成后落 Phase 0 检查点（仅含容器清单）：
// 重启后可直接跳过 dirContainers 递归列举（深树大量目录的主要远端成本）。
func (s *SecretdataFS) writeScanContainersCheckpoint(containers []string) {
	if !s.resumableScanEnabled() {
		return
	}
	snap := s.buildIndexSnapshot(containers)
	snap.Partial = true
	snap.ScanPhase = scanCheckpointPhaseContainers
	snap.DoneContainers = nil
	s.writeSnapshotFile(s.partialScanPath(), snap, true)
}

// tryResumeContainers 尝试从 Phase 0 `.scan` 检查点恢复容器清单（跳过 dirContainers）：
// 校验通过返回 (containers,true)；无此阶段检查点/失效 ⇒ (nil,false) 回退正常列举。
func (s *SecretdataFS) tryResumeContainers(ctx context.Context, root []syncpkg.Entry) ([]string, bool) {
	if !s.resumableScanEnabled() {
		return nil, false
	}
	p := s.partialScanPath()
	snap, ok := s.readIndexSnapshotFile(p)
	if !ok || !snap.Partial || (snap.ScanPhase != scanCheckpointPhaseContainers && snap.ScanPhase != scanCheckpointPhaseDirMetas) {
		return nil, false
	}
	if !s.resumeCheckpointUsable(ctx, snap, root, p) {
		return nil, false
	}
	containers := append([]string(nil), snap.Containers...)
	sort.Strings(containers)
	slog.Info("secretdata: 从容器清单检查点恢复（跳过容器树递归列举）", "path", p, "containers", len(containers), "phase", snap.ScanPhase)
	s.scanJournalSave(ctx, snap.ScanPhase, len(containers), len(containers))
	return containers, true
}

// writeScanDirMetasCheckpoint 在 Phase 1 推进过程中落检查点（已完成的 dirScan + 容器清单）。
func (s *SecretdataFS) writeScanDirMetasCheckpoint(containers []string, scans []dirScan, done []string) {
	if !s.resumableScanEnabled() {
		return
	}
	snap := s.buildIndexSnapshot(containers)
	snap.Partial = true
	snap.ScanPhase = scanCheckpointPhaseDirMetas
	snap.DoneContainers = append([]string(nil), done...)
	snap.DirScans = make([]indexSnapshotDirScan, 0, len(scans))
	for _, sc := range scans {
		snap.DirScans = append(snap.DirScans, indexSnapshotDirScan{
			Container: sc.container, DM: sc.dm, HasFiles: sc.hasFiles, DirPhys: sc.dirPhys,
		})
	}
	s.writeSnapshotFile(s.partialScanPath(), snap, true)
}

// tryResumeDirMetas 尝试从 Phase 1 检查点恢复已完成的目录 meta 扫描：
// 校验通过返回 (已完成 scans、待扫描 containers, true)；无/失效返回 (nil,nil,false)。
func (s *SecretdataFS) tryResumeDirMetas(ctx context.Context, root []syncpkg.Entry, containers []string) ([]dirScan, []string, bool) {
	if !s.resumableScanEnabled() {
		return nil, nil, false
	}
	p := s.partialScanPath()
	snap, ok := s.readIndexSnapshotFile(p)
	if !ok || !snap.Partial || snap.ScanPhase != scanCheckpointPhaseDirMetas {
		return nil, nil, false
	}
	if !s.resumeCheckpointUsable(ctx, snap, root, p) {
		return nil, nil, false
	}
	if !snapshotContainersMatch(snap, containers) {
		slog.Info("secretdata: 目录 meta 检查点容器集合已变化（放弃续扫）", "path", p)
		s.removePartialScan()
		return nil, nil, false
	}
	scanBy := make(map[string]dirScan, len(snap.DirScans))
	containersSet := make(map[string]struct{}, len(containers))
	for _, c := range containers {
		containersSet[c] = struct{}{}
	}
	for _, ds := range snap.DirScans {
		if _, dup := scanBy[ds.Container]; dup {
			slog.Info("secretdata: 目录 meta 检查点重复容器（放弃续扫）", "path", p, "container", ds.Container)
			s.removePartialScan()
			return nil, nil, false
		}
		if _, known := containersSet[ds.Container]; !known {
			slog.Info("secretdata: 目录 meta 检查点含未知容器（放弃续扫）", "path", p, "container", ds.Container)
			s.removePartialScan()
			return nil, nil, false
		}
		scanBy[ds.Container] = dirScan{container: ds.Container, dm: ds.DM, hasFiles: ds.HasFiles, dirPhys: ds.DirPhys}
	}
	scans := make([]dirScan, 0, len(scanBy))
	remaining := make([]string, 0, len(containers)-len(scanBy))
	for _, c := range containers {
		if sc, done := scanBy[c]; done {
			scans = append(scans, sc)
			continue
		}
		remaining = append(remaining, c)
	}
	return scans, remaining, true
}

// loadDirMetasPhase 执行 Phase 1：可续扫时优先恢复检查点，否则分批扫描并周期落检查点。
func (s *SecretdataFS) loadDirMetasPhase(ctx context.Context, root []syncpkg.Entry, containers []string) ([]dirScan, error) {
	if !s.resumableScanEnabled() {
		return scanAllContainerDirMetas(ctx, s, containers)
	}
	scans, remaining, ok := s.tryResumeDirMetas(ctx, root, containers)
	if ok {
		slog.Info("secretdata: 从目录 meta 检查点续扫（跳过已完成容器）",
			"done_containers", len(scans), "remaining", len(remaining), "containers", len(containers))
		s.scanJournalSave(ctx, scanCheckpointPhaseDirMetas, len(scans), len(containers))
	} else {
		scans, remaining = nil, containers
	}
	return s.scanDirMetasResumable(ctx, containers, scans, remaining)
}

// scanDirMetasResumable 按批次（每批 ≤ maxContainerScanParallel）并发扫描剩余容器的目录
// meta，并周期性写 Phase 1 检查点（按容器顺序合并，保持重扫结果确定）。
func (s *SecretdataFS) scanDirMetasResumable(ctx context.Context, containers []string, scans []dirScan, remaining []string) ([]dirScan, error) {
	every := s.checkpointInterval(len(containers))
	done := make([]string, 0, len(scans))
	for _, sc := range scans {
		done = append(done, sc.container)
	}
	since := 0
	for start := 0; start < len(remaining); {
		n := min(maxContainerScanParallel, len(remaining)-start)
		batchScans, err := scanAllContainerDirMetas(ctx, s, remaining[start:start+n])
		if err != nil {
			return nil, err
		}
		scans = append(scans, batchScans...)
		for _, sc := range batchScans {
			done = append(done, sc.container)
		}
		start += n
		since += len(batchScans)
		if since >= every {
			s.writeScanDirMetasCheckpoint(containers, scans, done)
			s.scanJournalSave(ctx, scanCheckpointPhaseDirMetas, len(done), len(containers))
			since = 0
		}
	}
	if since > 0 {
		s.writeScanDirMetasCheckpoint(containers, scans, done)
		s.scanJournalSave(ctx, scanCheckpointPhaseDirMetas, len(done), len(containers))
	}
	return scans, nil
}

// writePartialScanCheckpoint 把当前目录/索引状态写为 Partial 检查点（仅续扫用）。
func (s *SecretdataFS) writePartialScanCheckpoint(containers, done []string) {
	if !s.resumableScanEnabled() {
		return
	}
	snap := s.buildIndexSnapshot(containers)
	snap.Partial = true
	snap.ScanPhase = scanCheckpointPhaseFileMetas
	snap.DoneContainers = append([]string(nil), done...)
	s.writeSnapshotFile(s.partialScanPath(), snap, true)
}

// removePartialScan 删除已完成的临时检查点（幂等；失败只告警）。
func (s *SecretdataFS) removePartialScan() {
	p := s.partialScanPath()
	if p == "" {
		return
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("secretdata: 删除扫描检查点失败（忽略）", "path", p, "error", err)
	}
}

// finalizeScan 收口一次成功扫描：写完整快照（如启用）、删临时检查点、标记审计作用域完成。
func (s *SecretdataFS) finalizeScan(ctx context.Context, containers []string) {
	s.setSnapshotContainers(containers)
	s.writeIndexSnapshot(s.buildIndexSnapshot(containers))
	s.removePartialScan()
	s.scanJournalDone(ctx)
}

// loadFileMetasPhase 执行文件 meta 阶段：启用断点续扫时按容器顺序推进并周期检查点；
// 否则沿用既有全容器并行实现（零回归）。
func (s *SecretdataFS) loadFileMetasPhase(ctx context.Context, res []dirRes, containers []string) error {
	if !s.resumableScanEnabled() {
		if err := loadAllFileMetas(ctx, s, res); err != nil {
			return err
		}
		s.scanJournalSave(ctx, scanCheckpointPhaseFileMetas, len(containers), len(containers))
		return nil
	}
	// 目录阶段已完成：先落一份 Partial 检查点（entries 为空），中断后可跳过容器树/目录阶段。
	s.writePartialScanCheckpoint(containers, nil)
	s.scanJournalSave(ctx, scanCheckpointPhaseFileMetas, 0, len(containers))
	return s.loadFileMetasResumable(ctx, res, containers, nil)
}

// loadFileMetasResumable 顺序逐容器加载文件 meta，按间隔写检查点并记录审计进度。
// done 为已完成容器列表（续扫时来自检查点）；出错立即返回（保留最近检查点）。
func (s *SecretdataFS) loadFileMetasResumable(ctx context.Context, res []dirRes, containers, done []string) error {
	valid := make([]dirRes, 0, len(res))
	for _, r := range res {
		if r.ok {
			valid = append(valid, r)
		}
	}
	total := len(valid)
	every := s.checkpointInterval(total)
	processed := 0
	since := 0
	for start := 0; start < total; {
		n := min(maxContainerScanParallel, total-start)
		batch := valid[start : start+n]
		if err := s.loadFileMetaBatch(ctx, batch); err != nil {
			return err
		}
		for _, r := range batch {
			done = append(done, r.container)
		}
		start += n
		processed += n
		since += n
		if since >= every && processed < total {
			s.writePartialScanCheckpoint(containers, done)
			s.scanJournalSave(ctx, scanCheckpointPhaseFileMetas, len(done), len(containers))
			since = 0
		}
	}
	return nil
}

// loadFileMetaBatch 并发加载一批（≤ maxContainerScanParallel）容器的文件 meta；
// 任一容器 strict 失败即返回（保留上个检查点）。
func (s *SecretdataFS) loadFileMetaBatch(ctx context.Context, batch []dirRes) error {
	if len(batch) == 1 {
		return s.loadContainerFileMetasStrict(ctx, batch[0].container, batch[0].rel)
	}
	errs := make([]error, len(batch))
	var wg sync.WaitGroup
	for i, r := range batch {
		wg.Add(1)
		go func(i int, r dirRes) {
			defer wg.Done()
			errs[i] = s.loadContainerFileMetasStrict(ctx, r.container, r.rel)
		}(i, r)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// resumeCheckpointUsable 校验 `.scan` 检查点是否仍可用于续扫：顶层容器目录集合一致 +
// 已完成条目抽样 Stat 有效（停机期间底层被带外改写/删除即失效）。失败时删除检查点并返回 false。
func (s *SecretdataFS) resumeCheckpointUsable(ctx context.Context, snap *indexSnapshot, root []syncpkg.Entry, p string) bool {
	if !snapshotRootMatches(snap, root) {
		slog.Info("secretdata: 扫描检查点顶层目录已变化（放弃续扫，回退全量扫描）", "path", p)
		s.removePartialScan()
		return false
	}
	// 续扫同样必须做抽样 Stat 验证：检查点自上次进程退出到本次启动之间，远端可能被
	// 其它实例/客户端带外改写/删除；只校验顶层目录名发现不了容器内旧条目失效。
	// 验证失败 ⇒ 丢弃检查点回退全量扫描（与完整快照路径同一安全语义）。
	if verr := s.verifySnapshotSample(ctx, snap); verr != nil {
		slog.Warn("secretdata: 扫描检查点抽样校验失败（丢弃检查点，回退全量扫描）", "path", p, "error", verr)
		s.removePartialScan()
		return false
	}
	return true
}

// tryResumeScan 尝试从 `.scan` 检查点续扫：校验通过则应用已完成状态、跳过已完成容器、
// 只扫描剩余容器并在成功后收口。返回 (true, err) 表示已接管本次 loadIndex（err 非 nil
// 即续扫失败，保留检查点等待下次重试）；(false, nil) 表示无有效检查点，走上游全量扫描。
func (s *SecretdataFS) tryResumeScan(ctx context.Context, root []syncpkg.Entry) (bool, error) {
	if !s.resumableScanEnabled() {
		return false, nil
	}
	p := s.partialScanPath()
	snap, ok := s.readIndexSnapshotFile(p)
	if !ok || !snap.Partial || snap.ScanPhase != scanCheckpointPhaseFileMetas {
		return false, nil
	}
	if !s.resumeCheckpointUsable(ctx, snap, root, p) {
		return false, nil
	}
	s.applyIndexSnapshot(snap)
	// 恢复逻辑用量/卷版本（Partial 快照条目已含 size/baseVersion；applyIndexSnapshot 不重算）。
	var usage, ver int64
	containerRel := make(map[string]string, len(snap.DirSegs))
	for rel, c := range snap.DirSegs {
		containerRel[c] = rel
	}
	s.mu.Lock()
	for _, e := range s.index {
		usage += e.size
		if e.baseVersion > ver {
			ver = e.baseVersion
		}
	}
	s.usage = usage
	s.volVersion = ver
	s.mu.Unlock()
	s.setSnapshotContainers(snap.Containers)

	doneSet := make(map[string]bool, len(snap.DoneContainers))
	for _, c := range snap.DoneContainers {
		doneSet[c] = true
	}
	remaining := make([]dirRes, 0, len(snap.Containers))
	for _, c := range snap.Containers {
		if doneSet[c] {
			continue
		}
		if rel, has := containerRel[c]; has {
			remaining = append(remaining, dirRes{container: c, rel: rel, ok: true})
		}
	}
	done := append([]string(nil), snap.DoneContainers...)
	slog.Info("secretdata: 从扫描检查点续扫（跳过已完成容器）",
		"path", p, "done_containers", len(done), "remaining", len(remaining), "containers", len(snap.Containers))
	s.scanJournalSave(ctx, "resuming", len(done), len(snap.Containers))
	if err := s.loadFileMetasResumable(ctx, remaining, snap.Containers, done); err != nil {
		return true, err
	}
	s.finalizeScan(ctx, snap.Containers)
	return true, nil
}
