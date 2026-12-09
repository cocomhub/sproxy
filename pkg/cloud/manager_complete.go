// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// manager_complete.go 承载**终态收口**：完成持久化、存储/配额对账、失败收口、任务组刷新。
package cloud

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/quota"
)

// handleDownloadDone 处理下载结束的失败路径（downloadDone 段）：
// 任务删除竞态守卫（删除后不再触碰存储与状态）+ 失败路径分派——客户端断开转异步
// 继续（running/cancelFuncs 由新 goroutine 接管并标记 handedOff）、用户取消兜底清理、
// 其余 failTask。返回 handled=true 表示已由本函数处理（调用方直接返回），以及异步
// 转交标记 handedOff（true = 旧 goroutine 的 defer 不得清除运行标记）。
func (m *CloudDownloadManager) handleDownloadDone(ctx context.Context, dlCtx context.Context, task *CloudTask, destPath string, result *downloader.Result, downloadErr error, handedOff *bool) bool {
	// 任务删除竞态守卫：删除后完成/失败的下载不再触碰存储与状态。
	// 注意：真正的终态提交在下方锁内统一复查，这里仅避免无谓的 failTask/对账。
	m.mu.RLock()
	_, exists := m.tasks[task.ID]
	m.mu.RUnlock()
	if !exists {
		m.logger.Info("download finished after task deletion, skipping completion", "task_id", task.ID)
		if rerr := m.removeTaskDir(task.Owner, task.ID); rerr != nil {
			m.logger.Warn("remove task dir failed after task deletion", "task_id", task.ID, "error", rerr)
		}
		return true
	}
	if downloadErr == nil {
		return false
	}
	// 客户端断开（只有外层 ctx 取消，内层 dlCtx 未取消），转为异步继续。
	// running/cancelFuncs 由新 goroutine 接管：同步置位并标记 handedOff，使旧
	// goroutine 的 defer 不清除二者，避免新 goroutine 短暂丢失运行标记与取消句柄。
	if ctx.Err() != nil && dlCtx.Err() == nil {
		m.logger.Info("sync download client disconnected, switching to async",
			"task_id", task.ID, "url", redactURLForLog(task.URL))
		//nolint:gosec // G118: 断线后异步继续需要独立 context
		m.mu.Lock()
		m.markRunningLocked(task.ID)
		*handedOff = true
		m.mu.Unlock()
		m.wg.Add(1)
		go m.executeDownload(context.Background(), task) //nolint:gosec
		return true
	}
	// 用户取消：取消 = 中断（用户 2026-11-26 裁定）——**保留断点**，不删任务文件，
	// 也不在此归还配额（字节仍在盘上）。释放/清理只由 DELETE 任务或过期清理负责。
	if dlCtx.Err() == context.Canceled {
		m.logger.Info("download cancelled, partial kept for resume", "task_id", task.ID)
		return true
	}
	m.failTask(task, downloadErr.Error())
	m.logger.Error("download failed", "task_id", task.ID, "url", redactURLForLog(task.URL), "error", downloadErr)
	return true
}

