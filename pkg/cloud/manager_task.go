// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// manager_task.go 是**任务创建与复用**：CreateTask（含同 owner 去重）、SubmitAndStart
// （异步起点）、复用终态任务（reviveTerminalTask / collectTerminalCandidates）与清理辅助。
//
// 文件分工（2026-12 拆分，**纯搬移**；拆分说明同 manager.go 顶部）：
//
//	manager_task.go        创建/复用/提交
//	manager_integrity.go   完整性检查与判定（checkDownloadIntegrity / handleIntegrityMismatch）
//	manager_download.go    下载执行主链（executeDownload / 审计 scope / 下载槽）
//	manager_retryloop.go   重试循环与单次尝试（既有 manager_retry.go 是 SelectRetryable，两者不同）
//	manager_complete.go    完成/失败收口与持久化（finalizeCompleted / failTask / 配额对账）
//	manager_transfer.go    转存与产物结算（transferAfterDownload / 清理 / partial 处置）
package cloud

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"runtime"
	"syscall"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"

	"github.com/cocomhub/sproxy/pkg/quota"
)

// 自动去重：相同 URL 且**对请求者可见**（同 owner 或全局空 owner）的活跃任务返回已有任务。
func (m *CloudDownloadManager) CreateTask(method, url, filename string, totalSize int64, owner string, params TaskParams) (*CloudTask, error) {
	// 真空洞校验：不下载本地 + 不转存 + 不保留 cloud 桶 = 无任何产出 → 拒绝（fail-closed）。
	if !params.DownloadLocal && params.Transfer == nil && !params.Save {
		return nil, fmt.Errorf("%w：download_local=false + 无 transfer + save=false（无任何产出）", ErrNoOutput)
	}
	// 前置判断（避免浪费资源下载）：转存目标卷须在创建时已可解析（装配 + 协议声明）。
	if err := m.checkTransferVolumePreflight(params.Transfer, owner); err != nil {
		return nil, err
	}
	// URL 去重：仅对请求者可见的任务去重（跨 owner 的同 URL 任务不吸收，各自独立下载）。
	// M3：去重命中仅当**语义一致**（transfer/save/download_local 三参与请求相同）时吸收，
	// 否则不吸收创建新任务——否则本次的转存/保留意图被静默吞掉（去重吸收改变语义）。
	if existing := m.findByURL(url, owner, params); existing != nil {
		m.logger.Info("duplicate cloud download request, reusing existing task",
			"url", redactURLForLog(url),
			"existing_id", existing.ID,
			"existing_status", existing.Status,
		)
		return existing, nil
	}

	// 终态复用（用户 2026-11-26）：同一 URL 再次提交时——
	//   failed/cancelled（7d 内）⇒ 复活为 pending 并**保留已下载进度**（不再从 0 重下）；
	//   completed 且转存目标仍存在 ⇒ 幂等短路，直接返回该任务（不重复下载）。
	if reused := m.reuseTerminalTask(url, owner, params, filename); reused != nil {
		m.logger.Info("resubmit reused terminal task",
			"url", redactURLForLog(url), "task_id", reused.ID, "status", reused.Status)
		return reused, nil
	}

	// 预留存储空间（全局账本 storageMgr 保留，供 /api/stats 与既有测试；租户配额并行）。
	reserved := totalSize
	if reserved <= 0 {
		// 未知大小：自适应占位（可用空间按并发分摊；见 placeholderFor 的根因说明）。
		reserved = m.placeholderFor()
	}
	if err := m.storage.TryReserveCloud(reserved); err != nil {
		m.logger.Warn("storage full, cloud download rejected",
			"url", redactURLForLog(url),
			"requested_size", totalSize,
			"current_usage", m.storage.Usage(),
			"max_bytes", m.storage.MaxBytes(),
		)
		return nil, err
	}

	// P4/P5 租户配额（任务 7 迁移到下载流 QuotaWriter 边写边记）：
	//   - **已知大小**（totalSize>0）：创建期在**租户根 Scope**（上限=owner_quota）上做
	//     容量预检，不足即 507（保留"创建即拒绝"同步语义，与旧行为一致——旧实现创建期
	//     在 cloud 桶 Scope TryReserve 沿父链到租户根被拦截）；
	//   - **未知大小**（totalSize<=0）：不预检占位，延迟到下载流首次写盘（NewQuotaWriter
	//     占位 1 GiB 预留；失败→本次下载 failed）。小文件完成后 Scope 不再虚高 1 GiB 占位。
	// 预检用租户根 Scope 的 Available（父链向上汇总 committed+reserved）。Scope 装配在
	// quotaFor 注入的 cloud 桶 Scope；租户根经其父链不可直接取指针，改由装配时额外注入
	// 一个"租户根 Scope 解析器"不可得——故用 cloud 桶 Scope 上溯：Objective 简化为对
	// cloud 桶 Scope.TryReserve(totalSize) 立即 Release（副作用=沿父链校验租户根/全局上限）。
	if totalSize > 0 {
		if scope := m.quotaScope(owner); scope != nil {
			// 临时预留探测：TryReserve 沿父链校验（租户根 owner_quota + globalPool max），
			// 满足则立即 Release（探测不落地 committed）。满足=放行；不满足=507。
			err := scope.ProbeReserve(totalSize)
			if err != nil {
				m.storage.ReleaseCloud(reserved)
				m.logger.Warn("storage full, cloud download rejected",
					"url", redactURLForLog(url),
					"requested_size", totalSize,
					"owner", owner,
				)
				return nil, quota.ErrStorageFull
			}
		}
	}

	task := &CloudTask{
		ID:           newTaskID(),
		Owner:        owner,
		URL:          url,
		Method:       method,
		Filename:     filename,
		Status:       "pending",
		TotalSize:    totalSize,
		ReservedSize: reserved,
		// 浅拷贝 Transfer：组内多子任务共享同一请求指针时，各任务独立持有副本——
		// 避免并发组转存对同一 spec 的写-写竞争（同值写入，-race 可报）。深度只拷贝顶层字段
		// （Volume/Path 等；此前注释提及的 OwnerPrefix 字段已删除——它从无生产者/消费者）。
		Transfer:          cloneTransferSpec(params.Transfer),
		DownloadLocal:     params.DownloadLocal,
		Save:              params.Save, // 客户端任务参数（默认 true 保留；false = 完成即服务端清理）
		IntegrityMustPass: params.IntegrityMustPass,
		MetaExtra:         cloneMetaExtra(params.MetaExtra), // 转存产物自定义 meta（深拷贝防任务间共享 map 竞态）
		ExpectedChecksum:  params.ExpectedChecksum,
		FallbackSources:   append([]string(nil), params.FallbackSources...),
		CreatedAt:         time.Now(),
		UpdatedAt:         time.Now(),
		ExpiresAt:         time.Now().Add(m.config.TaskTTL),
	}

	m.mu.Lock()
	m.tasks[task.ID] = task
	m.mu.Unlock()

	_ = m.saveTask(task)
	m.logger.Info("cloud download task created",
		"task_id", task.ID,
		"url", redactURLForLog(url),
		"filename", filename,
		"reserved_size", totalSize,
	)
	m.metrics.TasksCreated.Add(1)
	// 注意：返回的是**活对象**（测试/内部调用依赖其可变性）。HTTP 装配层负责在序列化前取快照
	// （cloudTasksAdapter.SubmitAndStart → SnapshotTask），避免与下载 goroutine 的字段改写并发。
	return task, nil
}

