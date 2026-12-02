// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// blob_reconcile_wiring.go —— ⑤⑥ 装配接线：把 baidupcs 的「blob md5 未收敛」待复查项
// 接到既有 `pkg/server/issues` 闭环（登记 → 5min 退避重试 → 收敛解除 / 有界转人工），
// 并提供**启动兜底扫描**（把副本保留但登记丢失的孤儿重新纳入处理）。
//
// 分工（与设计文档 §3.3/§7.8 一致）：
//   - `baidupcs.Storage`：判定「内容已确认在云端但 md5 未权威」⇒ 保留副本 + 通过 `ReconcileReporter` 上报；
//     并提供 `RetryBlobMD5Reconcile`（重传 2 次 + 复查 + 终态清理）与 `PendingReconcile`（扫描）；
//   - 本文件：把上报落到 issues（`KindBlobMD5Unconverged`），把 issues 执行器路由回对应卷的 Storage。
//
// **仅 baidu 后端启用**：本接线只由 baidupcs 后端构造时注册/注入 ⇒ 其它后端天然不受影响。
import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"

	"github.com/cocomhub/sproxy/pkg/server/issues"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/ext/baidupcs"
)

// issueReporter 是事项中心的**窄接口**（只取登记能力，便于测试替身与解耦）。
type issueReporter interface {
	ReportStorageIssue(volume, kind, path, detail string, retryable bool)
}

// setupBaidupcsReconcileWiring 由装配根调用（**必须在卷后端类型注册/卷装配之前**）：
// 把「内容已确认在云端但 md5 未权威」的待复查项登记到事项中心，并把重试路由回对应卷。
// ic 为 nil ⇒ 仍建立接线器（保留副本可被启动扫描发现），但不登记事项。
func setupBaidupcsReconcileWiring(ic issueReporter) *blobReconcileWiring {
	reconcileWiring = newBlobReconcileWiring(func(volume, rel, localCopy string) {
		if ic == nil {
			return
		}
		ic.ReportStorageIssue(volume, string(issues.KindBlobMD5Unconverged), rel,
			fmt.Sprintf("内容已确认在云端（block_list 逐块对账通过）但远端 md5 未权威（百度分片上传语义）。"+
				"已保留本地副本（%s），将连续上传 2 次并复查；达重试上限转人工。", localCopy), true)
	})
	return reconcileWiring
}

// pendingReconcileQuotaOwner 是「待复查副本」专用配额作用域的**保留 owner 名**。
//
// 为什么用保留名（方案 A，用户裁定 2026-11-13）：staging tracker 是**按 owner** 构造的，
// 而待复查副本是**系统级**（跨请求、跨重启）占用，不应记到某个用户账上；用保留名得到
// **独立 Scope**（`staging/<该名>`）⇒ 与"用户上传在途"分账，口径清晰且不动跨层契约。
const pendingReconcileQuotaOwner = "pending-reconcile"

// blobReconcileWiring 是装配期的「blob md5 待复查」接线器（按卷名路由）。
//
// 为什么按卷名存（而不是拿卷的 FS 下探）：重传动作是 baidupcs 后端特化的（需要
// `RetryBlobMD5Reconcile` 这一非通用能力），而后端构造点（`newBaidupcsBackendWithFactory`）
// 是唯一同时持有 `*baidupcs.Storage` 与卷名的地方 ⇒ 在此登记最直接、无需给通用 FS 加特化能力
// （也避免装饰器链漏转发该能力）。
type blobReconcileWiring struct {
	mu   sync.Mutex
	caps map[string]baidupcs.ReconcileCapable
	// setters 收集「可注入配额」的卷能力（装配后统一注入专用作用域）。
	setters []baidupcs.StagingQuotaSettable
	// log 可选日志器（存量扫描的失败/统计需要可见）。
	log *slog.Logger
	// report 把待复查项登记到事项中心（装配根注入；nil ⇒ 只保留副本不登记，由后端侧告警）。
	// 参数：(卷名, 卷内 rel, 本地副本路径)。**事项以 rel 作为 Path**（稳定 ID、重复上报合并），
	// 副本路径仅用于人类可读的 Detail/排查。
	report func(volume, rel, localCopy string)
}

// newBlobReconcileWiring 构造接线器；report 可为 nil（降级：不登记，只在后端侧告警）。
func newBlobReconcileWiring(report func(volume, rel, localCopy string)) *blobReconcileWiring {
	return &blobReconcileWiring{caps: map[string]baidupcs.ReconcileCapable{}, report: report}
}

