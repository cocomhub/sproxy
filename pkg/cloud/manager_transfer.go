// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// manager_transfer.go 承载**转存与产物结算**：转存后置处理、云端清理、预检、partial 保留/丢弃。
package cloud

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/hashx"
	"github.com/cocomhub/sproxy/pkg/downloader"
)

// transferAfterDownload 执行下载后转存（Transfer 非 nil 时）。返回 true = 已处理终态
// （转存失败任务转 failed，调用方直接返回）；false = 转存成功/无转存，继续 finalize。
func (m *CloudDownloadManager) transferAfterDownload(ctx, dlCtx context.Context, task *CloudTask, destPath string, result *downloader.Result) (bool, *downloader.Result) {
	if task.Transfer == nil {
		return false, result
	}
	// NM5：转存并发限流（独立 transferSem，不占下载槽）。获取失败（ctx 取消）→ 中止。
	select {
	case m.transferSem <- struct{}{}:
		defer func() { <-m.transferSem }()
	case <-ctx.Done():
		m.logger.Info("transfer skipped: context cancelled before slot", "task_id", task.ID)
		return true, result
	}
	tr, newResult, terr := m.transferDone(ctx, task, destPath, result, func(c context.Context) (*downloader.Result, error) {
		// 文件异常重下载：清空后按 runRetryLoop 语义重下（续传禁用——文件已损坏）。
		// 清账：删旧产物并回拨其已计字节（account committed），否则重下再次 commit ⇒ 账本
		// 双倍（Scope 虚高）。回拨后磁盘=0、账本=0，重下从零计。
		//
		// **金额取自账户权威记录**（ReleaseAllCommitted），不再从 result.Size / stat 推断：
		// 此前闭包捕获的是**外层 result**（只在 transferDone 返回后才被 newResult 更新），且
		// os.Stat(destPath) 在本路径恒失败（产物已由失败的 transfer 移走/清理）⇒ 第 2 次及以后
		// 的重下仍用**第 1 次**的 Size ⇒ 动态源两次尺寸不同时 committed 与实际偏离（少释放 ⇒
		// 幽灵占用 ⇒ 假 507；多释放 ⇒ 短时超限）。
		//
		// **不回拨全局占位**（ReservedSize）：任务仍在运行、产物将被重下重建，占位是本任务磁盘
		// 上界，应保持（否则重下期间的保护被削弱）；它由任务终结路径统一释放。
		// **fail-closed 顺序**：确认产物消失后才回拨（删除失败则不回拨，避免"账本已减而字节仍在"）。
		m.logger.Warn("transfer 文件异常，重新下载", "task_id", task.ID, "filename", task.Filename)
		m.discardTaskOutputForRedownload(task, destPath)
		return m.runRetryLoop(ctx, dlCtx, task, destPath)
	})
	if terr != nil {
		// M2：任务取消/删除导致的中止——不 failTask（任务已删除/取消，无终态可发布），
		// 也不记 TransferErr；直接返回 handled（调用方不再 finalize 已完成/已删任务）。
		if errors.Is(terr, errTransferAborted) {
			m.logger.Info("transfer aborted, skipping completion", "task_id", task.ID)
			return true, result
		}
		m.logger.Error("transfer failed", "task_id", task.ID, "volume", task.Transfer.Volume, "error", terr)
		m.failTaskWithTransfer(task, destPath, terr)
		return true, result
	}
	// F1：重下可能产生新 result——回传给调用方（finalizeCompleted 用最终 result 收口
	// checksumStore/Checksum/TotalSize/账本，不用旧 result 记已删文件数据）。
	if newResult != nil {
		result = newResult
	}
	if tr != nil && tr.URL != "" {
		m.mu.Lock()
		if stored, ok := m.tasks[task.ID]; ok {
			stored.TransferURL = tr.URL
			stored.UpdatedAt = time.Now()
		}
		m.mu.Unlock()
		// NM4：TransferURL 落盘失败（磁盘 I/O）不静默——记 Error（重启丢 URL 可观测）。
		// 崩溃窗口 = 内存写 URL 后、save 落盘前进程崩溃；此处立即 save 缩短窗口，
		// 失败可见（不再 _ = 丢弃）。
		if serr := m.saveTask(task); serr != nil {
			m.logger.Error("transfer done, persist TransferURL failed", "task_id", task.ID, "error", serr)
		} else {
			m.logger.Info("transfer done", "task_id", task.ID, "url", tr.URL)
		}
	}
	return false, result
}

