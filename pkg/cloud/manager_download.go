// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// manager_download.go 承载**下载执行主链**：executeDownload、任务审计 scope、下载并发槽。
package cloud

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/downloader"
)

// executeDownload 执行实际下载逻辑。
// 注意：调用者必须保证在调用前已调 m.wg.Add(1)，函数退出时自动 m.wg.Done()。
func (m *CloudDownloadManager) executeDownload(ctx context.Context, task *CloudTask) {
	defer m.wg.Done()
	// handedOff 标记"同步下载断连后已把下载转交给新 goroutine"：
	// 转交时 running 标记由新 goroutine 接管，旧 goroutine 的 defer 不得清除，
	// 否则新 goroutine 会短暂丢失 running，导致 ResumeTask 并发启动。
	var handedOff bool
	// 创建可取消的 context（从 Background 派生，使客户端断连后下载可继续异步重试）。
	// 必须在等待信号量之前注册 cancelFuncs：排队中的任务也能被取消/删除。
	dlCtx, cancel := context.WithCancel(context.Background()) // NOSONAR: S8239 — 刻意从 Background 派生：客户端断连后下载任务继续异步重试（见上注释）
	defer cancel()

	// 审计作用域：为任务创建独立 sink（FileSink），经 WithContext 注入 ctx/dlCtx，供
	// download/transfer/以及加密卷 WriteFile 的 encrypt 阶段经 audit.From 取用。
	// sink 不可写/NewScope 失败时审计整体降级为 no-op，绝不阻塞下载（inject 内部处理）。
	ctx, dlCtx, auditClose := m.injectTaskAudit(ctx, dlCtx, task)
	defer auditClose()

	// cleanupRunning 清理 running/cancelFuncs 标记。
	// 拆为独立函数，让 panic recovery 可先调用 failTask 再清理。
	// 同时在此释放「已放弃」任务的租户配额（取消/删除）：释放必须发生在**最后一次
	// commit 之后**，goroutine 退出是唯一能保证这一点的时点。顺序：**先清 running、
	// 后释放**（releaseAbandonedTaskScope 判据以 running 为唯一依据，先清使释放时
	// running 已清 ⇒ 配额归零；若先释放则判据见 running 为真跳过，释放点错过——
	// T3 泄漏窗口根治关键）。不变量结论：release 与 delete(running) 同一 m.mu 临界区，
	// waitTaskStopped 观察者（running 已清）必在释放完成后醒来。
	//
	// 注册时机：必须在写入任何运行时标记（cancelFuncs/running）**之前**注册。标记一旦
	// 写入就必须有人负责清除；若在写入之后、defer 注册之前发生 panic，会留下永久 running
	// 标记——CancelTask 会把租户配额释放推迟到「goroutine 退出路径」，而该 goroutine 已经
	// 退出 ⇒ 释放永不发生，同时 ResumeTask 也会因 running 为真而永久拒绝恢复。
	cleanupRunning := func() {
		if handedOff {
			return
		}
		m.mu.Lock()
		// T3：先清 running 再释放——releaseAbandonedTaskScope 判据以 running 为唯一依据，
		// 先清使释放时 running 已清（goroutine 已退 ⇒ 配额归零）；若先释放则判据见
		// running 为真跳过，释放点错过（本次泄漏窗口 CI run 35419872637 根治关键）。
		m.clearRunningLocked(task.ID)
		delete(m.cancelFuncs, task.ID)
		m.releaseAbandonedTaskScope(task)
		// **释放之后**才通知停止（waitTaskStopped 返回 ⇒ 配额已归零，见 signalStoppedLocked）。
		m.signalStoppedLocked(task.ID)
		m.mu.Unlock()
	}
	defer cleanupRunning()

	// 标记运行中：ResumeTask/Cancel 竞争保护依赖该标记区分"goroutine 仍存活"
	// 与"已退出"。必须在任何可能的写盘操作前设置。
	m.mu.Lock()
	m.cancelFuncs[task.ID] = cancel
	m.markRunningLocked(task.ID)
	m.mu.Unlock()

	// 任务进入终态后刷新所属组状态，保证持久化的组状态不滞后于子任务实际进展
	defer m.refreshTaskGroup(task)

	// panic recovery 放在最后（最外层 defer，最先执行），
	// 确保 panic 时先调用 failTask 再清理 running（避免 ResumeTask 在 failTask
	// 完成前误判 goroutine 已退出并发起重写 .partial）。
	defer func() {
		if r := recover(); r != nil {
			m.logger.Error("panic in download", "task_id", task.ID, "panic", r)
			m.failTask(task, fmt.Sprintf("panic: %v", r))
			// failTask 之后刷新组状态（panic 时 refreshTaskGroup 已先执行，但那时状态是
			// downloading 非终态，这里再调一次确保用 failed 状态更新组）。
			m.refreshTaskGroup(task)
		}
	}()

	// 竞态守卫：goroutine 启动前/排队期间任务可能已被取消（CancelTask 已置
	// cancelled 并释放存储）。此时直接退出，不启动下载、不覆盖终态。
	m.mu.RLock()
	cancelled := task.Status == "cancelled"
	m.mu.RUnlock()
	if cancelled {
		m.logger.Info("download skipped, task was cancelled before start", "task_id", task.ID)
		return
	}

	m.logger.Info("download started", "task_id", task.ID, "url", redactURLForLog(task.URL), "filename", task.Filename)

	// 构建目标文件路径（按任务 owner 落租户 cloud 桶）
	taskDir := m.TaskDirFor(task.Owner, task.ID)
	if taskDir == "" {
		m.logger.Warn("租户不可用，无法创建任务目录", "task_id", task.ID, "owner", task.Owner)
		m.failTask(task, "tenant unavailable")
		return
	}
	if err := os.MkdirAll(taskDir, 0755); err != nil {
		m.logger.Warn("创建任务目录失败", "task_id", task.ID, "dir", taskDir, "error", err)
		m.failTask(task, fmt.Sprintf("create task dir: %v", err))
		return
	}
	destPath := filepath.Join(taskDir, task.Filename)

	// C2：**产物已完整**（下载成功后才崩在转存前/终态前）⇒ 跳过重复下载，直接进入后续阶段。
	// 为什么必须做：下载完成时 `.partial` 已被改名成正式产物，而续传只认 `.partial`
	// ⇒ 直接重下会把已下完的整个文件丢掉重来（TB 级源代价极高）。
	if reused := m.reuseDownloadedArtifact(task, destPath); reused != nil {
		m.logger.Info("cloud download: 复用已完成的下载产物，跳过重复下载",
			"task_id", task.ID, "size", reused.Size, "transfer", task.Transfer != nil)
		var handled bool
		if handled, reused = m.transferAfterDownload(ctx, dlCtx, task, destPath, reused); handled {
			return
		}
		m.finalizeCompleted(task, reused, destPath)
		m.cleanupCloudIfNotNeeded(task, destPath)
		return
	}

	// 阶段打点（2026-11-26）：下载开始 → downloading（v2 阶段时间轴 + 采样）。
	m.setStage(task, "downloading")

	// 执行下载（带重试）。审计：download 阶段 span 由 runDownloadWithAudit 包裹（收敛复杂度）——
	// 其内部 runRetryLoop（含 #743 完整性校验管道 + 并发槽 acquire/释放）逐次执行，完整性与
	// 审计双语义并集保留。
	result, downloadErr := m.runDownloadWithAudit(ctx, dlCtx, task, destPath)
	// downloadDone 段：任务删除竞态守卫 + 失败路径分派（异步继续 / 取消 / failTask）。
	// 返回 handled=true 表示已由本函数处理终态（调用方直接返回）；异步转交分支经
	// handedOff 指针置位（旧 goroutine 的 defer 不清除 running/cancelFuncs）。
	if m.handleDownloadDone(ctx, dlCtx, task, destPath, result, downloadErr, &handedOff) {
		return
	}
	// C2：下载成功 ⇒ 立即持久化「产物完整」标记（在转存/终态之前）。崩溃/被 kill 后恢复时
	// 据此跳过重复下载；转存失败触发的「文件异常重下」与显式 resume 会清掉该标记。
	m.markDownloadArtifactDone(task, destPath, result)
	// 期望 checksum 校验（转存前；空 = 不校验）。不一致 ⇒ 按 content_mismatch 失败，
	// 由事项中心/重试轮换来源（见 manager_multisource.go）。
	if verr := m.verifyExpectedChecksum(task, resultViewOf(result), destPath); verr != nil {
		m.failTask(task, verr.Error())
		return
	}
	// 转存（客户端任务参数 Transfer 非 nil）：下载产物 → 目标卷（secretdata 自动加密/
	// 普通卷纯上传），流程层不感知加密。失败分类：目标卷异常 3 次指数重试；文件异常
	// 删本地重下载（两次校验和一致仍失败 → 任务失败）。KeepLocal=false 转存成功后删本地。
	if task.Transfer != nil {
		m.setStage(task, "transferring") // 阶段打点：下载完成 → 转存
	}
	var handled bool
	if handled, result = m.transferAfterDownload(ctx, dlCtx, task, destPath, result); handled {
		return
	}
	// 成功路径终态提交：锁内复查存在/未取消 → 全局账本对账 → 置 completed。
	// F1：result 已是转存重下后的最终值（finalize 收口一致）。
	m.finalizeCompleted(task, result, destPath)
	// b1/M4：Save=false 且客户端不下载本地 → 服务端自动删 cloud 桶文件并记录清理状态
	// （审计可查，客户端异常也不残留）。统一在 finalize 后执行（此前只在
	// transferAfterDownload 内——纯下载 Transfer==nil 亦可，只要满足同门）。
	// 客户端要下载本地（DownloadLocal=true）→ 保留（链式 archive/下载拉取后客户端删）。
	// save=true 由客户端链式 keep-files/显式 delete 控制。
	m.cleanupCloudIfNotNeeded(task, destPath)
}