// reporterFor 返回该卷的上报口（在 `StorageConfig.Reconcile` 注入）。
// 上报路径固定为本接线器 ⇒ 保证"上报"与"重试路由"同一份卷名口径。
func (w *blobReconcileWiring) reporterFor(volume string) baidupcs.ReconcileReporter {
	if w == nil {
		return nil
	}
	return wiringReporter{w: w, volume: volume}
}

// register 登记某卷的待复查能力（后端构造点调用；对象不支持则忽略）。
func (w *blobReconcileWiring) register(volume string, v any) {
	if w == nil || v == nil {
		return
	}
	cap, ok := baidupcs.AssertReconcileCapable(v)
	if !ok {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.caps[volume] = cap
	if sq, ok := baidupcs.AssertStagingQuotaSettable(v); ok {
		w.setters = append(w.setters, sq)
	}
}

// setStagingQuota 把「待复查副本」专用配额作用域注入**所有已注册卷**（装配后调用一次）。
// t 为 nil ⇒ 跳过（不记账，仅保留副本；与未注入行为一致）。
func (w *blobReconcileWiring) setStagingQuota(t syncpkg.StagingQuotaTracker) {
	if w == nil || t == nil {
		return
	}
	w.mu.Lock()
	setters := append([]baidupcs.StagingQuotaSettable(nil), w.setters...)
	w.mu.Unlock()
	for _, sq := range setters {
		sq.SetStagingQuota(t)
	}
}

// retry 执行一次重试（issues 执行器入口）。
//
// 副本**按 (volume, rel) 反查**（而不是让事项携带随机副本路径）：
// 这样 `Item.Path` 可以是稳定的 rel ⇒ 同一文件重复上报合并为同一条事项，不会堆积重复条目。
// 找不到副本 ⇒ 返回错误（无源可传，交人工），绝不静默成功。
func (w *blobReconcileWiring) retry(ctx context.Context, volume, rel string) error {
	if w == nil {
		return fmt.Errorf("blob md5 重试接线未装配（需人工处理）")
	}
	w.mu.Lock()
	cap, ok := w.caps[volume]
	w.mu.Unlock()
	if !ok {
		return fmt.Errorf("卷 %q 无 blob md5 重试能力（未装配/非 baidupcs 后端），需人工处理", volume)
	}
	localCopy := ""
	for _, it := range cap.PendingReconcile() {
		if it.Key == rel {
			localCopy = it.LocalCopy
			break
		}
	}
	if localCopy != "" {
		return cap.RetryBlobMD5Reconcile(ctx, rel, localCopy)
	}
	// ★ 无保留副本 ⇒ **存量对象**（线上早已写入，上传时没有保留本地副本）。
	// 走 `RepairOne`：自带「读回密文 → 同名覆盖 → 复验」，无需副本
	// （2026-12-02：这是把存量 blob 纳入 issues 自动收敛的**唯一**路径）。
	//
	// 注意：RepairOne 内部会先读回整个对象（大对象耗时可达分钟级），
	// 但它是**后台执行器**（issues-retry 每 5min），有界且不阻塞请求路径。
	if ro, ok := cap.(interface {
		RepairOne(context.Context, string) error
	}); ok {
		return ro.RepairOne(ctx, rel)
	}
	return fmt.Errorf("卷 %q 中 rel=%q 的保留副本不存在且卷不支持读回修复，需人工处理", volume, rel)
}

// scanAndReport 是**启动兜底扫描**：把各卷 `PendingReconcile()` 里的副本重新登记为事项
// （不依赖 issues 持久化是否成功——进程被强杀/持久化失败时仍能收敛）。
// 返回重新登记的条数。`rel` 为空的条目（pending.json 损坏/缺失）**跳过并计数**，由人工介入。
func (w *blobReconcileWiring) scanAndReport() (reported, skipped int) {
	if w == nil {
		return 0, 0
	}
	w.mu.Lock()
	caps := make(map[string]baidupcs.ReconcileCapable, len(w.caps))
	maps.Copy(caps, w.caps)
	w.mu.Unlock()

	for volume, cap := range caps {
		for _, it := range cap.PendingReconcile() {
			if it.Key == "" || it.LocalCopy == "" {
				skipped++ // 无法定位 ⇒ 不猜（交人工），绝不静默删
				continue
			}
			if w.report != nil {
				w.report(volume, it.Key, it.LocalCopy)
			}
			reported++
		}
	}
	return reported, skipped
}

// scanUnreliableAndReport 扫描各卷**存量**「远端 md5 不可靠」对象并登记为事项
// （2026-12-02；用户要求「用 sproxy 自动修复」）。
//
// 为什么不复用 `scanAndReport`：后者只遍历 `PendingReconcile()`（**上传时保留的本地副本**），
// 而存量对象没有副本 ⇒ 必须走「扫描 → 登记 → 执行器调 RepairOne（自带读回）」。
//
// prefix 为空 ⇒ 跳过该卷（**不做全卷猜测**：卷根路径必须由装配层显式给出）。
func (w *blobReconcileWiring) scanUnreliableAndReport(ctx context.Context, prefixByVolume map[string]string) (reported int) {
	if w == nil {
		return 0
	}
	for volume, cap := range w.capsSnapshot() {
		reported += w.scanOneVolume(ctx, volume, cap, prefixByVolume[volume])
	}
	return reported
}

// scanUnreliablePlans 按**执行计划**扫描（2026-12-02 新增）：每条计划指定执行卷、前缀
// 与配置来源卷（`Via`；配在包装卷如 secretdata 上时 ≠ 执行卷，仅用于日志定位）。
//
// 与 `scanUnreliableAndReport` 的差别：后者按「已注册能力卷 × map 前缀」遍历，无法表达
// 「配置来源卷 ≠ 执行卷」（包装卷翻译后的形态）。
func (w *blobReconcileWiring) scanUnreliablePlans(ctx context.Context, plans []reconcileScanPlan) (reported int) {
	if w == nil {
		return 0
	}
	caps := w.capsSnapshot()
	for _, p := range plans {
		cap, ok := caps[p.Volume]
		if !ok {
			if w.log != nil {
				w.log.Warn("存量 md5 扫描跳过：该卷未注册修复能力（可能不是底层存储卷）",
					"volume", p.Volume, "via", p.Via, "prefix", p.Prefix)
			}
			continue
		}
		if p.Via != p.Volume && w.log != nil {
			w.log.Info("存量 md5 扫描：由包装卷配置驱动",
				"volume", p.Volume, "via", p.Via, "prefix", p.Prefix)
		}
		reported += w.scanOneVolume(ctx, p.Volume, cap, p.Prefix)
	}
	return reported
}

// capsSnapshot 复制当前已注册的卷能力（避免持锁遍历）。
func (w *blobReconcileWiring) capsSnapshot() map[string]baidupcs.ReconcileCapable {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]baidupcs.ReconcileCapable, len(w.caps))
	maps.Copy(out, w.caps)
	return out
}

