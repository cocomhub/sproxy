// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// manager_integrity.go 承载**下载完整性**：一致性检查、判定审计、失败分类与终态错误解析。
package cloud

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/integrity"
)

// checkDownloadIntegrity 是 runRetryLoop 成功分支的完整性判定嵌入点（步骤 4）：
// 依据下载器声明的完整性归属（IntegrityProvider 断言）与语义校验管道决定重下/放行/阻断。
//
// 判定逻辑（对齐设计规格 §3）：
//   - ① 权威匹配（ModeAuthority，下载器已在内部完成权威校验）→ 置 verified，跳过语义校验 → nil；
//   - ② 其余模式（Unknown/LocalOnly/SelfVerified）→ integrity.Lookup(ext)：
//   - nil（未知类型/无校验器装配）→ 视为通过（不误报 damaged）→ 返回 nil（不设状态）；
//   - Check 通过 → 返回 nil；
//   - Check 失败 → 语义异常：累计「本地 checksum 一致仍异常」次数（task.integritySames，
//     跨 attempt 保留）；2 次 → errIntegrityPermanent；1 次 → errIntegrityFail（重下）。
//
// 返回 nil 表示校验通过/跳过（继续完成路径）；errIntegrityFail/errIntegrityPermanent 由调用方
// 按错误处置段分派。destPath 供 Check 校验落盘文件；result.Checksum 作本地一致性累计依据。
func (m *CloudDownloadManager) checkDownloadIntegrity(ctx context.Context, task *CloudTask, destPath string, result *downloader.Result) error {
	// ① 权威匹配（下载器已权威确认，如 pikpak GCID 复算命中官方 hash）：跳过语义校验，
	// 直接 verified。判据用 **result.Integrity（本次下载产物级）**——pikpak finalizeDownload
	// 在 GCID 复算命中时置 ModeAuthority + AuthorityHash；IntegrityProvider 接口仅表达
	// 下载器类型声明（HTTP=self_verified / pikpak=awaiting_upload），不表达单次产物命中（R1-C1）。
	if result.Integrity == downloader.ModeAuthority && result.AuthorityHash != "" {
		m.setTaskIntegrityStatus(task, "verified")
		m.auditIntegrityDecision(ctx, "pass", "reason", "authority")
		return nil
	}
	// ② 语义校验（本地自洽）：Lookup 未命中（未知类型/无校验器装配）视为通过——
	// 不误报 damaged（Review Focus 1）。
	if m.integrityLookup == nil {
		m.auditIntegrityDecision(ctx, "pass", "reason", "no_checker")
		return nil
	}
	checker := m.integrityLookup(filepath.Ext(destPath))
	if checker == nil {
		// R2-P2：未知类型（无校验器）默认放行；force=true 时记录审计日志（显式强制
		// 校验对未覆盖类型名不副实——不阻断，但可审计覆盖缺口）。
		if task.IntegrityMustPass {
			m.logger.Warn("integrity-must-pass: 类型无校验器，跳过语义校验（覆盖范围外）",
				"task_id", task.ID, "ext", filepath.Ext(destPath))
		}
		m.auditIntegrityDecision(ctx, "pass", "reason", "unknown_type", "ext", filepath.Ext(destPath))
		return nil
	}
	checkerKind := checker.Kind()
	// 内存配额治理（用户裁定 2026-10-06）：Check 前按估算内存占用排队（不足等待释放）；
	// 单文件估算超配额 → 跳过校验标记 unverified（无校验能力 ≠ 损坏，不误判 damaged）。
	// 注：acquireCheckMem 的 Weighted 排队等待仍计入外层 download span DurMS（设计取舍：
	// 配额竞争属下载收尾环节，此处以 integrity_check_ms 单独隔离 Check 本体耗时）。
	est := integrity.MemEstimateOf(checker, destPath, result.Size)
	if m.checkMemOverQuote(est) {
		m.logger.Warn("integrity check skipped: estimate exceeds memory quota",
			"task_id", task.ID, "ext", filepath.Ext(destPath), "estimate_bytes", est)
		m.setTaskIntegrityStatus(task, "unverified")
		m.auditIntegrityDecision(ctx, "skip", "reason", "mem_quota", "integrity_checker", checkerKind, "estimate_bytes", est)
		return nil
	}
	release, acquired := m.acquireCheckMem(ctx, est)
	if !acquired {
		// 排队期间任务取消/删除（dlCtx 取消）：校验结果无意义（finalize 会丢弃取消
		// 结果），且跳过可避免启动 ffprobe 子进程残留；返回 nil 放行路径，最终由
		// finalizeCompleted 按取消/删除丢弃。
		m.auditIntegrityDecision(ctx, "skip", "reason", "cancelled", "integrity_checker", checkerKind)
		return nil
	}
	defer release()
	checkStart := time.Now()
	rpt, err := checker.Check(ctx, destPath, result.Size)
	checkMS := time.Since(checkStart).Milliseconds()
	if err != nil {
		// 校验执行本身出错（文件打开失败等）——不是语义异常，放行（不重下不误报）。
		// video Check 的 ctx 取消（任务取消/删除）也走此路径——后续 dlCtx.Err() 判定
		// 按取消处理，不当语义异常。
		m.logger.Warn("integrity check execution failed, treating as passed", "task_id", task.ID, "error", err)
		m.auditIntegrityDecision(ctx, "error", "reason", "check_exec", "integrity_checker", checkerKind, "integrity_check_ms", checkMS)
		return nil
	}
	if rpt.OK {
		m.setTaskIntegrityStatus(task, "verified")
		m.auditIntegrityDecision(ctx, "pass", "reason", "verified", "integrity_checker", checkerKind, "integrity_check_ms", checkMS)
		return nil
	}
	// 语义异常：累计「本地 checksum 一致仍异常」次数并分派 retry/release/block（跨 attempt）。
	return m.handleIntegrityMismatch(ctx, task, result, checkerKind, checkMS)
}

