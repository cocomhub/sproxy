// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package issues

// issues_executors.go 把领域侧的**修复能力**组装成 `RetryFunc`（待处理事项的自动重试执行器）。
//
// 用户裁定 2026-11-10：「记录失败事件审计重试能力，后续定期重试处理，**最终必须成功**」。
// 机制侧（`pkg/server/issues`）已具备「指数退避 + 有界 + 达上限转人工 + 无执行器转人工」；
// 本文件补齐**执行器**，使"重试"真正有动作可做，闭环为：
//
//	发现问题（启动扫描 / 改名失败上报） → 登记事项 → 定期重试 → 成功解除 / 有界后转人工
//
// 设计约定：
//   - 依赖经 `ExecutorDeps` **显式注入**（不读全局），便于测试与装配顺序解耦；
//   - 领域包能力用**能力接口**（`syncpkg.DirMetaCleaner`）表达，`pkg/server` 不必依赖具体卷
//     实现类型；取卷统一走 `CleanupTargetResolver`（`VolumeView` + **直接断言装饰后的 FS**，
//     与 `ScanTargetsFromSet` 同一收口做法）——不再经 `External(vol)` 的后端 FS 视图直连（R27），
//     也不再 `Innermost` 解包（能力已由 R21 保证在 11 个装饰器上全量转发）。
//   - 执行器**必须幂等**（重试可能重复执行）：领域能力本身已保证（0 个残留也算成功）。

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/cocomhub/sproxy/internal/slogutil"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// CleanupTargetResolver 返回「事项修复目标解析器」：按卷名取**统一卷视图**（`VolumeView`）
// 并**直接返回装饰后的 FS**（不再穿透装饰链，与 `ScanTargetsFromSet` 的收口做法一致）。
//
// 为什么直接断言装饰后的 FS 即可（2026-11-12 收口；根治见
// docs/decorator-capability-forwarding.md）：`syncpkg.DirMetaCleaner` 已下沉 `pkg/sync`
// 且 R21 门禁要求 11 个装饰器全部转发它 ⇒ 装饰链不再吞掉该能力，`Innermost` 解包随之消除
// （能力留在消费包时装饰器无法引用 ⇒ 断言恒 false ⇒ 只能解包；下沉后无需解包）。
// 能力断言仍按「可选能力」口径处置：底层未实现时转发层返回 `ErrUnsupported`，
// 由调用方按"未实现"处理（而不是让断言失败静默跳过）。
//
// 返回 nil ⇒ 卷不可用/不存在（调用方按“暂时失败”重试，达上限转人工）。
func CleanupTargetResolver(l VolumeLister) func(volume string) any {
	return func(volume string) any {
		if l == nil {
			return nil
		}
		fsys, ok := l.VolumeView(volume, registry.ViewUser)
		if !ok || fsys == nil {
			return nil
		}
		return fsys
	}
}