// resubmitReuseWindow 是同 URL 重提时允许**复活**终态任务的时间窗（与 failed 任务保留期一致）。
const resubmitReuseWindow = 7 * 24 * time.Hour

// reuseTerminalTask 处理「同一 URL 再次提交」的终态复用（用户 2026-11-26）。
//
//   - failed / cancelled（7d 内）⇒ **复活为 pending**，保留 Downloaded / .partial / hybrid 续传状态，
//     调用方（SubmitAndStart）随即启动 ⇒ 慢源重试不再从 0 开始；
//   - completed 且**转存目标确实仍存在** ⇒ 幂等短路返回（避免重复下载同一内容）。
//
// 只复用 sameTaskParams 一致的任务：语义不同（transfer/save/download_local/integrity）时
// 吸收会静默吞掉本次请求意图。
func (m *CloudDownloadManager) reuseTerminalTask(url, owner string, params TaskParams, filename string) *CloudTask {
	revive, completed := m.collectTerminalCandidates(url, owner, params, filename)
	// completed 幂等短路：转存目标必须仍存在（避免"任务 completed 但文件已被删"的假成功）。
	for _, c := range completed {
		if m.transferTargetExists(c) {
			return c
		}
	}
	if revive == nil {
		return nil
	}
	return m.reviveTerminalTask(revive)
}