// cleanupTaskCloud 服务端清理 cloud 桶任务文件（Save=false 时任务完成即删）。
// 记录清理状态供审计：cleaned（已删）/ failed（删失败，CleanupErr 供告警接入）。
func (m *CloudDownloadManager) cleanupTaskCloud(task *CloudTask, destPath string) {
	m.mu.Lock()
	stored, ok := m.tasks[task.ID]
	if !ok {
		m.mu.Unlock()
		return
	}
	stored.CleanupStatus = "cleaned" // 先置 cleaned，失败改 failed
	stored.CleanupAt = time.Now()
	m.mu.Unlock()
	if err := os.Remove(destPath); err != nil {
		m.mu.Lock()
		if s, ok := m.tasks[task.ID]; ok {
			s.CleanupStatus = "failed"
			s.CleanupErr = err.Error()
			s.UpdatedAt = time.Now()
		}
		m.mu.Unlock()
		// 失败状态也必须落盘（2026-11-27 审查）：否则重启后显示 "cleaned"，掩盖真实失败。
		m.markDirty(task.ID)
		m.logger.Warn("cloud task auto-cleanup failed", "task_id", task.ID, "error", err)
		return
	}
	// NM1：清理删文件后账本与磁盘一致——全局账本 ReservedSize 归零（ReleaseCloud），
	// 租户 Scope 回拨（releaseTaskScope 按 committed 释放；完成后 committed==result.Size）。
	// 否则 Scope 侧同向虚高（b3），24h 内误判 507。
	// 锁纪律：releaseTaskScope 会写 s.account（=nil），与 ListTasks/SnapshotTask 的 RLock
	// 读取构成数据竞争——必须与其他调用点一致在持锁下完成（NM1 曾 Unlock 后调用）。
	m.mu.Lock()
	if s, ok := m.tasks[task.ID]; ok {
		if s.ReservedSize > 0 {
			reserved := s.ReservedSize
			s.ReservedSize = 0
			m.storage.ReleaseCloud(reserved)
			m.releaseTaskScope(s)
		}
	}
	m.mu.Unlock()
	// 用 markDirty 而不是 saveTask(task)：`task` 可能是调用方持有的旧指针，而上面改的是
	// m.tasks 里的 `stored`；markDirty 由 flush 在 RLock 内取最新对象落盘（2026-11-27 审查）。
	m.markDirty(task.ID)
	m.logger.Info("cloud task auto-cleaned (save=false)", "task_id", task.ID)
}

// checkTransferVolumePreflight 转存目标卷前置校验（创建即拒，避免白下载）：
// 卷须已装配（transferFS 可解析）——**不再要求协议非空**（U3 统一卷模型：本地卷无后端协议
// scheme，但已是合法转存目标；scheme 空按 "local" 归一生成 `local://<卷>/<rel>`）。
func (m *CloudDownloadManager) checkTransferVolumePreflight(transfer *TransferSpec, owner string) error {
	if transfer == nil {
		return nil
	}
	tfs, scheme := m.transferFS(owner, transfer.Volume)
	if tfs == nil {
		return fmt.Errorf("%w: %q（创建即拒，避免浪费下载）", ErrVolumeNotAssembled, transfer.Volume)
	}
	// NM6：secrets 卷是密钥管理卷（secret 名禁路径分隔符），非通用转存目标——
	// 转存 rel 恒含 /，secrets:// 无法解析且写路径绕过 Secrets Manager 校验 → 拒绝。
	if scheme == "secrets" {
		return fmt.Errorf("%w: %q（请用 secretdata/普通卷）", ErrSecretsVolumeTarget, transfer.Volume)
	}
	// 转存路径**创建期**校验（2026-11-26 实测：`../escape.bin` 创建返回 200，直到转存阶段才失败）：
	// 路径穿越/绝对路径/非法段在创建时就应 400，避免用户等到下载完成后才发现目标非法（白跑）。
	// volumeFor 未装配（极简测试装配）⇒ 跳过路径预检（转存阶段仍会 fail-closed 校验）。
	if transfer.Path != "" && m.volumeFor != nil {
		vol, vok := m.volumeFor(owner, transfer.Volume)
		if !vok {
			return fmt.Errorf("cloud download: 转存目标卷 %q 元信息不可解析", transfer.Volume)
		}
		if _, rerr := vol.ResolveLocation(owner, "user", transfer.Path); rerr != nil {
			return fmt.Errorf("cloud download: 转存路径 %q 非法: %w", transfer.Path, rerr)
		}
	}
	return nil
}