// finalizeCompleted 成功路径终态提交：在 m.mu 写锁内原子完成"复查存在/未取消 →
// 账本对账 → 置 completed"，与 CancelTask/DeleteTask 的写锁互斥，消除完成路径 TOCTOU：
//   - 任务恰在此前被取消/删除时不会覆盖终态（取消后任务仍会残留文件的场景被移除）；
//   - 不再出现对已删除任务写状态或对 m.tasks[id]（可能为 nil）解引用 panic；
//   - 账本对账与置位同临界区，避免"CancelTask 释放预留后完成路径又补预留"的二次记账。
//
// 锁外完成 mtime 恢复与终态持久化。
func (m *CloudDownloadManager) finalizeCompleted(task *CloudTask, result *downloader.Result, destPath string) {
	m.mu.Lock()
	stored, ok := m.tasks[task.ID]
	if !ok {
		m.mu.Unlock()
		m.logger.Info("download finished after task deletion, skipping completion", "task_id", task.ID)
		if rerr := m.removeTaskDir(task.Owner, task.ID); rerr != nil {
			m.logger.Warn("remove task dir failed (best-effort 兜底清理，不阻断终态)",
				"task_id", task.ID, "error", rerr)
		}
		return
	}
	if stored.Status == "cancelled" {
		m.mu.Unlock()
		// 取消 = 中断：产物/断点保留（用户可 retry_download 续传或 retry_transfer 复用完整产物）。
		// 只有 DELETE 任务或过期清理才删除文件并归还配额（一个操作只控制一个行为）。
		m.logger.Info("download finished after cancel, artifacts kept", "task_id", task.ID)
		return
	}

	// 恢复原始文件 mtime（先记录，锁外执行 Chtimes）
	fileMTime := captureExistingFileMTime(stored, result)

	// 全局 storageMgr 账本补偿：以 ReservedSize 为基准对齐到实际大小（CategoryCloud，
	// /api/stats 依赖）。TryReserve/Release 均为内存计数，锁内调用与 failTask/CancelTask
	// 的锁内存储操作保持一致锁序。
	// 租户 Scope 侧（任务 7）：QuotaWriter 已在写盘时边写边记（commitUp 实时落地 committed、
	// 写超预留自动补留、下载器 Finish(success,oldSize) 释放未用 reserve），此处不再做
	// Commit/Adjust 收尾——只需把 task.qw.Committed()（若 Scope 装配且 QW 建成）记入
	// storageMgr 全局账本仍须收敛到实际。
	if !m.reconcileCompletedStorage(stored, result, destPath) {
		return
	}

	// 租户 Scope：记录已确认占用字节，供取消/删除/过期对账（ReleaseUsage）。Scope 未装配
	// 时恒 0。QW 已完成（下载器 Finish(true) 释放未用 reserve 并清零 written），此处用
	// result.Size（QW 边写边记写完整个文件必然 committed==result.Size）。QW 句柄置 nil：
	// 完成后不再写盘，续传/删除不再复用。
	//
	// 判据不同源（审计 F2，2026-09-16 探针取证）：本行判据只看「Scope 是否装配」，而主写盘
	// 分支的判据是「Scope 装配 ∧ 下载器实现 downloader.WriterDownloader」⇒ 若配置到不实现
	// WriterDownloader 的下载器（插件形态；树内不可达，见 quota_sink_criteria_test.go 的前提
	// 门禁），字节直写不入租户 Scope，此处仍记 result.Size（**幻影账本**）。实测后果已很有限：
	// #302 之后 releaseCommittedUp 只传播本层实际扣减量，删除该任务时释放被本层钳制，
	// **不会**连带扣减祖先或兄弟桶；残留影响仅为 cloud 桶在下次扫描前欠计——而这正是直写
	// 分支的既有设计语义（分派处注释：退回普通 Download = 仅全局账本）。若要彻底同源，最小
	// 修法是只在真正走过 sink 时记账（先捕获分派标志，再 `if usedSink { ... }`）；因树内不可达、
	// 且现有副作用已被 #302 消解，本次**未改行为**，留待与插件下载器一并决策。
	// account 实时记账已覆盖 sink 路径（committed==result.Size）。**保留 account 不置 nil**：
	// 完成任务的 committed 即磁盘真实占用，DeleteTask/过期清理的 releaseTaskScope 按
	// account.Release 回拨（置 nil 会让删除路径释放悬空，如 quota_write_path_test.go 的
	// TestQuota_CloudDownloadCommitAndDelete 删除后 Usage 残留）。直写路径 scope 未装配恒 0
	// （releaseTaskScope 对 account nil 空操作）——与既有「直写仅全局账本」语义一致。
	m.reconcileCompletedQuota(task, stored, result)

	// 写入 ChecksumStore。迁移后云任务文件落 <tenant>/cloud/<taskID>/<file>，key 用
	// per-tenant store + 相对租户根的协议正斜杠 rel（cloud/<taskID>/<file>，无 owner 前缀），
	// 与读端 resolveDownloadPath(kind=cloud_task) 返回的 dp.rel 完全一致。
	// 审查 F2：filepath.Join 在 Windows 下产出反斜杠（ID\file），读端 key 恒正斜杠 →
	// 用 ToSlash 归一为协议正斜杠，保证缓存命中。
	relKey := filepath.ToSlash(filepath.Join("cloud", stored.ID, stored.Filename))
	if cs := m.checksumStoreFor(stored.Owner); cs != nil {
		cs.Set(relKey, result.Checksum)
	}

	// 更新任务状态
	stored.Status = "completed"
	stored.TotalSize = result.Size
	stored.Downloaded = result.Size
	stored.Checksum = result.Checksum
	stored.ETag = result.ETag
	stored.UpdatedAt = time.Now()
	stored.ExpiresAt = time.Now().Add(m.config.TaskTTL)
	m.mu.Unlock()

	// 锁外 I/O：恢复文件 mtime 与终态持久化
	m.persistCompleted(stored, task, result, destPath, fileMTime)
}

