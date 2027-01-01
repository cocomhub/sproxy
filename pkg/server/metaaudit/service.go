// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package metaaudit 承载卷**元数据审计**与**孤儿审计**的异步作业面（手动触发 + 周期任务）。
//
// 设计要点（用户明示 2026-12-05）：**领域内数据由领域内对象自行持有**。
// 因此本包**自己持有**作业表 `jobs`（`pkg/jobreg` 是通用原语，各域各持一个实例），
// **不再**从装配根共享一张 `auditJobs` 表 —— 两个审计域的状态本就互不相干，
// 共享容器只会让「谁能读写」的事实变得含糊，并阻断下放。
//
// 依赖经 `Deps` 以**函数类型**注入（照 pkg/server/verify 模板）：本包不持有 `*Handlers`，
// 也不 import `pkg/server`（R6）。
package metaaudit

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/jobreg"
	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/server/scheduler"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// Deps 是审计面所需的全部外部能力。
type Deps struct {
	// VolSet 返回卷集合（nil = 未装配）。
	VolSet func() *registry.Set
	// IssueCenter 返回待处理事项中枢（nil = 不登记）。
	IssueCenter func() *issues.Center
	// Scheduler 返回周期任务调度器（nil = 不注册周期任务）。
	Scheduler func() *scheduler.Scheduler
	// Logger 是业务日志器（nil → slog.Default）。
	Logger *slog.Logger
	// Log 返回带请求上下文的日志器（装配层 `h.log()`）。
	Log func() *slog.Logger
	// ChunkRepairEnabled 报告该卷的缺失分块是否**可被自动修复**（装配层判定：备份目录已配置
	// 且后端实现 parity 自愈能力）。nil ⇒ 一律按「不可自动修复」（needs_human，零回归）。
	ChunkRepairEnabled func(volume string) bool
	// RecordAudit 写业务审计（变更型路由必须留痕；nil = 不记，测试/降级路径）。
	RecordAudit func(ctx context.Context, action, object, detail string)
}

// Service 是审计面处理器与周期任务集合。
//
// jobs 是**本域自有**的作业表（孤儿审计 / 元数据审计按 volume|kind 单飞）。
type Service struct {
	d    Deps
	jobs jobreg.Registry
	// maint 是卷级维护作业互斥（gc / reclaim-*）：同卷只允许一个全卷维护作业在跑。
	maint maintenanceLock
}

// New 构造审计服务。
func New(d Deps) *Service { return &Service{d: d} }

// logger 返回业务日志器（nil 安全：未注入 Log 或 Log 返回 nil ⇒ slog.Default）。
func (s *Service) logger() *slog.Logger {
	if s.d.Log == nil {
		return slog.Default()
	}
	return slogutil.Default(s.d.Log())
}

func (s *Service) issueCenter() *issues.Center {
	if s.d.IssueCenter == nil {
		return nil
	}
	return s.d.IssueCenter()
}

func (s *Service) volSet() *registry.Set {
	if s.d.VolSet == nil {
		return nil
	}
	return s.d.VolSet()
}

// requestOwner 返回请求者归一化 owner。
func requestOwner(r *http.Request) string {
	return storage.NormalizeOwner(authn.ActorFrom(r.Context()))
}

// volumeJobKey 返回卷级作业/维护锁键：全局卷用卷名（同卷全局单飞），用户卷用
// (owner, 卷名) 实例键（跨 owner 同名用户卷互不共享任务/报告/互斥）。
func (s *Service) volumeJobKey(owner, name string) string {
	if set := s.volSet(); set != nil {
		if v, ok := set.ByNameFor(owner, name); ok {
			return volume.VolumeInstanceKey(v.Owner, v.Name)
		}
	}
	return volume.VolumeInstanceKey(owner, name)
}

func (s *Service) scheduler() *scheduler.Scheduler {
	if s.d.Scheduler == nil {
		return nil
	}
	return s.d.Scheduler()
}