// cleanupCloudIfNotNeeded Save=false 且客户端不下载本地时服务端删 cloud 桶文件（save=false
// 语义的单一收口；executeDownload 成功尾部调用）。客户端拉取本地/保留副本时不删。
func (m *CloudDownloadManager) cleanupCloudIfNotNeeded(task *CloudTask, destPath string) {
	if task.Save || task.DownloadLocal {
		return
	}
	m.cleanupTaskCloud(task, destPath)
}

// newTaskAuditScope 构造任务级审计作用域（Logger + 收口 func）：
//   - sink 落 `<用户缓存目录>/sproxy/audit/<taskID>.audit.log`（见 auditSinkDir；
//     私有目录，不落共享临时目录）；NodeID 暂不注入（云任务无节点身份概念，空即省略）。
//   - 任意失败（取不到私有目录/sink 建不了/NewScope 错）返回 (nil, noop)——审计是可降级能力，
//     绝不阻塞下载；但**告警可见**（禁静默降级：宁可禁用也不落到他人可读/可改的位置）。
//
// 返回的 close 函数需在下载 goroutine 收尾（defer）调用：Flush + 把 sink 中全部行复制进
// task.Audit（终态任务持久化）+ 关闭底层 FileSink。
func (m *CloudDownloadManager) newTaskAuditScope(task *CloudTask) (*audit.Service, *audit.FileJournal, func()) {
	j, jerr := audit.NewFileJournal(audit.FileJournalConfig{
		Dir:      m.auditSinkDir(),
		Layout:   audit.LayoutPerScope,   // 每任务一段（等价旧 <taskID>.audit.log）
		Scope:    audit.ScopeID(task.ID), // **作用域绑定**：只读写本任务的段（隔离语义）
		SyncMode: audit.SyncAlways,       // 证据级：每行 fsync（与旧 FileSink 同强度）
		Logger:   m.logger,
	})
	if jerr != nil {
		m.logger.Warn("audit journal unavailable, audit disabled for task",
			"task_id", task.ID, "error", jerr)
		return nil, nil, func() {}
	}
	svc, serr := audit.New(audit.Options{Journal: j, Logger: m.logger})
	if serr != nil {
		_ = j.Close()
		m.logger.Warn("audit scope unavailable, audit disabled for task",
			"task_id", task.ID, "error", serr)
		return nil, nil, func() {}
	}
	return svc, j, func() { m.finalizeTaskAudit(svc, j, task) }
}