// auditIntegrityDecision 记一行逐次决策审计（A5-I1）：step="integrity"，decision 显式表达
// 本分支裁决——retry=重下 / release=放行 damaged / block=must-pass 阻断 / pass=通过 /
// error=校验执行错误 / skip=跳过未校验（reason 区分 mem_quota 与 cancelled）。附
// integrity_checker（校验器 Kind 类型标识）与 integrity_check_ms（语义校验单独计时——
// 区分「下载慢」vs「校验慢」）。logger 已注入 dlCtx（executeDownload:453），nil 时
// no-op 绝不阻塞下载（audit.From 链式安全）。
func (m *CloudDownloadManager) auditIntegrityDecision(ctx context.Context, decision string, kv ...any) {
	svc := audit.ServiceFrom(ctx)
	if svc == nil {
		return
	}
	args := make([]any, 0, 2+len(kv))
	args = append(args, "decision", decision)
	args = append(args, kv...)
	_ = svc.Log(ctx, audit.TypeLog, audit.LevelInfo, "integrity", args...)
}

// handleIntegrityMismatch 处理语义校验失败的收敛判定：累计「本地 checksum 一致仍异常」
// 次数（task.integritySames，跨 attempt 保留，持锁防 data race）。2 次 →
// errIntegrityPermanent，按任务配置把逐次决策记 block（must-pass 阻断）/ release（默认
// 放行 damaged，A5-I2）；1 次 → errIntegrityFail（重下）。
func (m *CloudDownloadManager) handleIntegrityMismatch(ctx context.Context, task *CloudTask, result *downloader.Result, checkerKind string, checkMS int64) error {
	m.mu.Lock()
	if result.Checksum != "" && result.Checksum == task.integrityLastChecksum {
		task.integritySames++
	} else {
		task.integritySames = 1
	}
	task.integrityLastChecksum = result.Checksum
	permanent := task.integritySames >= maxIntegritySames
	m.mu.Unlock()
	if permanent {
		// A5-I2 语义区分：同一 errIntegrityPermanent 哨兵按任务配置分派——must-pass 阻断
		// （任务 failed）记 block；默认放行（任务 completed+damaged）记 release。
		if task.IntegrityMustPass {
			m.auditIntegrityDecision(ctx, "block", "integrity_checker", checkerKind, "integrity_check_ms", checkMS)
		} else {
			m.auditIntegrityDecision(ctx, "release", "integrity_checker", checkerKind, "integrity_check_ms", checkMS)
		}
		return errIntegrityPermanent
	}
	m.auditIntegrityDecision(ctx, "retry", "integrity_checker", checkerKind, "integrity_check_ms", checkMS)
	return errIntegrityFail
}

