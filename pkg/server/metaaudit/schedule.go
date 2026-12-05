// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metaaudit

// meta_audit_schedule.go：**周期元数据审计**（2026-12-04）。
//
// 为什么需要：`blob_chunk_missing`（数据分块在远端丢失）此前只能靠**手动** `meta-audit`
// 发现——某卷 28 个文件各缺 1 个分块，直到有人主动审计才暴露（读取时才 500）。
// 本任务把「审计 → 事项」变成**周期自动**运行，让新出现的缺失当天可见、可跟踪。
//
// 代价与默认值：全卷审计要遍历所有容器 meta（外部网盘上有分钟级成本）⇒ **默认关闭**
// （`meta_audit.interval` 缺省 0 = 不注册任务）；启用后按配置周期串行跑，失败只告警不阻断。

import (
	"context"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/scheduler"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// metaAuditLister 是审计任务的最小卷访问面（便于测试注入，不依赖装配层具体类型）。
type metaAuditLister interface {
	// Names 返回要审计的卷名（实现方应跳过默认卷等非用户内容卷）。
	Names() []string
	// UserFS 返回该卷的**用户视图** FS（不可用 ⇒ false）。
	UserFS(name string) (syncpkg.FS, bool)
}

// metaAuditSummary 是一次全卷审计的汇总（日志/测试断言用）。
type metaAuditSummary struct {
	Volumes    int // 实际审计的卷数
	Missing    int // 缺失分块总数
	Unreadable int // 不可解密的 file meta 总数
	Skipped    int // 不支持审计（无 MetaAuditor）而跳过的卷数
}

// auditVolumesOnce 对 lister 暴露的全部卷跑一次审计，并对**分块缺失**登记事项。
//
// 语义（逐条可测）：
//   - 不支持 `MetaAuditor` 的卷 ⇒ 计入 Skipped（**不是**「无异常」）；
//   - 单个卷审计失败 ⇒ 记 Warn 后继续下一个卷（周期任务不得因一个卷拖垮全局）；
//   - 缺分块 ⇒ 走 `reportMissingChunkIssues`（needs_human；缺失不可自愈，只能重传）。
func (s *Service) auditVolumesOnce(ctx context.Context, l metaAuditLister) metaAuditSummary {
	var sum metaAuditSummary
	if s == nil || l == nil {
		return sum
	}
	log := s.logger()
	for _, name := range l.Names() {
		if err := ctx.Err(); err != nil {
			return sum
		}
		fsys, ok := l.UserFS(name)
		if !ok || fsys == nil {
			continue
		}
		a := syncpkg.AssertMetaAuditor(fsys)
		if a == nil {
			sum.Skipped++
			continue
		}
		rep, aerr := a.AuditMeta(ctx)
		if aerr != nil {
			log.Warn("周期元数据审计失败（该卷本轮跳过）", "volume", name, "error", aerr)
			continue
		}
		sum.Volumes++
		sum.Missing += rep.MissingChunks
		sum.Unreadable += rep.Unreadable + rep.DirUnreadable
		s.reportMissingChunkIssues(name, rep)
		if rep.MissingChunks > 0 || rep.Unreadable > 0 || rep.DirUnreadable > 0 {
			log.Warn("周期元数据审计发现数据问题",
				"volume", name, "missing_chunks", rep.MissingChunks,
				"unreadable", rep.Unreadable, "dir_unreadable", rep.DirUnreadable,
				"missing_files", len(rep.MissingOwners))
		}
	}
	return sum
}

// RegisterMetaAuditTask 把周期元数据审计注册到调度器（interval <= 0 ⇒ 不注册，默认关闭）。
//
// 依赖没装配（scheduler / 卷集）⇒ 返回 nil（零回归）。
func (s *Service) RegisterMetaAuditTask(interval time.Duration) error {
	if s == nil || s.d.Scheduler == nil || s.d.VolSet == nil || interval <= 0 {
		return nil
	}
	l := setMetaAuditLister{s.d.VolSet()}
	log := s.logger()
	return s.d.Scheduler().Register(scheduler.Task{
		Name:     "meta-audit",
		Interval: interval,
		Run: func(ctx context.Context) {
			sum := s.auditVolumesOnce(ctx, l)
			if sum.Volumes == 0 {
				return // 全都不支持/未就绪：静默（避免每轮刷日志）
			}
			log.Info("周期元数据审计完成",
				"volumes", sum.Volumes, "missing_chunks", sum.Missing,
				"unreadable", sum.Unreadable, "skipped", sum.Skipped)
		},
	})
}

// setMetaAuditLister 是 metaAuditLister 对 registry.Set 的适配（生产路径）。
type setMetaAuditLister struct{ set *registry.Set }

func (s setMetaAuditLister) Names() []string {
	out := make([]string, 0, 8)
	for _, v := range s.set.All() {
		if v.Name == "" {
			continue
		}
		out = append(out, v.Name)
	}
	return out
}

func (s setMetaAuditLister) UserFS(name string) (syncpkg.FS, bool) {
	fsys, ok := s.set.VolumeView(name, registry.ViewUser)
	return fsys, ok
}

// 编译期确认 adapter 形状（卷枚举 API 变化时立即失败）。
var _ metaAuditLister = setMetaAuditLister{}