// captureExistingFileMTime 记录并回填任务原始文件 mtime（供锁外 Chtimes 恢复用；锁内调用）。
func captureExistingFileMTime(stored *CloudTask, result *downloader.Result) int64 {
	if result.ModTime.IsZero() {
		return 0
	}
	mtime := result.ModTime.UnixNano()
	stored.FileMTime = mtime
	return mtime
}

// reconcileCompletedStorage 全局 storageMgr 账本补偿：以 ReservedSize 为基准对齐到实际大小。
// 返回 false 表示 storage-full 分支已由 completeStorageFull 处理（发布 failed 终态并释放锁），
// 调用方直接返回。
func (m *CloudDownloadManager) reconcileCompletedStorage(stored *CloudTask, result *downloader.Result, destPath string) bool {
	reserved := stored.ReservedSize
	if result.Size > reserved {
		if err := m.storage.TryReserveCloud(result.Size - reserved); err != nil {
			// 全局账本不足：无法容纳实际大小，删文件 + 失败（锁内删文件、锁外持久化）。
			m.completeStorageFull(stored, destPath, result, reserved)
			return false
		}
	} else if result.Size < reserved {
		m.storage.ReleaseCloud(reserved - result.Size)
	}
	stored.ReservedSize = result.Size
	return true
}

// reconcileCompletedQuota 直写路径（非 sink 下载器）没有 account：以磁盘真值 reconcile 建账
// （与 failTask 手动落盘路径同款 Reconcile 构造），使删除路径统一释放。scope 未装配恒 0
// （releaseTaskScope 对 account nil 空操作）——与既有「直写仅全局账本」语义一致。
func (m *CloudDownloadManager) reconcileCompletedQuota(stored *CloudTask, task *CloudTask, result *downloader.Result) {
	if task.account != nil {
		// account 实时记账已覆盖 sink 路径（committed==result.Size），完成任务的 committed
		// 即磁盘真实占用，DeleteTask/过期清理的 releaseTaskScope 按 account.Release 回拨。
		return
	}
	scope := m.quotaScope(stored.Owner)
	if scope == nil || result.Size <= 0 {
		return
	}
	task.account = quota.NewTaskAccountReconcile(scope)
	task.account.AdjustCommitted(result.Size)
}