// resolveIntegrityTaskErr 分派完整性校验失败（postDownloadCheck 调用）：
//   - errIntegrityFail（1 次异常）→ 返回 (false, 哨兵)——调用方 shouldRetryDownload 重下；
//   - errIntegrityPermanent（两次一致仍异常）+ must-pass → (false, 哨兵)——阻断上行 failTask；
//   - errIntegrityPermanent + 默认 → 置 damaged 返回 (true, nil)——直接按完成处理，
//     **不再重下**（防 timedOut 边界下已标 damaged 任务被超时重试语义多下一次）。
func (m *CloudDownloadManager) resolveIntegrityTaskErr(task *CloudTask, ierr error) (bool, error) {
	if !errors.Is(ierr, errIntegrityPermanent) {
		return false, ierr
	}
	if task.IntegrityMustPass {
		return false, ierr
	}
	m.setTaskIntegrityStatus(task, "damaged")
	return true, nil
}

// setTaskIntegrityStatus 持锁写 task.IntegrityStatus（与 SnapshotTask/saveTask 的
// RLock 读对称，防 data race——审查 P1 修复）。
func (m *CloudDownloadManager) setTaskIntegrityStatus(task *CloudTask, status string) {
	m.mu.Lock()
	task.IntegrityStatus = status
	m.mu.Unlock()
}

// postDownloadCheck 是 runRetryLoop 成功分支的收尾判定：记录 ETag + 完整性校验。
// 返回 (是否已到终态完成, 最终 downloadErr)：
//   - 本次尝试失败（downloadErr != nil）→ (false, 原错误)（继续循环或终止由调用方判定）；
//   - 成功但完整性校验失败 → resolveIntegrityTaskErr 分派（fail→重下哨兵继续循环 /
//     must-pass→阻断哨兵 / 默认 permanent→damaged 放行 **done=true** 直接完成）；
//   - 成功且校验通过/放行 → (true, nil)：调用方 break 按完成处理。
func (m *CloudDownloadManager) postDownloadCheck(ctx context.Context, task *CloudTask, destPath string, result *downloader.Result, downloadErr error) (bool, error) {
	if downloadErr != nil {
		return false, downloadErr
	}
	// 立即记录 ETag 到 task：续传重试时可通过 task.ETag 做二次校验，
	// 完成后客户端也可通过 API 读取 ETag 确认版本。
	m.recordTaskETag(task, result)
	// M3/F5（对抗评审）：IntegrityProvider 类型声明兜底到 result.Integrity——下载器
	// 未在 Result 填 Integrity 时（HTTP 三路径恒零值），用其声明补全（消除声明未消费
	// 死码；pikpak 已填 GCID 命中 ModeAuthority 则不改）。
	if result.Integrity == downloader.ModeUnknown {
		if ip, ok := m.downloaderFor(task.URL).(downloader.IntegrityProvider); ok {
			result.Integrity = ip.IntegrityMode()
		}
	}
	// 完整性判定嵌入点：成功下载后校验内容语义可用性（重下 / 放行 damaged /
	// must-pass 阻断三向分派在 resolveIntegrityTaskErr——damaged 放行直接 done）。
	if ierr := m.checkDownloadIntegrity(ctx, task, destPath, result); ierr != nil {
		return m.resolveIntegrityTaskErr(task, ierr)
	}
	return true, nil
}