// matchesResubmit 判断已有任务是否与本次提交「同一意图」（URL/可见性/参数/文件名全等）。
// 文件名不同 = 用户要另一个落盘名，复用会静默沿用旧名（2026-11-26 实测发现）。
func matchesResubmit(t *CloudTask, url, owner string, params TaskParams, filename string) bool {
	if t == nil || t.URL != url || !authn.OwnerVisible(t.Owner, owner) {
		return false
	}
	if !sameTaskParams(t, params) {
		return false
	}
	return t.Filename == filename
}

// isRevivableStatus 判断任务状态是否可被「同 URL 重提」复活（失败/取消）。
func isRevivableStatus(status string) bool {
	return status == "failed" || status == "cancelled"
}

// collectTerminalCandidates 收集可复用的终态任务快照（failed/cancelled 取最新，completed 全部）。
func (m *CloudDownloadManager) collectTerminalCandidates(url, owner string, params TaskParams, filename string) (revive *CloudTask, completed []*CloudTask) {
	now := time.Now()
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, t := range m.tasks {
		if !matchesResubmit(t, url, owner, params, filename) {
			continue
		}
		if isRevivableStatus(t.Status) && now.Sub(t.UpdatedAt) <= resubmitReuseWindow {
			if revive == nil || t.UpdatedAt.After(revive.UpdatedAt) {
				revive = snapshotTask(t)
			}
			continue
		}
		if t.Status == "completed" && t.Transfer != nil {
			// 无转存的 completed 无法证明产物仍在，交给新建任务。
			completed = append(completed, snapshotTask(t))
		}
	}
	return revive, completed
}

// reviveTerminalTask 把失败/取消的任务复活为 pending（保留 Downloaded / 续传状态）。
func (m *CloudDownloadManager) reviveTerminalTask(revive *CloudTask) *CloudTask {
	m.mu.Lock()
	stored, ok := m.tasks[revive.ID]
	if !ok || m.running[stored.ID] || !isRevivableStatus(stored.Status) {
		m.mu.Unlock()
		return nil // 并发已变化（被删/被重试/已运行）⇒ 交回新建路径
	}
	stored.Status = "pending"
	stored.Error = ""
	stored.TransferErr = ""
	// 分块状态属于**上一轮会话**：复活后下载器会按新几何重新上报；不清会让 UI 显示旧的
	// "已完成块"（HTTP 下载器根本不报分块 ⇒ 旧矩阵永久残留）。进度采样（Progress）保留，
	// 它是跨重试的历史曲线，不清。
	stored.Chunks = nil
	stored.UpdatedAt = time.Now()
	stored.ExpiresAt = time.Now().Add(m.config.TaskTTL)
	snap := snapshotTask(stored)
	m.mu.Unlock()
	_ = m.saveTask(stored)
	m.metrics.TasksCreated.Add(1)
	return snap
}

// snapshotTask 返回任务的对外快照（深拷贝；不暴露运行时配额句柄）。
// 必须深拷贝：快照会被调用方在解锁后使用/序列化，而任务字段在锁内被下载 goroutine 改写。
func snapshotTask(t *CloudTask) *CloudTask { return deepCopyTask(t) }

// transferTargetExists 判断 completed 任务的转存目标是否仍存在（幂等短路的前置条件）。
func (m *CloudDownloadManager) transferTargetExists(t *CloudTask) bool {
	if t == nil || t.Transfer == nil {
		return false
	}
	tfs, _ := m.transferFS(t.Transfer.Volume)
	if tfs == nil {
		return false
	}
	_, err := tfs.Stat(context.Background(), t.Transfer.Path)
	return err == nil
}

// cloneMetaExtra 深拷贝 meta_extra（防组内多子任务共享同一请求 map 的写-写竞态）。
func cloneMetaExtra(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	cp := make(map[string]any, len(src))
	maps.Copy(cp, src)
	return cp
}