// persistCompleted 锁外收尾：恢复文件 mtime、终态持久化并更新完成指标。
func (m *CloudDownloadManager) persistCompleted(stored *CloudTask, task *CloudTask, result *downloader.Result, destPath string, fileMTime int64) {
	if fileMTime != 0 {
		modTime := result.ModTime
		if err := os.Chtimes(destPath, modTime, modTime); err != nil {
			m.logger.Warn("设置文件修改时间失败", "task_id", task.ID, "error", err)
		}
	}
	// 终态持久化失败会丢失"已完成"状态（重启后任务回到 downloading 被重启下载），必须显式报错
	if err := m.saveTask(stored); err != nil {
		m.logger.Error("persist completed task failed, state may be lost on restart",
			"task_id", task.ID, "error", err)
	}
	m.logger.Info("download completed",
		"task_id", task.ID,
		"url", redactURLForLog(task.URL),
		"size", result.Size,
		"checksum", shortChecksumForLog(result.Checksum),
	)
	m.metrics.TasksCompleted.Add(1)
	m.metrics.BytesDownloaded.Add(result.Size)
}

// completeStorageFull 处理全局账本不足（storage-full-after-download）分支：删文件 +
// 发布 failed 终态（调用方持 m.mu 写锁；本函数在锁内删文件、Unlock 后锁外持久化）。
//
// 顺序不变量（先删文件、后发布终态）：终态 status 是本路径对外的唯一完成信号，观察者
// 一旦看到 failed 就不得再看到文件残留。删除失败不再只是日志：瞬时占用（Windows 共享
// 违规）先做有界重试，重试耗尽仍失败时把「清理未完成」并入 task.Error，使「文件残留」
// 对用户可观测（否则只剩日志）。Scope 侧由 QW 边写边记已落账（committed + 未用
// reserve），releaseTaskScope 统一回拨防泄漏（含下载中字节）；account 实时记账已覆盖
// sink 路径（committed==result.Size）；releaseTaskScope 按 account.Release 回拨。
func (m *CloudDownloadManager) completeStorageFull(stored *CloudTask, destPath string, result *downloader.Result, reserved int64) {
	// **删除确认后再归还**（独立复审 P2，2026-10-18）：此前先 releaseTaskScope/ReleaseCloud 再删除
	// ⇒ 删除失败时「字节仍在盘上而账本已归还」（fail-open：租户可越限至下次扫描）。与同轮 DeleteTask
	// 的修复同纪律（见 manager_query.go 的 taskPayloadLeft 注释）。删除失败则**保持占账**，由过期
	// 清理路径重试删除（其释放同样以删除成功为前提）。
	removeErr := removeWithRetry(func() error { return m.removeFileOrDefault()(destPath) })
	if removeErr == nil {
		m.releaseTaskScope(stored)
		m.storage.ReleaseCloud(reserved) // 全局账本：删整文件归还创建期占位（与 ReservedSize 归零一致）
		stored.ReservedSize = 0
	} else {
		m.logger.Error("storage full after download, remove file failed",
			"task_id", stored.ID, "path", destPath, "error", removeErr)
	}
	stored.Status = "failed"
	stored.Error = cleanupIncompleteError("storage full after download", removeErr)
	stored.UpdatedAt = time.Now()
	stored.ExpiresAt = time.Now().Add(m.config.FailedTaskTTL)
	m.mu.Unlock()
	m.logger.Error("storage full after download, cannot fit actual size",
		"task_id", stored.ID, "actual_size", result.Size, "reserved", reserved)
	_ = m.saveTask(stored)
	m.metrics.TasksFailed.Add(1)
}

// markDownloading 复查任务状态与存在性（CancelTask/DeleteTask 可能在信号量获取与
// 此处之间执行；若状态已非 pending 或任务已从 map 中删除，则放弃下载）并置
// downloading。返回 false 表示任务已不可下载（跳过日志已输出），调用方直接返回。
func (m *CloudDownloadManager) markDownloading(task *CloudTask) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if stored, ok := m.tasks[task.ID]; !ok || (stored.Status != "pending" && stored.Status != "downloading") {
		status := ""
		if ok {
			// 锁内捕获 status：Unlock 后读取会与 ResumeTask/Cancel 的持锁写构成数据竞争。
			status = stored.Status
		}
		if ok {
			m.logger.Info("download skipped, task status changed while acquiring slot",
				"task_id", task.ID, "status", status)
		} else {
			m.logger.Info("download skipped, task deleted while acquiring slot", "task_id", task.ID)
		}
		return false
	}
	task.Status = "downloading"
	task.UpdatedAt = time.Now()
	return true
}