// ExecutorDeps 是执行器所需的最小依赖（显式注入，便于测试与解耦装配顺序）。
type ExecutorDeps struct {
	// Resolve 返回指定卷的「可修复对象」（生产由 `cmd/sproxy` 装配注入，取后端视图并交给领域能力）。
	// 返回 nil 表示该卷不可用/不存在 ⇒ 按"暂时失败"处理（退避重试，达上限转人工）。
	Resolve func(volume string) any
	// RepairChunkMissing 执行一次「缺失数据分块」修复（`KindBlobChunkMissing`）：
	// 参数为卷名与**索引键 rel**（`<owner>/user/...`）。实现应按能力挑源（当前：erasure parity）。
	// 返回 nil ⇒ 修复成功（事项 resolve）；返回错误 ⇒ 退避重试，达上限转人工。
	//
	// 为什么放装配层：修复源选择需要「卷后端能力 + 备份目录配置 + 解析器」等装配态，
	// 领域包不持有这些（R6）。
	RepairChunkMissing func(ctx context.Context, volume, rel string) error
	// Log 可选（nil ⇒ 不记日志）。
	Log *slog.Logger
	// ReconcileBlobMD5 执行一次「内容一致但 md5 未权威」的重试：**连续上传 2 次**（第 2 次几近必为
	// 秒传命中 ⇒ 触发 md5 刷新）并**重新逐块对账**。
	//
	// 参数：volume=卷名，rel=卷内相对路径。**保留的本地副本由实现方按 (volume, rel) 自行反查**
	// （见 `cmd/sproxy/blob_reconcile_wiring.go`：从该卷 pending 集合里按 rel 找），
	// 这样登记的 `Item.Path` 可以是**稳定的 rel** ⇒ 同文件重复上报会合并为同一条事项
	// （若把随机副本路径放进 Path，每次上报都会生成新事项、堆积重复条目）。
	//
	// 返回 nil ⇒ 已收敛（`RunDue` 会 markResolved）；返回错误 ⇒ 退避重试，达上限转人工。
	// 未注入（nil）⇒ 该类型不注册（转人工）。
	ReconcileBlobMD5 func(ctx context.Context, volume, rel string) error
	// PreviewStrayMetaReclaim 可选：对卷跑一次 `ReclaimStrayMetas(dryRun=true)` 预检，返回人类可读
	// 摘要（候选数 + 可回收字节 + 执行命令）。用来让「索引外 meta」事项本身就能给出下一步动作。
	//
	// 只做 dry-run：真删是**不可逆的数据动作**，必须由运维显式执行命令（本仓安全纪律）。
	PreviewStrayMetaReclaim func(ctx context.Context, volume string) (string, error)
	// DeleteBlob 执行一次「删除残留 blob」重试（`KindBlobCleanupFailed`）：
	// 参数 volume=卷名、path=**卷内 blob 路径**（`container/name`）。返回 nil ⇒ 已删除/本就
	// 不存在（`RunDue` 会 markResolved）；返回错误 ⇒ 退避重试，达上限转人工。
	// 未注入（nil）⇒ 该类型不注册（转人工）。
	DeleteBlob func(ctx context.Context, volume, path string) error
	// ReverifyPendingBlob 执行一次「写入时远端不可见」的重新校验（`KindBlobPendingVerify`）：
	// 参数 volume=卷名、rel=卷内相对路径。返回 nil ⇒ 已确认可见（`RunDue` 会 markResolved）；
	// 返回错误 ⇒ 退避重试，达上限**转人工**（真丢块绝不静默）。
	// 未注入（nil）⇒ 该类型不注册（转人工）。
	ReverifyPendingBlob func(ctx context.Context, volume, rel string) error
	// RetryCloudDownload 执行一次「云端下载失败」重试（`KindCloudDownloadFailed`）：
	// 参数 volume=转存目标卷、rel=转存目标路径。返回 nil ⇒ 已提交重试（事项 resolve，
	// 后续结果由新的失败上报重新登记）；返回错误 ⇒ 退避重试，达上限转人工。
	// 未注入（nil）⇒ 该类型不注册（转人工）。
	RetryCloudDownload func(ctx context.Context, volume, rel string) error
}

func (d ExecutorDeps) log() *slog.Logger {
	return slogutil.Default(d.Log)
}