// auditSinkDir 返回审计 sink 目录：**用户私有**缓存目录 `<UserCacheDir>/sproxy/audit`。
//
// 安全理由（实测缺口）：旧实现回落共享系统临时目录（/tmp/sproxy-audit）——路径可预测，
// 同机攻击者可**预置**同名目录或符号链接 ⇒ 审计文件被读取/删除/篡改/重定向（审计是证据，
// 完整性失效）。故不再回落共享路径；取不到私有目录时返回空串 ⇒ NewScopeSink 报错 ⇒
// 审计**禁用**（fail-closed + 告警），而不是降级到共享路径。
func (m *CloudDownloadManager) auditSinkDir() string {
	cd, err := os.UserCacheDir()
	if err != nil || cd == "" {
		return ""
	}
	return filepath.Join(cd, "sproxy", "audit")
}

// injectTaskAudit 为任务创建一个审计作用域并注入 ctx/dlCtx，返回 (新ctx, 新dlCtx, close)。
// 审计不可用时返回原样 ctx 与 noop close（绝不影响下载）。同时注入外层 ctx 与 dlCtx：
// transferAfterDownload 的转存路径用的是外层 ctx（既有语义，不改为 dlCtx 以免改变取消
// 传播），审计 logger 必须两端可达。close 需在下载 goroutine 收尾（defer）调用。
func (m *CloudDownloadManager) injectTaskAudit(ctx, dlCtx context.Context, task *CloudTask) (context.Context, context.Context, func()) {
	svc, _, close := m.newTaskAuditScope(task)
	if svc == nil {
		return ctx, dlCtx, close
	}
	// 作用域 = 任务 ID（等价旧 NewScope(task.ID) 的绑定）；span（download/transfer/encrypt）
	// 经 ctx 取用该作用域 ⇒ 全部落在同一 <taskID>.audit.log 段。
	sc, oerr := svc.Open(ctx, audit.ScopeID(task.ID))
	if oerr != nil {
		sc = nil
	}
	wrapped := func(c context.Context) context.Context {
		c = audit.WithService(c, svc)
		return audit.WithScope(c, sc)
	}
	return wrapped(ctx), wrapped(dlCtx), close
}