// failTaskWithTransfer 转存失败时把任务置失败并记录原因（TransferErr 供后续告警接入）。
func (m *CloudDownloadManager) failTaskWithTransfer(task *CloudTask, destPath string, terr error) {
	// 转存失败原因记入 task.TransferErr（R2：须在锁内写，与并发 GetTask 读防 data race）。
	// 复用标准 failTask（锁外 saveTask + 账本 reconcile + FailedTTL + 目录清理）：
	// 不自行持锁调 saveTask（C2：RWMutex 重入自锁，转存失败必挂死）。
	m.mu.Lock()
	if stored, ok := m.tasks[task.ID]; ok {
		stored.TransferErr = terr.Error()
		stored.UpdatedAt = time.Now()
	}
	m.mu.Unlock()
	// H1：转存失败保留已下载完整产物（keepFiles=true，不调 cleanupTaskDirOnFail 删完整文件）。
	m.failTask(task, "transfer: "+terr.Error(), true)
	// W5：save=false 一律删 cloud 桶（用户裁定——save 控制 cloud 副本存在性，与成败无关）。
	// 注意：清理须是最后一步（删除后不再有桶文件操作）。用户裁定还要求：若要归档，
	// 必须先归档再删除——此处为失败路径无归档，harvest 直接删。
	m.cleanupCloudIfNotNeeded(task, destPath)
}

// cloneTransferSpec 浅拷贝 TransferSpec（供 CreateTask 存储副本；顶层三字段无指针）。
func cloneTransferSpec(t *TransferSpec) *TransferSpec {
	if t == nil {
		return nil
	}
	c := *t
	return &c
}

// sameTaskParams 判断既有任务与本次请求的四参语义一致（transfer/save/download_local/
// integrity_must_pass）。去重吸收仅限语义一致者（M3：URL 相同但转存/保留/阻断意图不同 →
// 各自独立任务，不吞参数；任务5 审查补 IntegrityMustPass）。
func sameTaskParams(existing *CloudTask, params TaskParams) bool {
	if (existing.Transfer == nil) != (params.Transfer == nil) {
		return false
	}
	if existing.Transfer != nil {
		if existing.Transfer.Volume != params.Transfer.Volume ||
			existing.Transfer.Path != params.Transfer.Path {
			return false
		}
	}
	if existing.Save != params.Save || existing.DownloadLocal != params.DownloadLocal {
		return false
	}
	// 任务5 审查 Important：IntegrityMustPass 语义一致才吸收（force=true 请求不得被
	// force=false 任务吸收而丢失阻断语义——损坏源文件会被静默放行标记 damaged）。
	if existing.IntegrityMustPass != params.IntegrityMustPass {
		return false
	}
	return true
}