// SubmitAndStart 创建任务并立即启动下载。
// 仅当调用方已知 totalSize > 0 且 < syncThreshold 且 syncCtx 非 nil 时才同步执行
// （在调用方 goroutine 内完成，便于小文件请求同步返回）；否则始终异步。
// 注意：服务端 handler 提交时大小未知（传 -1），因此实际请求恒异步；
// 同步路径主要供调用方在已知小文件大小时使用。
func (m *CloudDownloadManager) SubmitAndStart(method, url, filename string, totalSize int64, syncCtx context.Context, owner string, params TaskParams) (*CloudTask, error) {
	task, err := m.CreateTask(method, url, filename, totalSize, owner, params)
	if err != nil {
		return nil, err
	}

	// 启动必须使用 m.tasks 中的真实对象，而非 CreateTask 返回的对象：
	// CreateTask 去重命中时返回 findByURL 的快照副本，对副本启动 goroutine 会
	// 导致 executeDownload 全程只写副本、真实对象永远停在 pending（findByURL
	// 持续命中使同 URL 无法再下载、任务卡死，直到进程重启自愈）。
	// 在写锁内检查 Status 并同步置位 running，闭合"检查→启动"竞态窗口，避免
	// 对同一 URL 并发启动两个 goroutine 写同一 .partial（Critical 修复）。
	m.mu.Lock()
	realTask, ok := m.tasks[task.ID]
	if !ok || realTask.Status != "pending" || m.running[realTask.ID] {
		m.mu.Unlock()
		return task, nil
	}
	m.markRunningLocked(realTask.ID)
	// C1：**在启动 goroutine 之前**把「已被接管」落盘。否则排队中（等并发槽）的任务磁盘仍是
	// 裸 `pending`，重启会被当成「从未启动的孤儿」转 failed（批量任务大面积不继续）。
	realTask.Submitted = true
	m.mu.Unlock()
	_ = m.saveTask(realTask)

	useSync := syncCtx != nil && totalSize > 0 && totalSize < m.config.SyncThreshold

	if useSync {
		m.logger.Info("starting sync cloud download", "task_id", realTask.ID, "url", redactURLForLog(url), "size", totalSize)
		// 同步下载：直接在当前 goroutine 执行，wg.Add(1) 在 go 之前确保不竞态
		m.wg.Add(1)
		m.executeDownload(syncCtx, realTask)
		return task, nil
	}

	m.logger.Info("starting async cloud download", "task_id", realTask.ID, "url", redactURLForLog(url), "size", totalSize)
	// 异步下载：goroutine 执行，wg.Add(1) 在 go 之前确保不竞态
	//nolint:gosec
	m.wg.Add(1)
	go m.executeDownload(context.Background(), realTask) //nolint:gosec
	return task, nil
}

// removeFileOrDefault 返回任务产物删除实现：实例字段 removeFile（测试构造时注入）优先，
// nil → os.Remove 默认。**运行期不可变**——无包级 seam，并发安全（用户裁定 2026-10-07）。
func (m *CloudDownloadManager) removeFileOrDefault() func(string) error {
	if m.removeFile != nil {
		return m.removeFile
	}
	return os.Remove
}

// removeRetries / removeRetryDelay 是任务产物清理的有界重试预算（见 removeWithRetry）。
const (
	removeRetries    = 3
	removeRetryDelay = 10 * time.Millisecond
)

// removeWithRetry 对任务产物清理做有界重试（removeRetries 次、间隔 removeRetryDelay）。
//
// 为什么必须重试：Windows 上 os.Remove/os.RemoveAll 会在句柄刚释放、杀毒/索引器短暂
// 持有、共享句柄尚未关闭时以 ERROR_SHARING_VIOLATION 瞬时失败，而同一路径随后即可删除。
// 不重试就会留下「任务已 failed 而文件仍在盘上」的可观测不一致（CI run 34958930590 的
// `stat err=<nil>` 即此）。写盘句柄在下载器内部已先关闭再 rename（见
// pkg/downloader/http_downloader.go 的 f.Close() 在 finalizeDownload 之前），故此处
// 无需额外的句柄同步。
//
// 预算固定且极小：永久性错误（权限/路径非法）最多多花
// removeRetryDelay*(removeRetries-1)=20ms 后原样返回，由调用方并入任务错误对用户可观测。
// 目标不存在视为成功（已删除/并发清理）。
func removeWithRetry(remove func() error) error {
	var err error
	for attempt := range removeRetries {
		if attempt > 0 {
			time.Sleep(removeRetryDelay)
		}
		if err = remove(); err == nil || os.IsNotExist(err) {
			return nil
		}
	}
	return err
}