// failTask 将任务标记为失败，释放存储并保留 .partial 文件供续传。
// 已处于 failed/completed/cancelled 的任务直接返回（防止二次释放与状态回滚）。
func (m *CloudDownloadManager) failTask(task *CloudTask, errMsg string, keepFiles ...bool) {
	m.mu.Lock()
	if task.Status == "failed" || task.Status == "completed" || task.Status == "cancelled" {
		m.mu.Unlock()
		return
	}
	// 释放存储：以磁盘实际占用为基准，只释放占位与实际大小的差额。
	// .partial 保留供续传，账本与实际磁盘保持一致，避免配额窗口被累积突破。
	// 租户 Scope 侧（任务 7）：QuotaWriter 已边写边记（committed=已落盘字节），失败路径
	// 保留 .partial 时这些字节继续占账（供续传），无未用 reserve（下载器已在写盘结束
	// Finish(false) 释放）；此处不再做 Commit/Adjust 收尾，仅记录 QuotaCommitted 供
	// 取消/删除对账与续传增量补预留。全局 storageMgr 账本仍按磁盘实际收敛。
	oldReserved := task.ReservedSize
	actual := m.diskUsageOfTask(task.Owner, task.ID)
	if actual < oldReserved {
		m.storage.ReleaseCloud(oldReserved - actual)
	} else if actual > oldReserved {
		// partial 超过占位（如大文件中途失败）：尝试补齐预留；失败则删文件防欠计
		if err := m.storage.TryReserveCloud(actual - oldReserved); err != nil {
			m.logger.Warn("storage full, cannot keep partial for resume, removing task files",
				"task_id", task.ID, "actual", actual, "reserved", oldReserved, "error", err)
			m.failTaskOnStorageFull(task, errMsg)
			return
		}
	}
	// 租户 Scope：以 QW 或磁盘为基准 reconcile 到 committed（审查 I3「二选一」模型——
	// 不得双计）。两条路径互斥：
	//   1）task.qw 存活（本次下载边写边记进行中）：Write 已实时 commitUp，committed 即
	//      QW 已写量 qw.Committed()，**不得再 Adjust**（否则与 commitUp 叠加双计）。
	//      下载器 Finish(false) 已 ReleaseReserve（未用 reserve 归还），此处兜底清残余
	//      reserve（幂等），QW 结算后置 nil，QuotaCommitted 累加本轮 qw.Committed()（续传
	//      保留首轮 partial 占用，防覆盖漏计）供取消/删除对账；
	//   2）task.qw 已 nil（未建 QW / QW 已结算 / 磁盘真值）：以磁盘实际占用为基准 reconcile 到
	//      committed——增量（手动落盘/旧语义测试）Adjust 补入，减量（force 清 partial）
	//      Adjust 释放。scope 未装配恒 0。
	m.reconcileFailureQuota(task, actual)
	task.ReservedSize = actual
	task.Status = "failed"
	task.Error = errMsg
	// 终态为 failed 时清除 IntegrityStatus：damaged 语义是「completed 但内容异常可重下」，
	// 与 failed（不可恢复）冲突——failed 任务残留 damaged 会误导 API 消费者（子 agent
	// I2 发现：转存失败后 task=failed 仍带 integrity_status=damaged，口径不一）。
	task.IntegrityStatus = ""
	task.integritySames = 0
	task.integrityLastChecksum = ""
	// 诊断快照：失败归类 + 时间 + 原文 + 保留的部分产物（供"失败后仍可查/可决策重试"）。
	if task.DownloadDone {
		task.noteStage("transferring")
	} else {
		task.noteStage("downloading")
	}
	task.noteFailure(errMsg, actual, task.partialRelPath())
	task.UpdatedAt = time.Now()
	task.ExpiresAt = time.Now().Add(m.config.FailedTaskTTL)
	m.mu.Unlock()
	// 终态持久化失败会丢失 failed 状态（重启后可能被当作 downloading 重启），必须显式报错
	if err := m.saveTask(task); err != nil {
		m.logger.Error("persist failed task state, state may be lost on restart",
			"task_id", task.ID, "error", err)
	}
	m.metrics.TasksFailed.Add(1)
	// 失败事实通知装配层（登记事项 + 分类退避；2026-11-21）。回调不持锁。
	m.observeFailure(task)

	// 保留 .partial 供 ResumeTask 续传，仅清理临时文件与空目录。
	// keepFiles=true（转存失败场景）：已下载完整产物保留（Save 可取用/重试），不清理。
	// 保留产物策略（2026-11-24 用户裁定）：失败不得直接删掉已下载的产物。
	m.settleArtifactsOnFail(task, errMsg, keepFiles)
}

