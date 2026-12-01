// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// manager_retryloop.go 承载**重试循环**：重试循环、单次尝试、退避 / Retry-After 与可重试判定。
//
// 与既有 `manager_retry.go` 的分工：后者是**按选择器挑任务**（`SelectRetryable`），无下载逻辑；
// 本文件是**把一次下载重试到底**的执行循环。
package cloud

import (
	"context"
	"errors"
	"time"

	"github.com/cocomhub/sproxy/pkg/downloader"
)

// runRetryLoop 执行带重试的下载主循环：每次尝试独立超时（超时可重试续传，用户取消
// 不可重试）。外层 ctx（同步下载的请求 ctx）已取消而内层未取消 = 客户端断连：立即
// 交还，由 downloadDone 处转入异步继续，避免阻塞 handler 至重试耗尽。
func (m *CloudDownloadManager) runRetryLoop(ctx context.Context, dlCtx context.Context, task *CloudTask, destPath string) (*downloader.Result, error) {
	maxRetries := m.config.MaxRetries
	var result *downloader.Result
	var downloadErr error
	var timedOut bool
	// retryAfter 是上一次失败携带的服务端建议等待（Retry-After，0 = 未指定）。
	var retryAfter time.Duration
	for attempt := range maxRetries {
		// 外层 ctx（同步下载的请求 ctx）已取消而内层未取消 = 客户端断连：
		// 立即交还，由 downloadDone 处转入异步继续，避免阻塞 handler 至重试耗尽。
		if outerCtxCancelled(ctx, dlCtx) {
			downloadErr = ctx.Err()
			break
		}
		if stopped, waitErr := m.retryAttemptWait(ctx, dlCtx, attempt, task, maxRetries, retryAfter); stopped {
			downloadErr = waitErr
			break
		}

		// 单次尝试：下载（持槽）→ 释放槽 → 校验（槽外）。aborted=true 表示尝试被
		// 取消/槽获取失败（终态由调用方分派），或校验 done（成功/阻断）要求退出循环。
		var aborted bool
		result, timedOut, aborted, downloadErr = m.runSingleAttempt(ctx, dlCtx, task, destPath)
		if aborted {
			break
		}

		// 用户取消/任务删除：停止重试
		if dlCtx.Err() != nil {
			downloadErr = dlCtx.Err()
			break
		}
		// 仅重试可重试错误（网络/5xx）或本次尝试超时；最后一次尝试失败不再重试。
		if !shouldRetryDownload(downloadErr, timedOut, attempt, maxRetries) {
			break
		}
		// 完整性重下（errIntegrityFail 可重试分支）：回拨本次已下载字节（account
		// committed + 全局账本），否则重下覆盖写时同一 QuotaWriter account 再 commit
		// 一次 → 租户 Scope committed 虚高一倍（与 transfer 重下路径 NM2 对齐）。
		// 按磁盘真值回拨（stat destPath）而非 result.Size：动态源重下后尺寸可能不同。
		// 不回拨会误触同租户其它下载 ErrStorageFull（owner 配额接近上限时）。
		m.releaseIntegrityRetryBytes(task, result, destPath, downloadErr)
		retryAfter = downloader.RetryAfterOf(downloadErr)
	}
	// R2-P2：完整性校验失败重试耗尽（errIntegrityFail 已不可重试）且任务非 must-pass →
	// 按规格「默认放行标记 damaged」处理（而非 failTask——动态源每次内容不同时，
	// checksum 不一致永不触 permanent，耗尽后应放行标记而非失败）。
	return m.handleIntegrityExhausted(result, downloadErr, task)
}

// runSingleAttempt 单次下载尝试：acquire 下载槽 → 置 downloading → 下载 → 释放槽
// → 完整性校验（槽外）。返回 (result, timedOut, aborted, err)——aborted=true 表示尝试
// 被取消/槽获取失败（终态由调用方分派），或校验 done（成功/阻断）要求退出循环。
// error 置于最后（ST1008）。
func (m *CloudDownloadManager) runSingleAttempt(ctx context.Context, dlCtx context.Context, task *CloudTask, destPath string) (*downloader.Result, bool, bool, error) {
	// 每次尝试独立获取下载槽（下载完成后释放——完整性校验在槽外执行，不阻塞
	// 其它下载；重下时重新 acquire）。
	if !m.acquireDownloadSlot(dlCtx, task) {
		return nil, false, true, dlCtx.Err()
	}
	// 取得槽后复查取消：CancelTask 可能在 acquire 与这里之间执行。
	m.mu.RLock()
	cancelled := task.Status == "cancelled"
	m.mu.RUnlock()
	if cancelled {
		m.releaseDownloadSlot()
		return nil, false, true, dlCtx.Err()
	}
	// 置 downloading（幂等：重试 attempt 状态已 downloading 仍通过）——必须持槽后
	// 才置，保证「downloading 状态 ≤ 持槽数」并发上限不变量。置位失败（任务被
	// 取消/删除）→ 放弃本 attempt，终态由调用方分派。
	if !m.markDownloading(task) {
		m.releaseDownloadSlot()
		return nil, false, true, dlCtx.Err()
	}
	_ = m.saveTask(task)
	m.metrics.ActiveDownloads.Add(1)
	result, downloadErr, timedOut := m.runDownloadAttempt(ctx, dlCtx, task, destPath)
	m.metrics.ActiveDownloads.Add(-1)
	m.releaseDownloadSlot()

	// 成功分支收尾：记录 ETag + 完整性判定（fail→重下哨兵继续循环；must-pass→阻断哨兵；
	// 默认 permanent→damaged 放行 nil → done=true 直接 break 按完成处理）。
	// 完整性校验绑定 **dlCtx（任务生命周期）**而非外层 ctx（请求生命周期）：
	// 客户端断连（outerCtxCancelled 交还）后异步继续时校验仍须完成；仅任务被
	// 取消/删除（dlCtx 取消）才中止校验（video ffprobe 阻塞等待结果，内部超时兜底）。
	if done, dErr := m.postDownloadCheck(dlCtx, task, destPath, result, downloadErr); done {
		return result, timedOut, true, dErr
	} else {
		downloadErr = dErr
	}
	return result, timedOut, false, downloadErr
}