// NewIssuesExecutors 组装「事项类型 → 重试执行器」映射，交给 `Center.RunIssuesOnce` 使用。
//
// 当前覆盖：
//   - `kind=dir_meta_cleanup_failed`：调用卷的 `CleanupStaleDirMeta(container)`。
//     事项的 `Path` 存的就是**容器路径**（上报时即按执行器需要的入参存放；逻辑路径在 `Detail` 里）。
//
// 未覆盖的类型**不注册**（`RunDue` 会把它们转 `needs_human` 并写明原因）——
// 这比"注册一个什么都不做的执行器"诚实：后者会让人误以为在自动重试。
func NewIssuesExecutors(d ExecutorDeps) map[Kind]RetryFunc {
	return map[Kind]RetryFunc{
		KindDirMetaCleanupFailed: func(ctx context.Context, it Item) error {
			return runDirMetaCleanup(ctx, d, it)
		},
		KindBlobMD5Unconverged: func(ctx context.Context, it Item) error {
			return runBlobMD5Reconcile(ctx, d, it)
		},
		KindBlobPendingVerify: func(ctx context.Context, it Item) error {
			return runPendingVerify(ctx, d, it)
		},
		KindBlobCleanupFailed: func(ctx context.Context, it Item) error {
			return runBlobCleanup(ctx, d, it)
		},
		KindCloudDownloadFailed: func(ctx context.Context, it Item) error {
			return runCloudDownloadRetry(ctx, d, it)
		},
		KindBlobChunkMissing: func(ctx context.Context, it Item) error {
			return runBlobChunkMissingRepair(ctx, d, it)
		},
		// 「无主缺失」：缺的块无法归因到文件（容器不在索引）⇒ 先重建索引，不是自动重试能解决的。
		KindBlobMissingUnattributed: func(context.Context, Item) error {
			return fmt.Errorf("%w: 缺块无法归因到文件（容器不在索引）⇒ 先 volume refresh 重建索引后重跑审计", ErrNotApplicable)
		},
		// 「索引外 meta」：清理是不可逆的数据动作 ⇒ 执行器只做 **dry-run 预检**并把候选与命令写进
		// 事项原因（运维照抄一条命令即可），不自动删。
		KindBlobStrayMeta: func(ctx context.Context, it Item) error {
			return runStrayMetaPreview(ctx, d, it)
		},
		// 「parity 校验段缺失」：数据仍可读，只是失去 1 块容错。重建需整文件重写
		// （parity 是整文件 XOR，无法只补一段而不读全部块）⇒ 显式判「不适用」，转人工而非空转。
		KindBlobParityMissing: func(context.Context, Item) error {
			return fmt.Errorf("%w: parity 段缺失需整文件重写重建（数据仍可读）；不必自动重试", ErrNotApplicable)
		},
	}
}

// runStrayMetaPreview 对「索引外 meta」事项做只读预检，给出候选与执行命令。
//
// 为什么只预检：删 meta 不可逆（误删会让活文件变不可读），必须显式人工执行；但「只说不适用」
// 又会让事项毫无信息量（真机 2026-12-08 就是这样：needs_human 却不告诉运维该跑什么）。
func runStrayMetaPreview(ctx context.Context, d ExecutorDeps, it Item) error {
	if d.PreviewStrayMetaReclaim == nil {
		return fmt.Errorf("%w: 未注入索引外 meta 预检器（请用 sclient volume reclaim-stray 人工执行）", ErrNotApplicable)
	}
	if it.Volume == "" {
		return fmt.Errorf("%w: 事项缺少卷名，无法预检", ErrNotApplicable)
	}
	summary, err := d.PreviewStrayMetaReclaim(ctx, it.Volume)
	if err != nil {
		return fmt.Errorf("索引外 meta 预检失败: %w", err)
	}
	if summary == "" {
		return fmt.Errorf("%w: 预检未发现可回收的索引外 meta（可能索引已更新，重跑审计可闭环）", ErrNotApplicable)
	}
	return fmt.Errorf("%w: %s", ErrNotApplicable, summary)
}

// runBlobChunkMissingRepair 执行一次「缺失数据分块」修复（`KindBlobChunkMissing`）。
//
// 契约：`Volume`/`Path` 缺一 ⇒ 错误（转人工）；未注入能力 ⇒ 错误（不静默成功）。
// 返回 nil ⇒ 已修复（事项 resolve）。
func runBlobChunkMissingRepair(ctx context.Context, d ExecutorDeps, it Item) error {
	if it.Volume == "" {
		return fmt.Errorf("事项缺少卷名，无法定位卷（需人工处理）")
	}
	if it.Path == "" {
		return fmt.Errorf("事项缺少卷内路径 rel，无法定位修复目标（需人工处理）")
	}
	if d.RepairChunkMissing == nil {
		// 未注入能力同样属「本部署不适用自动修复」⇒ 直接转人工（不重试）。
		return fmt.Errorf("%w: 未注入缺失分块修复执行器（RepairChunkMissing 为空）", ErrNotApplicable)
	}
	return d.RepairChunkMissing(ctx, it.Volume, it.Path)
}