// scanOneVolume 扫描单个卷的存量 bad，并把每个 key 登记为事项。
func (w *blobReconcileWiring) scanOneVolume(ctx context.Context, volume string,
	cap baidupcs.ReconcileCapable, rawPrefix string) int {
	prefix := strings.TrimSpace(rawPrefix)
	if prefix == "" {
		return 0 // 未配置扫描前缀 ⇒ 跳过（不猜卷根）
	}
	sc, ok := cap.(interface {
		ScanUnreliableMD5(context.Context, string) ([]string, error)
	})
	if !ok {
		return 0
	}
	keys, err := sc.ScanUnreliableMD5(ctx, prefix)
	if err != nil {
		if w.log != nil {
			w.log.Warn("存量 md5 不可靠扫描失败（跳过该卷）", "volume", volume, "prefix", prefix, "error", err)
		}
		return 0
	}
	for _, k := range keys {
		if w.report != nil {
			w.report(volume, k, "")
		}
	}
	if w.log != nil && len(keys) > 0 {
		w.log.Info("存量 md5 不可靠已登记为待复查事项", "volume", volume, "count", len(keys))
	}
	return len(keys)
}

// wiringReporter 是 `baidupcs.ReconcileReporter` 的装配实现（绑定卷名）。
type wiringReporter struct {
	w      *blobReconcileWiring
	volume string
}

// ReportBlobMD5Pending 把待复查项登记到事项中心（report 为 nil ⇒ 不登记，后端侧已告警）。
func (r wiringReporter) ReportBlobMD5Pending(rel, localCopy string) {
	if r.w == nil || r.w.report == nil {
		return
	}
	r.w.report(r.volume, rel, localCopy)
}