// releaseDownloadedBytes 回拨任务已下载字节的账本占用（NM2：transfer 重下删旧文件前调用）：
//   - 全局账本：ReservedSize 已 commit（finalize 前 = 占位），删文件归还占位差额。
//   - 租户 Scope：account 已 commitUp 该字节 → 按磁盘真值 reconcile（减量 Adjust）。
//
// 磁盘侧由调用方删文件。account 保留（重下继续复用同一 account，增量 commit）。
// discardTaskOutputForRedownload 丢弃重下前的旧产物，并**按账户权威记录**回拨租户 Scope 占用。
//
// 金额取自账户自身（ReleaseAllCommitted）⇒ 调用方无从传错尺寸（旧路径传闭包捕获的旧
// result.Size，动态源下与实际 committed 不符 ⇒ 少释放 ⇒ 幽灵占用 ⇒ 假 507）。
// **fail-closed 顺序**：确认产物消失后才回拨（删除失败则不回拨，避免「账本已减而字节仍在」；
// 该占用由任务终结路径统一释放）。**不回拨全局占位**（ReservedSize）：任务仍在运行、产物将被
// 重下重建，占位是本任务的磁盘上界，应保持。
// markDownloadArtifactDone 持久化「下载产物已完整落盘」（评审 R14 C2）。
// 失败只告警：标记是**优化**（避免重复下载），缺了仍会正确重下 —— 不得因持久化失败中断任务。
func (m *CloudDownloadManager) markDownloadArtifactDone(task *CloudTask, destPath string, result *downloader.Result) {
	if result == nil {
		return
	}
	st, err := os.Stat(destPath)
	if err != nil || st.Size() <= 0 {
		return
	}
	m.mu.Lock()
	task.DownloadDone = true
	task.DownloadedSize = st.Size()
	task.DownloadedChecksum = result.Checksum
	if st := newDownloadStats(result); st != nil && !st.StartedAt.IsZero() {
		task.DownloadStats = st // 下载实测统计（审计/统计口径；零值不写）
	}
	m.mu.Unlock()
	if serr := m.saveTask(task); serr != nil {
		m.logger.Warn("persist download-done marker failed (will re-download on restart)",
			"task_id", task.ID, "error", serr)
	}
}

// reuseDownloadedArtifact 判定「重启后可直接复用下载产物」：标记存在且产物尺寸与记录一致。
// 返回可用于后续转存/终态的 Result（checksum 取自持久化记录；Integrity 记为本地校验态）。
func (m *CloudDownloadManager) reuseDownloadedArtifact(task *CloudTask, destPath string) *downloader.Result {
	m.mu.RLock()
	done, size, ck := task.DownloadDone, task.DownloadedSize, task.DownloadedChecksum
	m.mu.RUnlock()
	if !done || size <= 0 {
		return nil
	}
	st, err := os.Stat(destPath)
	if err != nil {
		return nil
	}
	if st.Size() != size {
		m.logger.Warn("下载产物尺寸与记录不符，放弃复用（将重下）",
			"task_id", task.ID, "on_disk", st.Size(), "recorded", size)
		return nil
	}
	return &downloader.Result{
		Size: size, Checksum: ck, Integrity: downloader.ModeLocalOnly, ModTime: st.ModTime(),
	}
}

func (m *CloudDownloadManager) discardTaskOutputForRedownload(task *CloudTask, destPath string) {
	rerr := m.removeFileOrDefault()(destPath)
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		m.logger.Warn("重下前删除旧产物失败，不回拨账本（任务终结时统一释放）",
			"task_id", task.ID, "error", rerr)
		return
	}
	// C2：产物已被删除 ⇒ 清掉「下载完成」标记，否则下一次恢复会误判产物完整而跳过下载。
	m.mu.Lock()
	task.DownloadDone = false
	task.DownloadedSize = 0
	task.DownloadedChecksum = ""
	m.mu.Unlock()
	_ = m.saveTask(task)
	if task.account == nil {
		return
	}
	if released := task.account.ReleaseAllCommitted(); released > 0 {
		m.logger.Info("重下前回拨账本（账户权威记录）", "task_id", task.ID, "released", released)
	}
}

func (m *CloudDownloadManager) releaseDownloadedBytes(task *CloudTask, size int64) {
	if size <= 0 {
		return
	}
	m.mu.Lock()
	if task.ReservedSize > 0 {
		// 占位归还：以磁盘删除的 size 为准（占位可能大于实际）。
		rel := min(task.ReservedSize, size)
		task.ReservedSize -= rel
		m.mu.Unlock()
		m.storage.ReleaseCloud(rel)
		m.mu.Lock()
	}
	m.mu.Unlock()
	// 租户 Scope：磁盘已删，回拨已 commit 字节（ReleaseCommitted 减量；重下复用同
	// account 增量 commit，不双倍）。
	if task.account != nil {
		task.account.ReleaseCommitted(size)
	}
}