// runBlobMD5Reconcile 执行一次「blob md5 未收敛」重试（连续上传 2 次 + 重新对账）。
//
// 登记约定（见 `KindBlobMD5Unconverged`）：`Volume`=卷名、**`Path`=卷内 rel**（稳定，
// 保证同文件重复上报合并为一条事项）。缺一即**返回错误转人工**（不静默成功，避免“看起来在重试”）。
//
// 保留的本地副本**不由事项携带**（Path 取稳定的 rel）；实现方按 (volume, rel) 自行反查
// ——见 `cmd/sproxy/blob_reconcile_wiring.go`。
func runBlobMD5Reconcile(ctx context.Context, d ExecutorDeps, it Item) error {
	if it.Volume == "" {
		return fmt.Errorf("事项缺少卷名，无法定位卷（需人工处理）")
	}
	if it.Path == "" {
		return fmt.Errorf("事项缺少卷内路径 rel，无法定位重传目标（需人工处理）")
	}
	if d.ReconcileBlobMD5 == nil {
		return fmt.Errorf("未注入 blob md5 重试执行器（ReconcileBlobMD5 为空），无法执行")
	}
	return d.ReconcileBlobMD5(ctx, it.Volume, it.Path)
}

// runPendingVerify 执行一次「写入时远端不可见」的重新校验（`KindBlobPendingVerify`）。
//
// 契约：`Volume`/`Path` 缺一即返回错误（转人工，不静默成功）；未注入能力同样返回错误。
// 返回 nil ⇒ 已确认（事项 resolve）；返回错误 ⇒ 退避重试，达上限转人工。
func runPendingVerify(ctx context.Context, d ExecutorDeps, it Item) error {
	if it.Volume == "" {
		return fmt.Errorf("事项缺少卷名，无法定位卷（需人工处理）")
	}
	if it.Path == "" {
		return fmt.Errorf("事项缺少卷内路径 rel，无法定位重校验目标（需人工处理）")
	}
	if d.ReverifyPendingBlob == nil {
		return fmt.Errorf("未注入待复核重校验执行器（ReverifyPendingBlob 为空），无法执行")
	}
	return d.ReverifyPendingBlob(ctx, it.Volume, it.Path)
}

// runDirMetaCleanup 执行一次「清理非权威目录 meta」重试。
func runDirMetaCleanup(ctx context.Context, d ExecutorDeps, it Item) error {
	if it.Volume == "" {
		return fmt.Errorf("事项缺少卷名，无法定位修复目标（需人工处理）")
	}
	if it.Path == "" {
		return fmt.Errorf("事项缺少容器路径，无法定位修复目标（需人工处理）")
	}
	if d.Resolve == nil {
		return fmt.Errorf("未注入卷解析器（Resolve 为空），无法执行修复")
	}
	target := d.Resolve(it.Volume)
	if target == nil {
		return fmt.Errorf("卷 %q 当前不可用（可能未装配/已移除）", it.Volume)
	}
	cleaner, ok := syncpkg.AssertDirMetaCleaner(target)
	if !ok {
		return fmt.Errorf("卷 %q 不支持目录 meta 清理（该类型无此能力），需人工介入", it.Volume)
	}
	removed, err := cleaner.CleanupStaleDirMeta(ctx, it.Path)
	if err != nil {
		// 转发层对「底层无此能力」返回 ErrUnsupported（装饰链无条件实现该接口，故断言不再
		// 能区分）；此时必须给出可读原因（运维按「详细原因」接入人工），而不是裸 ErrUnsupported。
		if errors.Is(err, syncpkg.ErrUnsupported) {
			return fmt.Errorf("卷 %q 的底层存储不支持目录 meta 清理（装饰链未转发/该卷类型无此能力），需人工介入", it.Volume)
		}
		return err
	}
	// 幂等成功：removed 可能为 0（前一次已清干净，或本就无残留）——两者都算"已解决"。
	d.log().Info("待处理事项重试成功：已清理非权威目录 meta",
		"volume", it.Volume, "container", it.Path, "removed", removed, "kind", string(it.Kind))
	return nil
}