// failTaskOnStorageFull 处理失败路径中「磁盘占用超占位且 TryReserve 失败」的分支：
// 整目录删除防欠计（先释放旧占位 + 租户 Scope 回拨），并发布 failed 终态。
// 调用方持 m.mu 写锁；删除失败并入 task.Error 保持可观测。
func (m *CloudDownloadManager) failTaskOnStorageFull(task *CloudTask, errMsg string) {
	oldReserved := task.ReservedSize
	// 顺序不变量同 storage-full-after-download 分支：先删任务目录、后发布 failed，
	// 否则观察者可能读到 failed 时 .partial / 最终文件仍在盘上（同一类可观测窗口）。
	// 删除失败同样做有界重试（见 removeWithRetry），耗尽后并入 task.Error 保持可观测。
	removeErr := m.removeTaskDirWithRetry(task.Owner, task.ID)
	// **删除确认后再归还**（独立复审 P2，2026-10-18）：此前先释放旧占位 + releaseTaskScope 再删除
	// ⇒ 删除失败时「字节仍在盘上而账本已归还」（fail-open）。改为：仅当删除成功（或目录已不存在）
	// 才归还；失败则保持占账，由过期清理路径重试删除。
	if removeErr == nil {
		if oldReserved > 0 {
			m.storage.ReleaseCloud(oldReserved)
		}
		m.releaseTaskScope(task) // 整目录删除：QW committed + reserve 与 QuotaCommitted 一并回拨
		task.ReservedSize = 0
	} else {
		m.logger.Error("storage full after download, remove task dir failed",
			"task_id", task.ID, "owner", task.Owner, "error", removeErr)
	}
	task.Status = "failed"
	task.Error = cleanupIncompleteError(errMsg, removeErr)
	task.UpdatedAt = time.Now()
	task.ExpiresAt = time.Now().Add(m.config.FailedTaskTTL)
	m.mu.Unlock()
	if saveErr := m.saveTask(task); saveErr != nil {
		m.logger.Error("persist failed task after storage-full cleanup", "task_id", task.ID, "error", saveErr)
	}
	m.metrics.TasksFailed.Add(1)
}