// releaseIntegrityRetryBytes 完整性重下前的账本回拨（MAJOR-1 修复）：errIntegrityFail
// 可重试分支调用——回拨本次已下载字节（account committed + 全局账本占位），否则重下
// 覆盖写时同一 QuotaWriter account 再 commit 一次 → 租户 Scope committed 虚高一倍。
// 按磁盘真值（stat destPath）而非 result.Size（动态源重下后尺寸可能不同）。磁盘文件
// **不删**（damaged 放行需保留产物；覆盖写天然重写）。
func (m *CloudDownloadManager) releaseIntegrityRetryBytes(task *CloudTask, result *downloader.Result, destPath string, downloadErr error) {
	if !errors.Is(downloadErr, errIntegrityFail) {
		return
	}
	diskSize := result.Size
	if st, serr := os.Stat(destPath); serr == nil {
		diskSize = st.Size()
	}
	m.releaseDownloadedBytes(task, diskSize)
}

// cleanupTaskTempsOnFail 失败时**只清理临时文件**，保留已下载产物与 .partial
// （用户裁定 2026-11-24：转存/完整性失败不得直接删文件，应留给人工或换源重试）。
func (m *CloudDownloadManager) cleanupTaskTempsOnFail(task *CloudTask) {
	taskDir := m.TaskDirFor(task.Owner, task.ID)
	if taskDir == "" {
		return
	}
	entries, err := os.ReadDir(taskDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.Contains(e.Name(), ".tmp.") {
			_ = os.Remove(filepath.Join(taskDir, e.Name()))
		}
	}
}

// settleArtifactsOnFail 按错误类别处置失败任务的产物（保留 / 只清临时 / 整体清理）。
//
// 决策（用户裁定 2026-11-24）：只有 `disk_full` 需要腾空间 ⇒ 整体清理；其余失败保留产物与
// `.partial`（慢源下几小时的下载不应被清空），并把产物目录记入诊断供事项通知人工。
// 调用方 `keepFiles=true`（转存失败）时同样保留。
func (m *CloudDownloadManager) settleArtifactsOnFail(task *CloudTask, errMsg string, keepFiles []bool) {
	// 决策依据是**失败阶段**而非错误类别（用户 2026-11-25 裁定）：
	//   - **转存阶段失败**（errMsg 前缀 "transfer:"，或调用方显式 keepFiles）：下载产物是正确的，
	//     保留供直接重试/复传，避免慢源重下（此前 1.24 GiB 白跑两轮）；
	//   - **下载阶段失败**（含完整性校验失败、源不可达、限流等）：云端桶里的残留（.partial /
	//     半成品）继续占用空间（实测空间不足是批量失败的主因）⇒ **删除**，让后续任务有空间跑。
	transferStage := strings.HasPrefix(errMsg, "transfer:") ||
		(len(keepFiles) > 0 && keepFiles[0])
	if !transferStage {
		// 瞬态失败保留断点（用户 2026-11-26 实测驱动）：删掉 .partial 会让「退回下载阶段续传」
		// 实际变成从零重下（实测：取消/失败后任务目录被删 ⇒ retry_download 进度归零）。
		// 仅当**确实下载过字节**且错误属瞬态（源不可达/限流/认证）才保留；完整性不符/磁盘满/
		// 未知错误仍删除（坏字节或没空间，留着无意义）。
		if m.keepPartialOnFail(task, errMsg) {
			m.cleanupTaskTempsOnFail(task)
			m.recordKeptPartial(task)
			return
		}
		m.cleanupTaskDirOnFail(task)
		// 非瞬态失败（完整性不符/磁盘满/未知）：断点**不可信或没空间** ⇒ 连同 .partial 一起删，
		// 并把账本收敛到删除后的实际占用（否则磁盘已空、账本仍占 ⇒ 长期虚占配额）。
		// 2026-11-26 修正：此前注释声称"删除"，实际 `cleanupTaskDirOnFail` 会保留 .partial。
		m.discardPartialOnFail(task)
		return
	}
	m.cleanupTaskTempsOnFail(task)
	m.recordKeptPartial(task)
}

