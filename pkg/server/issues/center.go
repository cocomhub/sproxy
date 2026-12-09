// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package issues

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"
)

// Center 是**待处理事项**在装配层的中枢：持有唯一的 `Manager`，并把它的能力
// 适配成各领域包需要的最小接口（如 `secretdata.IssueReporter`）。
//
// 为什么要这一层（用户裁定 2026-11-10）：
//   - 领域包（`pkg/volume/...`）**不得**反向依赖 `pkg/server`，因此它们只声明**最小接口**
//     （`IssueReporter`）；本层负责把 `Manager` 适配进去；
//   - 装配根只创建**一个** Center（唯一 Manager 实例）⇒ 所有组件上报汇聚到同一份
//     持久化账本，Web/API 才能看到**全量**未成功事项。
//
// 设计约束：路径经参数注入（测试用 t.TempDir），不读全局状态。
type Center struct {
	manager *Manager
}

// 内建默认（配置未给时使用）。
const (
	defaultTickBudget  = 20
	defaultItemTimeout = 3 * time.Minute
	defaultMaxAttempts = 5
)

// Tuning 是可调的执行节奏（配置驱动；零值 ⇒ 用内建默认，保证既有部署零回归）。
type Tuning struct {
	// TickBudget 是单轮最多执行多少条（0 ⇒ 默认 20）。
	TickBudget int
	// ItemTimeout 是单条执行超时（0 ⇒ 默认 3m）：一条卡住不得吃掉整轮。
	ItemTimeout time.Duration
	// MaxAttempts 是单条重试上限（0 ⇒ 默认 5），达上限转人工。
	MaxAttempts int
}

// NewIssueCenter 在 `storePath` 建立事项账本（空路径 ⇒ 退化为内存存储，仅用于测试/禁用持久化）。
func NewIssueCenter(storePath string) *Center {
	return NewIssueCenterWith(storePath, Tuning{})
}

// NewIssueCenterWith 同 NewIssueCenter，但可配置执行节奏（运维调参用）。
func NewIssueCenterWith(storePath string, t Tuning) *Center {
	var st Store
	if storePath == "" {
		st = NewMemStore()
	} else {
		st = NewFileStore(storePath)
	}
	budget, itemTimeout, maxAttempts := t.TickBudget, t.ItemTimeout, t.MaxAttempts
	if budget <= 0 {
		budget = defaultTickBudget
	}
	if itemTimeout <= 0 {
		itemTimeout = defaultItemTimeout
	}
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxAttempts
	}
	return &Center{manager: New(Options{
		Store: st,
		// 定期重试的退避：首次 5 分钟，指数增长，上限 1 小时（与"最终必须成功"配套：
		// 有界重试 + 达上限转人工，绝不无限重试也绝不静默放弃）。
		RetryBackoff: 5 * time.Minute,
		MaxAttempts:  maxAttempts,
		MaxBackoff:   time.Hour,
		// 单 tick 最多执行 20 条：`RunDue` 串行，而 `blob_pending_verify` 单条最多等 90s
		// 远端可见 ⇒ 不设预算时一个 tick 可跑数小时，**其他 kind 被饿死**（2026-12-02 实测：
		// 5 条 blob_md5_unconverged 的 attempts 恒 0、last_seen 停在 1 小时前）。
		// 配合 `dueInterleaved` 的按 kind 轮转，保证跨 kind 公平推进。
		TickBudget:  budget,
		ItemTimeout: itemTimeout,
	})}
}

// Manager 暴露底层 Manager（供 API/Web UI 与调度器使用）。
// ResolveIssue 按事项 ID 闭环（委托 Manager；未装配/无该事项 ⇒ false）。
//
// 为什么在 Center 上提供：卷级聚合事项的闭环方（metaaudit）只持有 *Center，
// 不该为了调一次 Resolve 去解包内部 Manager（那会把「谁能闭环」的知识扩散到消费方）。
func (c *Center) ResolveIssue(id, note string) bool {
	if c == nil || c.manager == nil {
		return false
	}
	return c.manager.Resolve(id, note)
}

func (c *Center) Manager() *Manager {
	if c == nil {
		return nil
	}
	return c.manager
}

// ReportStorageIssue 实现领域包的最小上报接口（如 `secretdata.IssueReporter`）。
//
// 约定：`kind` 是领域包定义的稳定类型码，必须与 `Kind` 取值对齐（见 Kind* 常量）；
// `detail` 必须写明「发生了什么 + 为何不能自动决策 + 人工需要做什么」。
func (c *Center) ReportStorageIssue(volume, kind, path, detail string, retryable bool) {
	if c == nil || c.manager == nil {
		return
	}
	it := c.manager.Report(Item{
		Kind:      Kind(kind),
		Volume:    volume,
		Path:      path,
		Detail:    detail,
		Source:    "storage",
		Retryable: retryable,
	})
	// **落盘失败必须可见**（2026-12-01 用户要求「绝对不丢失」）：
	// `Manager.persistLocked` 只把 Save 错误记到 loadErr（不传播）⇒ 旧实现里「事项已登记」
	// 可能只是内存里的假象，进程崩溃即永久丢失。这里显式检查并 **Error 级**告警，
	// 让运维能立刻发现（并依赖 pending 副本的启动兜底扫描重建事项）。
	if perr := c.manager.LoadError(); perr != nil {
		c.logger().Error("事项落盘失败（重启后可能丢失，需检查磁盘/权限）",
			"volume", volume, "kind", kind, "path", path, "issue_id", it.ID, "error", perr)
	}
}

// logger 返回事项中枢的日志器（本结构未持日志器 ⇒ 统一用 slog.Default，
// 与装配层其它组件同源，保证"落盘失败"这类告警不会因缺少依赖而丢失）。
func (c *Center) logger() *slog.Logger {
	return slog.Default()
}

// DefaultIssuesStorePath 返回事项账本的默认落盘路径（与其它 state 同级，便于运维查看/备份）。
//
// 放在 `meta/state/` 下与既有状态文件（索引快照、凭证快照等）同目录：运维只需看一个地方。
func DefaultIssuesStorePath(storageRoot string) string {
	if storageRoot == "" {
		return ""
	}
	return filepath.Join(storageRoot, "meta", "state", "issues.json")
}

// RunIssuesOnce 执行一轮到期重试（供调度器周期调用）。
//
// executors：Kind → 执行器；**未注册执行器的 Kind 不会被静默跳过**，而是转 `needs_human`
// （由 Manager 实现，避免"以为是自动重试、其实永远没跑"）。
func (c *Center) RunIssuesOnce(ctx context.Context, now time.Time, executors map[Kind]RetryFunc) RetryResult {
	if c == nil || c.manager == nil {
		return RetryResult{}
	}
	return c.manager.RunDue(ctx, now, executors)
}