// removeDiscardedTaskFiles 删除 force 续传要丢弃的产物（结果文件 + .partial + .partial.etag），
// 返回**确实已从磁盘消失**的常规文件字节数，供调用方按实际移除量回拨配额占用。
//
// 为什么不是「删除前量到的字节」：删除可能失败（Windows 句柄占用/杀软短暂持有，与
// removeWithRetry 文档里的同一类瞬时错误；重试耗尽后仍可能失败）。失败时字节**仍占磁盘**，
// 照样回拨会让账本低于磁盘（fail-open：租户短时可越过 max_storage_bytes），而偏高只由
// ≤30 min 周期扫描收敛（fail-closed，与回收路径的取舍一致）。
//
// 判据取「删除后再看一次」这一**可观测事实**，而不是删除调用的返回值：本次删除成功、或字节
// 已被并发清理删掉，两种情况下这些字节都确已不在磁盘，回拨都是对的；仍在盘上（含状态无法
// 确认，例如权限错误让 Lstat 也失败）则保守不回拨。
//
// remove 以参数注入（生产传 removeTaskFile）：os.Remove 的失败无法在测试里跨平台确定性制造。
func removeDiscardedTaskFiles(destPath string, remove func(string) error) int64 {
	var removed int64
	// .partial/.partial.etag：内置 HTTP 下载器断点续传残留。
	// .hybrid.downloading/.hybrid：PikPak hybrid 分片下载临时文件 + manifest 残留。
	for _, path := range []string{
		destPath,
		destPath + ".partial",
		destPath + ".partial.etag",
		destPath + ".hybrid.downloading",
		destPath + ".hybrid",
	} {
		if n, gone := removeDiscardedFile(path, remove); gone {
			removed += n
		}
	}
	return removed
}

// removeDiscardedFile 删除单个产物路径，返回 (已消失的字节数, 是否可视为已从磁盘消失)。
//
// 只统计常规文件（用 Lstat：符号链接不计其目标大小——链接被删不等于目标字节消失）；目录等
// 非普通文件不贡献字节（无可计量的内容）。路径本就不存在即视为已消失（无可回拨字节，也不算
// 失败）。
func removeDiscardedFile(path string, remove func(string) error) (int64, bool) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, os.IsNotExist(err)
	}
	_ = removeWithRetry(func() error { return remove(path) })
	if _, serr := os.Lstat(path); serr == nil || !os.IsNotExist(serr) {
		return 0, false
	}
	if !fi.Mode().IsRegular() {
		return 0, true
	}
	return fi.Size(), true
}

// cleanupIncompleteError 在清理失败时把「清理未完成」并入任务错误文本（对用户可观测）：
// 任务已发布终态（failed）但文件仍残留时，用户必须能从 task.Error 看出磁盘未被释放。
//
// 只写**错误类别**、不写原始错误：task.Error 会经 GET /api/cloud/tasks/{id} 原样返回给
// 客户端，而 *os.PathError 的 `%v` 含 Op 与服务端绝对路径 ⇒ 信息披露。原始错误（含路径）
// 由调用方记入日志。
func cleanupIncompleteError(reason string, removeErr error) string {
	if removeErr == nil {
		return reason
	}
	return fmt.Sprintf("%s (cleanup incomplete: %s)", reason, cleanupFailureClass(removeErr))
}

// errSharingViolation 是 Windows ERROR_SHARING_VIOLATION：路径仍被句柄/杀软/索引器占用。
const errSharingViolation syscall.Errno = 32

// cleanupFailureClass 把清理失败归类为对用户安全的简短原因（不含路径，见 cleanupIncompleteError）。
// 分类必须覆盖 Windows 共享违规：它与 syscall.EBUSY **不等价**——Windows 上 EBUSY 属
// APPLICATION_ERROR 人造值域（1<<29+），匹配不到任何真实 errno ⇒ 需按数值判定，且仅在
// Windows 上成立（其它平台 32 是别的 errno，不能误判）。
func cleanupFailureClass(err error) string {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.Is(err, syscall.EBUSY), runtime.GOOS == "windows" && errors.Is(err, errSharingViolation):
		return "resource busy"
	default:
		return "unknown error"
	}
}

// errIntegrityFail 是完整性判定「重下」哨兵：语义校验失败但尚未到两次一致（可能为瞬时
// 异常/传输损坏），返回后由 runRetryLoop 继续 retry 循环（shouldRetryDownload 认可）。
var errIntegrityFail = errors.New("integrity: 语义校验失败，重下重试")

// errIntegrityPermanent 是完整性判定「永久」哨兵：两次本地 checksum 一致仍语义异常
// （源文件损坏或类型误判）。按任务处置：默认放行标记 damaged / IntegrityMustPass 阻断。
var errIntegrityPermanent = errors.New("integrity: 两次校验一致仍异常，源损坏或类型误判")

// maxIntegritySames 是「本地 checksum 一致但语义校验仍失败」的收敛阈值：2 次后不再重下
// （Review Focus 3：避免对损坏源无限重下）。
const maxIntegritySames = 2