// handleIntegrityExhausted 处理完整性校验失败重试耗尽：errIntegrityFail + 非 force →
// damaged 放行（completed + 标记）；否则原样返回（force 阻断 / 其他错误上行）。
//
// 口径（对抗评审 R1-F1 记录）：本函数只可能接到两种 errIntegrityFail 耗尽场景——
// ① checksum 每轮不同（动态源，integritySames 恒为 1，永不触 permanent）→ 耗尽后
// damaged 放行（用户裁定：默认放行标记，可 M2 重下自愈）；② MaxRetries=1 单失败
// （sames=1，checksum 稳定）→ 单次校验失败即 damaged（偏激进但非致命——damaged
// 允许重下修复，且任务仍 completed 可用）。两次 checksum 一致的场景（sames>=2）由
// resolveIntegrityTaskErr 在 permanent 分支提前出循环，不会走到本函数。
func (m *CloudDownloadManager) handleIntegrityExhausted(result *downloader.Result, downloadErr error, task *CloudTask) (*downloader.Result, error) {
	if errors.Is(downloadErr, errIntegrityFail) && !task.IntegrityMustPass {
		m.setTaskIntegrityStatus(task, "damaged")
		return result, nil
	}
	return result, downloadErr
}

// outerCtxCancelled 外层 ctx 已取消而内层未取消 = 客户端断连（立即取消继续重试）。
func outerCtxCancelled(ctx, dlCtx context.Context) bool {
	return ctx.Err() != nil && dlCtx.Err() == nil
}

// retryAttemptWait 等待重试（仅 attempt>0 时触发）：等待期间用户取消/客户端断线则
// 立即停止并返回停止原因；等待结束输出重试日志。返回 stopped=true 表示应终止重试。
func (m *CloudDownloadManager) retryAttemptWait(ctx, dlCtx context.Context, attempt int, task *CloudTask,
	maxRetries int, retryAfter time.Duration) (bool, error) {
	if attempt <= 0 {
		return false, nil
	}
	stopped, waitErr := m.retryWait(ctx, dlCtx, retryDelay(m.config.RetryDelay, retryAfter))
	if stopped {
		return true, waitErr
	}
	m.logger.Info("retrying download", "task_id", task.ID, "url", redactURLForLog(task.URL), "attempt", attempt+1, "max", maxRetries)
	return false, nil
}

// recordTaskETag 把下载结果的 ETag 记录到任务（续传重试二次校验与客户端 API 读取用）。
func (m *CloudDownloadManager) recordTaskETag(task *CloudTask, result *downloader.Result) {
	if result.ETag != "" {
		m.mu.Lock()
		task.ETag = result.ETag
		m.mu.Unlock()
	}
}

// shouldRetryDownload 判定下载错误是否可重试：仅重试可重试错误（网络/5xx）或本次尝试
// 超时；最后一次尝试失败不再重试。用户取消/任务删除由调用方以 dlCtx.Err() 先行判定。
func shouldRetryDownload(downloadErr error, timedOut bool, attempt, maxRetries int) bool {
	// 完整性判定「重下」哨兵（errIntegrityFail，1 次异常）可重试（重下）：
	// 复用退避避免损坏/瞬时异常文件直接放行，溢出前重试。
	if errors.Is(downloadErr, errIntegrityFail) {
		return attempt < maxRetries-1
	}
	// 完整性判定「永久」哨兵（errIntegrityPermanent，两次一致仍异常）不在此重试：
	// 由调用方按任务处置（默认 damaged 放行 / Force 阻断），立刻出循环。
	if errors.Is(downloadErr, errIntegrityPermanent) {
		return false
	}
	var retryable *downloader.RetryableError
	if !errors.As(downloadErr, &retryable) && !timedOut {
		return false // 非可重试错误：停止
	}
	return attempt < maxRetries-1
}