// runDownloadWithAudit 以审计 span 包裹 runRetryLoop（Begin("download") → End/Fail），
// 返回 (result, err) 与裸调用等价。抽出收敛 executeDownload 认知复杂度（gocognit 门禁）；
// 无审计 logger（audit.From 返回 nil）时等价于裸调用。带宽 = size / 耗时（近似，供监控）。
// 完整性判定结果（四态 ""/verified/damaged/unverified + 重下一致次数 integrity_sames）
// 随 End/Fail 双分支写入审计行 Meta，供完整性判定可审计（#743 下载完整性校验接入）。
// 失败分支对 errIntegrityPermanent（两次一致仍异常）把状态归一为 damaged（must-pass 阻断
// 路径 task.IntegrityStatus 未置，此处补全）；task.IntegrityStatus 已置则用之。runRetryLoop
// 返回后读 task 字段——manager 内单 goroutine 下载链（setTaskIntegrityStatus/checkDownloadIntegrity
// 的写与这里读同 goroutine，程序序 happens-before 成立）；读侧仍取 RLock 与写侧对称
// （A5-Minor：与 SnapshotTask/saveTask 的 RLock 读一致，固化显式不变量）。
// integrity_decision 区分 damaged 语义（A5-I2）：released = 默认放行（任务 completed）；
// blocked = must-pass 阻断（任务 failed）。二者均以 integrity_status="damaged" 聚合，
// 决策列消除「已释放损坏」与「强制阻断」的过滤歧义。
func (m *CloudDownloadManager) runDownloadWithAudit(ctx, dlCtx context.Context, task *CloudTask, destPath string) (*downloader.Result, error) {
	dlSpan := audit.BeginSpan(dlCtx, "download")
	dlStart := time.Now()
	result, downloadErr := m.runRetryLoop(ctx, dlCtx, task, destPath)
	m.mu.RLock()
	integrityStatus := task.IntegrityStatus
	integritySames := task.integritySames
	m.mu.RUnlock()
	if integrityStatus == "" && errors.Is(downloadErr, errIntegrityPermanent) {
		integrityStatus = "damaged"
	}
	integrityDecision := ""
	if integrityStatus == "damaged" {
		if downloadErr == nil && result != nil {
			integrityDecision = "released"
		} else if task.IntegrityMustPass {
			integrityDecision = "blocked"
		}
	}
	if downloadErr == nil && result != nil {
		var bw int64
		if dur := time.Since(dlStart); dur > 0 && result.Size > 0 {
			bw = int64(float64(result.Size) / dur.Seconds())
		}
		dlSpan.End("bytes", result.Size, "bw_bps", bw,
			"integrity_status", integrityStatus, "integrity_sames", integritySames,
			"integrity_decision", integrityDecision)
	} else {
		dlSpan.Fail(sanitizeAuditError(downloadErr),
			"integrity_status", integrityStatus, "integrity_sames", integritySames,
			"integrity_decision", integrityDecision)
	}
	return result, downloadErr
}