// takeRebuildFirst 取出并清除「先尝试定点修复」标记（每次 resume 只尝试一次）。
func (m *CloudDownloadManager) takeRebuildFirst(task *CloudTask) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	first := task.rebuildFirst
	task.rebuildFirst = false
	return first
}

// rebuiltResult 构造「已就地修复」的下载结果（size + sha256 从磁盘实测，不编造）。
func (m *CloudDownloadManager) rebuiltResult(destPath string) *downloader.Result {
	st, err := os.Stat(destPath)
	if err != nil {
		return &downloader.Result{}
	}
	sum, herr := hashx.SHA256File(destPath)
	if herr != nil {
		m.logger.Warn("rebuilt file checksum failed", "dest", destPath, "err", herr)
	}
	return &downloader.Result{Size: st.Size(), Checksum: sum, ChecksumAlgorithm: downloader.IntegrityChecksumSHA256}
}

// tryRebuildInPlace 尝试「就地定点修复」（damaged 恢复路径）。
// 返回 (结果, true) 表示已修好（调用方跳过整份下载）；否则 (nil, false) 回落下载。
func (m *CloudDownloadManager) tryRebuildInPlace(ctx context.Context, task *CloudTask, dl downloader.Downloader, destPath string) (*downloader.Result, bool) {
	if !m.takeRebuildFirst(task) {
		return nil, false
	}
	rb, ok := dl.(downloader.Rebuilder)
	if !ok {
		return nil, false
	}
	rebuilt, err := rb.RebuildTo(ctx, task.URL, destPath, false)
	if err != nil {
		m.logger.Warn("cloud rebuild failed, fallback to full download", "task_id", task.ID, "err", err)
		return nil, false
	}
	if !rebuilt {
		return nil, false
	}
	m.logger.Info("cloud download rebuilt in place", "task_id", task.ID, "dest", destPath)
	return m.rebuiltResult(destPath), true
}

// setStage 记录任务阶段并**立即打点**（阶段变化本身是一个采样点：v2 时间轴与速率曲线
// 需要精确的阶段起点；否则要等下一次进度回调才记录，短阶段会整段丢失）。
func (m *CloudDownloadManager) setStage(task *CloudTask, stage string) {
	if task == nil {
		return
	}
	m.mu.Lock()
	task.noteStage(stage)
	recordProgressSample(task, task.Downloaded, task.TotalSize, time.Now())
	id := task.ID
	m.mu.Unlock()
	m.markDirty(id)
}

// keepPartialOnFail 判断下载阶段失败后是否**保留断点**（用户 2026-11-26）。
//
// 判据（缺一不可）：
//   - 未配置 `cloud_discard_partial_on_transient_failure`（默认保留）；
//   - 确实下载过字节（Downloaded > 0）——否则没有可续内容；
//   - 失败归类属**瞬态**（源不可达/限流/认证）——完整性不符/磁盘满/未知错误删除（坏字节或没空间）。
func (m *CloudDownloadManager) keepPartialOnFail(task *CloudTask, errMsg string) bool {
	if task == nil || m.config.DiscardPartialOnTransientFailure {
		return false
	}
	// 判据用**磁盘实际占用**而不是 Downloaded 计数：崩溃/手动落盘/续传场景下计数可能为 0，
	// 但 .partial 确实存在（删掉就白丢可续进度）。
	if m.diskUsageOfTask(task.Owner, task.ID) <= 0 {
		return false
	}
	// 只有**确定断点不可信/没空间**才删：完整性不符（字节已坏）、磁盘满（留不下）。
	// 其余（源不可达/限流/认证/未知）一律保留——未知错误更可能是瞬态，删掉会白白丢掉可续进度，
	// 与"提高完成成功率"的目标相悖；空间由失败任务 TTL 兜底回收。
	switch classifyCloudError(errMsg) {
	case ErrClassContentMismatch, ErrClassDiskFull:
		return false
	default:
		return true
	}
}