// reconcileFailureQuota 失败路径的租户 Scope 对账（调用方持 m.mu）：
// task.account 存活 → 仅归还未用 reserve（committed 已实时记账，不得再 Adjust 双计）；
// account nil（直写/手动落盘路径）→ 以磁盘实际占用为基准 reconcile 到 committed
// 并记入新建 account（使 releaseTaskScope 统一释放）。scope 未装配恒 0。
func (m *CloudDownloadManager) reconcileFailureQuota(task *CloudTask, actual int64) {
	if task.account != nil {
		// 续传场景 account 保留首轮 partial 占用（committed 已实时记账），仅归还未用 reserve。
		task.account.ReleaseReserve()
	} else if scope := m.quotaScope(task.Owner); scope != nil {
		// account nil（直写/手动落盘路径）：以磁盘实际占用为基准 reconcile 到 committed，
		// 并把占用记入新建 account——使 releaseTaskScope 统一释放（否则 DeleteTask 释放
		// 只看 account，手动落盘用例会悬空）。scope 未装配恒 0（既有语义）。
		if actual != 0 {
			if task.account == nil {
				task.account = quota.NewTaskAccountReconcile(scope)
			}
			task.account.AdjustCommitted(actual)
		}
	}
}

// cleanupTaskDirOnFail 保留 .partial 供 ResumeTask 续传，仅清理临时文件与空目录。
func (m *CloudDownloadManager) cleanupTaskDirOnFail(task *CloudTask) {
	taskDir := m.TaskDirFor(task.Owner, task.ID)
	if taskDir == "" {
		return
	}
	entries, err := os.ReadDir(taskDir)
	if err != nil {
		return
	}
	hasPartial := false
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(e.Name(), ".partial") {
			hasPartial = true
			continue
		}
		if strings.Contains(e.Name(), ".tmp.") {
			_ = os.Remove(filepath.Join(taskDir, e.Name()))
		}
	}
	if !hasPartial {
		if err := os.RemoveAll(taskDir); err != nil {
			m.logger.Warn("failed to clean up task dir on fail", "task_id", task.ID, "error", err)
		}
	}
}

// refreshTaskGroup 任务进入终态（completed/failed/cancelled）后刷新所属组状态。
// 无组或状态非终态时为空操作。仅读取内存字段，不持有调用方锁。
func (m *CloudDownloadManager) refreshTaskGroup(task *CloudTask) {
	m.mu.RLock()
	status := task.Status
	groupID := task.GroupID
	m.mu.RUnlock()
	if groupID == "" {
		return
	}
	switch status {
	case "completed", "failed", "cancelled":
		m.UpdateGroupStatus(groupID)
	}
}

// findByURL 查找相同 URL 且对请求者 owner 可见的活跃任务（去重）。
// 仅匹配 pending/downloading 状态（排除 completed/failed/cancelled）。
// owner 非空时只匹配同 owner 或空 owner（全局）任务——跨 owner 的同 URL 任务不吸收，
// 避免把 A 的任务泄露给 B（IDOR）或让 B 的请求复用 A 的下载。
// **语义一致判定**（M3 深化，2026-10-05 rebase 复核）：map 遍历序不稳——同 URL 下
// 可能先命中「参数不匹配」的任务就返回 nil（错过参数匹配者 → 重复创建）。必须先扫
// 全部同 URL 任务，找到第一个与 params 语义一致者；无匹配者才返回 nil。调用方
// CreateTask 仅在「既有语义一致」时吸收。
// 复杂度注记：n = 单次请求的 URL 条目数，未构成实测瓶颈；若将来单批支持到数百级再引入 url→ID 索引。
func (m *CloudDownloadManager) findByURL(url, owner string, params TaskParams) *CloudTask {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, t := range m.tasks {
		if t.URL == url && (t.Status == "pending" || t.Status == "downloading") && authn.OwnerVisible(t.Owner, owner) &&
			sameTaskParams(t, params) {
			// **必须深拷贝**（2026-11-27 同族补漏，与 ListTasks 一致）：该快照会被
			// CreateTask **直接返回给调用方**（HTTP 层随后在解锁后 json.Marshal）⇒ 逃逸到
			// 后续步骤后与锁内的原地写（recordChunkState 改 Chunks[i]、诊断写）无同步 ⇒ RACE。
			return deepCopyTask(t)
		}
	}
	return nil
}

// GetTask 返回任务的快照（副本），按请求者 owner 过滤（跨 owner 视为不存在）。