// maxRetryAfter 是服务端 Retry-After 的等待上限（防异常超长值把任务挂死）。
const maxRetryAfter = 5 * time.Minute

// retryDelay 返回本次重试的实际等待时长：优先服务端 Retry-After（封顶 maxRetryAfter），
// 否则用配置的固定 RetryDelay。
func retryDelay(base, retryAfter time.Duration) time.Duration {
	if retryAfter <= 0 {
		return base
	}
	if retryAfter > maxRetryAfter {
		return maxRetryAfter
	}
	return retryAfter
}

// retryWait 重试等待（等待期间用户取消/客户端断连则立即停止）。返回 stopped=true
// 表示等待被打断（err 为停止原因）。
func (m *CloudDownloadManager) retryWait(ctx, dlCtx context.Context, delay time.Duration) (stopped bool, err error) {
	m.metrics.TasksRetried.Add(1)
	select {
	case <-time.After(delay):
		return false, nil
	case <-dlCtx.Done():
		return true, dlCtx.Err()
	case <-ctx.Done():
		return true, ctx.Err()
	}
}

// runDownloadAttempt 执行单次下载尝试：每次尝试独立超时（超时可重试续传，用户取消
// 不可重试——由 dlCtx 传播）、进度回调（锁外 markDirty 防 ABBA 死锁）、QuotaWriter
// sink 分派（任务 7 边写边记 + 自动补留）；及时释放本次尝试的定时器。返回结果、
// 错误与「本次尝试是否因独立超时到期」（timedOut，供重试判定）。
func (m *CloudDownloadManager) runDownloadAttempt(ctx context.Context, dlCtx context.Context, task *CloudTask, destPath string) (*downloader.Result, error, bool) {
	attemptCtx := dlCtx
	var attemptCancel context.CancelFunc
	if m.config.DownloadTimeout > 0 {
		attemptCtx, attemptCancel = context.WithTimeout(dlCtx, m.config.DownloadTimeout)
	}

	// 分块状态经 ctx 通道上报（按任务隔离）：写入 task.Chunks（同 index 覆盖，上限 chunkStateCap）。
	attemptCtx = downloader.WithChunkProgress(attemptCtx, func(st downloader.ChunkState) {
		m.mu.Lock()
		recordChunkState(task, st)
		id := task.ID
		m.mu.Unlock()
		m.markDirty(id)
	})

	progressFn := func(downloaded, total int64) {
		m.mu.Lock()
		task.Downloaded = downloaded
		if total > 0 {
			task.TotalSize = total
		}
		// 进度采样（节流 10s / 阶段变化立即采样）：驱动 /progress 增量接口与 v2 速率曲线。
		recordProgressSample(task, downloaded, total, time.Now())
		id := task.ID
		m.mu.Unlock()
		// 在 m.mu 外调用 markDirty，避免与 flushDirty 的 dirtyMu → m.mu 形成 ABBA 死锁。
		// flushDirty 顺序：dirtyMu.Lock → saveTask(内部 m.mu.RLock)；
		// progress 回调顺序：m.mu.Lock → markDirty(dirtyMu.Lock)。
		// 将 markDirty 移出 m.mu 范围后锁序不再反转。
		m.markDirty(id)
	}

	// 主写盘路径：下载器支持 WriterDownloader 则注入 QuotaWriter sink（任务 7）
	// 边写边记 + 自动补留；否则退回普通 Download（仅全局账本）。
	// 下载器选择：按 URL 自动发现（downloader.Find，注册了 pikpak 后 mypikpak 分享 URL
	// 自动命中；http 等未注册 URL 回落配置默认下载器 m.dl——不改默认下载器语义）。
	dl := m.downloaderFor(task.URL)
	// damaged 定点修复优先（用户 2026-11-26）：先尝试「零尾扫描 + 定点补片」，
	// 修好则跳过整份下载；无法定点修复/失败则回落正常下载（不阻断任务）。
	if res, done := m.tryRebuildInPlace(attemptCtx, task, dl, destPath); done {
		if attemptCancel != nil {
			attemptCancel()
		}
		return res, nil, false
	}
	sinkFactory := m.downloadSinkFactory(task)
	var result *downloader.Result
	var downloadErr error
	if wd, ok := dl.(downloader.WriterDownloader); ok && sinkFactory != nil {
		result, downloadErr = wd.DownloadWithWriter(attemptCtx, task.URL, destPath, progressFn, sinkFactory)
	} else {
		result, downloadErr = dl.Download(attemptCtx, task.URL, destPath, progressFn)
	}

	// 及时释放本次尝试的定时器，避免累积到函数退出
	if attemptCancel != nil {
		attemptCancel()
	}
	return result, downloadErr, attemptCtx.Err() == context.DeadlineExceeded
}