// recordKeptPartial 记录保留下来的断点信息（**必须持 m.mu**）。
//
// 2026-11-26 CI 实测：此前在锁外写 `Diagnostics.PartialPath/PartialSize`，与 flushDirty→saveTask
// 的 JSON 序列化并发 ⇒ `-race` 报 DATA RACE（Read at ... by flushLoop / Previous write ... by
// settleArtifactsOnFail）。诊断字段是任务 JSON 的一部分，写入必须与持久化同锁。
func (m *CloudDownloadManager) recordKeptPartial(task *CloudTask) {
	m.mu.Lock()
	d := task.diag() // nil 安全：诊断是"失败可查"的必需载体，不能因未初始化而丢失
	if d.PartialPath == "" {
		d.PartialPath = m.TaskDirFor(task.Owner, task.ID)
	}
	if task.Downloaded > d.PartialSize {
		d.PartialSize = task.Downloaded
	}
	id := task.ID
	m.mu.Unlock()
	// failTask 的 saveTask 发生在 settle **之前** ⇒ 这里的诊断变更必须再落盘一次，
	// 否则重启后 PartialSize 丢失（动作提示会误判"无断点"）。走 markDirty 由 flush 统一写，
	// 避免在失败路径上再阻塞一次磁盘 IO。
	m.markDirty(id)
}

// clearPartialDiagnostics 清零「部分产物」诊断（产物被删除后调用；必须持 m.mu）。
//
// 为什么需要：`noteFailure` 在删除**之前**记录 PartialSize/PartialPath；删除后不清零会让
// `PlanTaskActions` 误判"有断点可续"，提示与实际不符。
func (m *CloudDownloadManager) clearPartialDiagnostics(task *CloudTask) {
	m.mu.Lock()
	if d := task.Diagnostics; d != nil {
		d.PartialSize = 0
		d.PartialPath = ""
	}
	id := task.ID
	m.mu.Unlock()
	m.markDirty(id) // 与 recordKeptPartial 同理：诊断变更需再次落盘
}

// discardPartialOnFail 删除失败任务的断点残留并把账本收敛到磁盘实际（调用方已持锁外上下文）。
//
// 与 `cleanupTaskDirOnFail` 的区别：后者**保留** .partial（供续传）；本函数用于"断点不可信/没空间"
// 的场景（完整性不符、磁盘满、未知错误），连 .partial 一起删。
func (m *CloudDownloadManager) discardPartialOnFail(task *CloudTask) {
	dir := m.TaskDirFor(task.Owner, task.ID)
	if dir == "" {
		return
	}
	dest := filepath.Join(dir, task.Filename)
	_ = removeDiscardedTaskFiles(dest, m.removeFileOrDefault())
	if err := os.RemoveAll(dir); err != nil {
		m.logger.Warn("discard partial on fail: remove task dir failed", "task_id", task.ID, "error", err)
	}
	// 账本收敛：租户 Scope 侧释放本任务已提交字节；全局账本释放预留差额。
	if task.account != nil {
		if released := task.account.ReleaseAllCommitted(); released > 0 {
			m.logger.Debug("discard partial on fail: released committed", "task_id", task.ID, "bytes", released)
		}
	}
	after := m.diskUsageOfTask(task.Owner, task.ID)
	m.mu.Lock()
	before := task.ReservedSize
	if after < before {
		task.ReservedSize = after
	} else {
		after = before // 无差额可释放
	}
	m.mu.Unlock()
	if before > after {
		m.storage.ReleaseCloud(before - after)
	}
	m.clearPartialDiagnostics(task) // 内部 markDirty：诊断与 ReservedSize 变更都会随任务落盘
}

// shortChecksumForLog 返回日志用的短 checksum（**不得越界**）。
//
// 2026-11-27 审查：原写法 `result.Checksum[:16]` 在 checksum 为空或短于 16 字符时 panic
// （插件/自定义下载器、`rebuiltResult` 读取失败时都可能给空串）——日志不应成为崩溃源。
func shortChecksumForLog(ck string) string {
	if ck == "" {
		return "-"
	}
	if len(ck) <= 16 {
		return ck
	}
	return ck[:16] + "..."
}