// BlobCleanupDeleter 构造「删除残留 blob」的能力（`KindBlobCleanupFailed` 执行器用）。
//
// **必须解包到最内层物理 FS**：secretdata 上报的 `Path` 是**容器内 blob 路径**
// （`container/name`，物理密文），而非用户逻辑 rel ⇒ 走 `ViewUser`（逻辑删除）会找不到该路径。
// `syncpkg.Innermost` 沿装饰链取原生 FS，正是"物理对象"的正确视图（与补传的
// `cacheRecoverStat` 同一口径）。
func BlobCleanupDeleter(l VolumeLister) func(ctx context.Context, volume, path string) error {
	return func(ctx context.Context, volume, path string) error {
		fsys, ok := l.VolumeView(volume, registry.ViewUser)
		if !ok || fsys == nil {
			return fmt.Errorf("卷 %q 当前不可用（可能未装配/已移除）", volume)
		}
		return syncpkg.Innermost(fsys).Delete(ctx, path)
	}
}

// runBlobCleanup 执行一次「删除残留 blob」重试（`KindBlobCleanupFailed`）。
//
// 登记约定：`Volume`=卷名、`Path`=**卷内 blob 路径**（`container/name`，由 secretdata 的
// `deleteBlobOrReport` 写入）。缺一即返回错误转人工（不静默成功，避免"看起来在重试"）。
//
// 幂等：对象已不存在也算成功（`RunDue` markResolved）——这正是"孤儿已被别人清掉"的正常收敛。
func runBlobCleanup(ctx context.Context, d ExecutorDeps, it Item) error {
	if it.Volume == "" || it.Path == "" {
		return fmt.Errorf("事项缺少卷名或 blob 路径，无法定位清理目标（需人工处理）")
	}
	if d.DeleteBlob == nil {
		return fmt.Errorf("未注入 blob 删除能力（DeleteBlob 为空），无法执行清理")
	}
	if err := d.DeleteBlob(ctx, it.Volume, it.Path); err != nil {
		// 幂等：对象已不存在（已被其他清理路径删掉）同样算收敛，不得继续退避重试到转人工。
		// 物理 FS 的 Delete（如 LocalFS.Delete）对缺失对象返回 fs.ErrNotExist，
		// 因此必须在执行器这一层把「不存在」归一为成功。
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		d.log().Info("待处理事项重试成功：残留 blob 已不存在（视为已清理）",
			"volume", it.Volume, "blob", it.Path, "kind", string(it.Kind))
		return nil
	}
	d.log().Info("待处理事项重试成功：已删除残留 blob",
		"volume", it.Volume, "blob", it.Path, "kind", string(it.Kind))
	return nil
}

// runCloudDownloadRetry 执行一次「云端下载失败」重试。
//
// 契约：`Volume`/`Path` 缺一 ⇒ 返回错误转人工（无法唯一定位目标）；
// 未注入能力 ⇒ 返回错误（不静默成功）。
func runCloudDownloadRetry(ctx context.Context, d ExecutorDeps, it Item) error {
	if it.Volume == "" || it.Path == "" {
		return fmt.Errorf("事项缺少转存目标（卷或路径），无法自动重试（需人工处理）")
	}
	if d.RetryCloudDownload == nil {
		return fmt.Errorf("未注入云端下载重试执行器（RetryCloudDownload 为空），无法执行")
	}
	return d.RetryCloudDownload(ctx, it.Volume, it.Path)
}
