// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package cloudtasks 是云下载/云归档编排核心（P1-c）的依赖契约包。
//
// 本包只声明编排核心需要的窄接口与构造期注入的 Deps，不包含编排逻辑，也不
// 依赖装配根 pkg/server；装配层负责把 *Handlers 适配成这些接口（见
// pkg/server/cloudtasks_wiring.go）。依赖映射与 S1–S4 拆分见
// docs/archive/2026-10-31-cloudtasks-deps-mapping.md。
//
// 接口命名按 S1 任务契约使用领域名词（Tasks/…）；设计文档 §5.1–§5.7 中的
// TaskStore/GroupStore/… 与之一一对应，不另设别名（同一概念只保留一个导出名）。
package cloudtasks

import (
	"context"
	"log/slog"
	"time"

	"github.com/cocomhub/sproxy/pkg/cloud"
	"github.com/cocomhub/sproxy/pkg/cloudfilename"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// Deps 是编排核心的全部装配依赖（8 字段 = 7 个窄接口 + 日志）。
//
// 字段数就是切片入边宽度：R52 的现行上限是 12，但 P1 设计目标是 ≤8，包内
// deps_test.go 用反射守住 8。确需第 9 项时拆包，禁止在构造器另塞 logger 或
// 放宽门禁。
type Deps struct {
	Tasks   Tasks
	Groups  Groups
	Tenants Tenants
	Volumes Volumes
	Quota   Quota
	Targets Targets
	Audit   Audit
	Logger  *slog.Logger
}

// Tasks 是云任务存储面（覆设计文档 §5.1）。
type Tasks interface {
	AllowPrivate() bool
	MaxBatchURLs() int
	SubmitAndStart(method, url, filename string, totalSize int64,
		syncCtx context.Context, owner string, params cloud.TaskParams) (*cloud.CloudTask, error)
	SnapshotTask(id, owner string) (*cloud.CloudTask, bool)
	SnapshotTasks(ids []string, owner string) []*cloud.CloudTask
	ListTasks(status string, offset, limit int, owner string) ([]*cloud.CloudTask, int)
	CancelTask(id, owner string) error
	DeleteTask(id, owner string) error
	ResumeTask(id string, force bool, owner string) error
	// SelectRetryable 按条件选出可重试任务（2026-11-21：失败任务可跨存活期重试）。
	SelectRetryable(sel cloud.RetrySelector) []string
	// RetryTasks 按条件重试（复用 ResumeTask 内核），返回已提交与逐任务错误。
	RetryTasks(sel cloud.RetrySelector, force bool) ([]string, map[string]error)
}

// TaskSearcher 是**可选**的「全量文本搜索」能力（2026-12-05）。
//
// 为什么做成可选接口而不是给 Tasks 加方法：Tasks 有多处测试替身，加方法会全部编译失败；
// 且搜索只是列表的一个可选参数。实现方（`cloud.CloudDownloadManager`）直接满足；
// handler 在未实现时**回落到「取全量 + 本地过滤」**（行为仍正确，只是把过滤搬到 handler）。
type TaskSearcher interface {
	// SearchTasks 在**全量**任务上按 q 过滤（文件名/ID/URL/状态，大小写不敏感），再分页。
	SearchTasks(q, status string, offset, limit int, owner string) ([]*cloud.CloudTask, int)
}

// TaskQuerier 是**可选**的「服务端过滤 + 分页」能力（2026-12-05）。
//
// 为什么需要：`TaskSearcher` 只管文本搜索；卷 / 大小这类筛选项此前留在前端，只作用于
// 已取回的前 N 条（"假筛选"）。过滤必须与分页同侧 ⇒ 通过本接口在**全量**上过滤。
//
// 未实现时 handler 回落到既有行为并**显式**告知（响应里不带 `volume_counts`），
// 但不会假装筛选生效 —— 见 ListTasks 的降级分支。
type TaskQuerier interface {
	// QueryTasks 按 cloud.TaskFilter 过滤 + 分页，返回（页内任务, 匹配总数）。
	QueryTasks(f cloud.TaskFilter, owner string) ([]*cloud.CloudTask, int)
	// VolumeCounts 返回按卷计数（忽略 Volume 过滤；尊重其它条件）。
	VolumeCounts(f cloud.TaskFilter, owner string) map[string]int
}

// Groups 是云任务组面（覆设计文档 §5.2）。
//
// UpdateGroupStatus 有刷新副作用，调用顺序是语义的一部分：
// GetGroup → UpdateGroupStatus → GetGroup（owner 可见性先判），
// ListGroups("", -1, 0) → 逐个 UpdateGroupStatus → ListGroups(status, offset, limit)。
type Groups interface {
	SubmitAndStartGroup(name string, urls []cloudfilename.Entry, owner string, params cloud.TaskParams) (*cloud.CloudTaskGroup, error)
	GetGroup(id, owner string) (*cloud.CloudTaskGroup, bool)
	ListGroups(status string, offset, limit int, owner string) ([]*cloud.CloudTaskGroup, int)
	CancelGroup(groupID, owner string) error
	DeleteGroup(groupID, owner string) error
	ResumeGroup(groupID string, force bool, owner string) error
	SetGroupArchiveFile(groupID, archiveFile string)
	UpdateGroupStatus(groupID string)
}

// Tenants 解析 owner 的租户（覆设计文档 §5.3）。空 owner → anonymous；失败 nil。
type Tenants interface {
	TenantFor(owner string) *storage.Tenant
}

// Volumes 是卷 ACL、转存目标 FS 与物理足迹的唯一查询面（覆设计文档 §5.4）。
type Volumes interface {
	Allowed(owner, volume string) bool
	TransferFS(owner, volume string) (fs sync.FS, scheme string, vol volume.Volume, ok bool)
	IsLocal(owner, volume string) bool
	LocalPool(owner, volume string) *quota.Pool
	PhysFootprint(volume, owner, userRel string) (int64, bool)
}

// Quota 是配额 Scope 解析与容量回退账本（覆设计文档 §5.5）。
//
// 三个 Fallback 方法在装配层绑定 capacity.CategoryCloud；回退账本未装配时
// 是空操作（与既有 scope==nil && storageMgr==nil 分支等价）。
//
// 归档配额三方法（P1-c S3a）是「预留 → 写 → 对账 → 提交/回滚」的唯一取用面：装配层
// 保留既有实现（S3b 起单任务/批量/组归档全部经本接口取用；归档桶占用登记 archiveUsage 与
// 转存核心的写前探针/差分结算已随 S3c 迁入本包），本包只消费结果。失败以
// (status, message) 表达，响应由调用方写出，避免把 http.ResponseWriter 传进配额面。
type Quota interface {
	BucketScope(owner, bucket string) *quota.Scope
	ScopeFor(owner, rel string) *quota.Scope
	WaitTimeout() time.Duration

	ReserveFallback(ctx context.Context, n int64, timeout time.Duration) error
	ReleaseFallback(n int64)
	TryReserveFallback(n int64) error

	// ReserveArchive 预留归档输出配额（含 cloud_archive_max_bytes 上限校验）。
	// 成功返回结算句柄（nil = storageMgr 回退或未装配账本）与预留量；失败返回 status+message。
	ReserveArchive(ctx context.Context, owner string, totalSourceSize int64) (reservation *quota.Settlement, pre int64, status int, message string)
	// SettleArchive 按落盘实际对账预留（scope: Reconcile+Commit；回退: Release+TryReserve）。
	SettleArchive(root *storage.Root, rel string, reservation *quota.Settlement, pre int64, logger *slog.Logger) (actual int64, status int, message string)
	// ReleaseArchive 释放未定案的预留（O_EXCL 冲突 / 打包失败路径，幂等）。
	ReleaseArchive(reservation *quota.Settlement, pre int64)
}

// Targets 是转存目标写面：staging gate、写锁、派生状态登记与归档策略
// （覆设计文档 §5.6）。
//
// 策略 getter（SkipVerify/MaxArchiveBytes/ArchiveKey）每次调用都必须重新读
// 配置/文件（支持热更新），不得在构造期缓存。
type Targets interface {
	StagingFS(owner string, fs sync.FS) sync.FS
	Lock(owner, fsKey string) (release func(), ok bool)
	RecordBypassChecksum(owner, rel, checksum, volume string)
	RecordBypassWrite(owner, rel string, size int64, checksum, volume string, root *storage.Root)
	SkipVerify() bool
	MaxArchiveBytes() int64
	ArchiveKey() []byte
}

// Audit 是业务审计唯一入口（覆设计文档 §5.7）。
type Audit interface {
	Record(ctx context.Context, action, objectType, object, result, detail string)
}