// sanitizeAuditError 把错误脱敏为可安全持久化审计的错误（Row.Err = 脱敏文本）；nil 原样返回。
// 供 audit span 的 Fail 落盘——URL query（token/签名）不得进审计行（task.Audit + 磁盘审计文件
// 双持久化，且 TMPDIR 审计文件永不旋转，见 removeTaskAuditFile）。
func sanitizeAuditError(err error) error {
	if err == nil {
		return nil
	}
	return auditSanitizedErr{text: sanitizeAuditErr(err)}
}

// auditSanitizedErr 是脱敏后错误文本的 error 载体（Error() 返回 sanitizeAuditErr 的结果）。
type auditSanitizedErr struct{ text string }

func (e auditSanitizedErr) Error() string { return e.text }

// sanitizeAuditErr 把错误文本脱敏为适合审计落盘的 Err（S2，评审 Important）：
//   - 优先沿错误链提取 *url.Error（http.Client.Do 失败即此形态），以其 URL 重建
//     scheme://host/path（剥 RawQuery/Fragment——query 常携 token/签名凭据），避免完整
//     URL 明文 + query 落入审计行；
//   - 错误链无可解析的 *url.Error（如 context 取消、状态码等）→ 保持原样（文本不含 URL
//     结构即无此类凭据暴露面）。
func sanitizeAuditErr(err error) string {
	if err == nil {
		return ""
	}
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.URL != "" {
		if u, perr := url.Parse(uerr.URL); perr == nil && u.Scheme != "" && u.Host != "" {
			return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
		}
	}
	return err.Error()
}

// finalizeTaskAudit 任务收尾的审计收口：Flush（聚合 append 错误）→ 把 sink 中全部行复制进
// task.Audit（终态任务再 saveTask 落盘，审计随任务持久化）→ 关闭底层 sink。任何失败只记
// 日志、不阻断终态（审计为可增强能力）。
func (m *CloudDownloadManager) finalizeTaskAudit(svc *audit.Service, j *audit.FileJournal, task *CloudTask) {
	if err := svc.Flush(); err != nil {
		m.logger.Warn("audit flush failed", "task_id", task.ID, "error", err)
	}
	rows, rerr := j.Read(audit.EntryFilter{})
	if rerr != nil {
		m.logger.Warn("audit read failed", "task_id", task.ID, "error", rerr)
	}
	if len(rows) == 0 {
		_ = j.Close()
		return
	}
	var save bool
	m.mu.Lock()
	if stored, ok := m.tasks[task.ID]; ok {
		stored.Audit = rows
		// 仅终态才值得重存（中间态 downloading 由后续 saveTask 覆盖，原子写整任务）。
		save = stored.Status == "completed" || stored.Status == "failed" || stored.Status == "cancelled"
	}
	m.mu.Unlock()
	if save {
		if err := m.saveTask(task); err != nil {
			m.logger.Error("persist task audit failed", "task_id", task.ID, "error", err)
		}
	}
	_ = j.Close()
}

// runRetryLoop 执行带重试的下载主循环：每次尝试独立超时（超时可重试续传，用户取消
// 不可重试）。外层 ctx（同步下载的请求 ctx）已取消而内层未取消 = 客户端断连：立即
// 交还，由 downloadDone 处转入异步继续，避免阻塞 handler 至重试耗尽。
// acquireDownloadSlot 排队获取下载并发槽（排队期间可取消）。返回 true 表示已持有槽，
// 调用方负责在**下载完成后**立即释放（完整性校验在槽外执行，不阻塞其它下载）。
// 排队期间被取消不 failTask——终态由 CancelTask 写入。
func (m *CloudDownloadManager) acquireDownloadSlot(dlCtx context.Context, task *CloudTask) bool {
	select {
	case m.semaphore <- struct{}{}:
		return true
	case <-dlCtx.Done():
		m.logger.Info("queued download cancelled", "task_id", task.ID)
		return false
	}
}

// releaseDownloadSlot 释放下载并发槽（runDownloadAttempt 完成后立即调用——校验/转存
// 不占 MaxConcurrent 槽阻塞后续下载）。
func (m *CloudDownloadManager) releaseDownloadSlot() { <-m.semaphore }
