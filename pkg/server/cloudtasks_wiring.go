// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cloudtasks_wiring.go 是 P1-c S1 的装配层适配器：把 *Handlers 的既有能力包成
// pkg/server/cloudtasks 的 7 个窄接口。
//
// 本文件只做**薄委托**（一行一方法），不复制任何逻辑；S1 不接任何调用点，
// 编排核心迁移（S2/S3）才把 cloudtasks.Deps 构造并注入。方法语义与
// docs/archive/2026-10-31-cloudtasks-deps-mapping.md §5 逐条对应。
package server

import (
	"context"
	"log/slog"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/filesphys"
	"github.com/cocomhub/sproxy/pkg/volume/registry"

	"github.com/cocomhub/sproxy/pkg/cloud"
	"github.com/cocomhub/sproxy/pkg/cloudfilename"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/cloudtasks"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// cloudTasksAdapter 把 *Handlers 适配为 cloudtasks 的 7 个接口。
//
// 一个类型实现全部接口是刻意的：装配点只需构造一次（`*Handlers` 是唯一实现源），
// 消费方仍按窄接口取用。生产/测试替身的分裂点在接口，不在适配器。
type cloudTasksAdapter struct {
	h *Handlers
}

// 编译期断言：适配器覆盖全部 7 个接口（S1 的验收锚点）。
var (
	_ cloudtasks.Tasks   = (*cloudTasksAdapter)(nil)
	_ cloudtasks.Groups  = (*cloudTasksAdapter)(nil)
	_ cloudtasks.Tenants = (*cloudTasksAdapter)(nil)
	_ cloudtasks.Volumes = (*cloudTasksAdapter)(nil)
	_ cloudtasks.Quota   = (*cloudTasksAdapter)(nil)
	_ cloudtasks.Targets = (*cloudTasksAdapter)(nil)
	_ cloudtasks.Audit   = (*cloudTasksAdapter)(nil)
)

// ---- Tasks ----

func (a *cloudTasksAdapter) AllowPrivate() bool { return a.h.cloudMgr.AllowPrivate() }

func (a *cloudTasksAdapter) MaxBatchURLs() int { return a.h.cloudMgr.MaxBatchURLs() }

func (a *cloudTasksAdapter) SubmitAndStart(method, url, filename string, totalSize int64,
	syncCtx context.Context, owner string, params cloud.TaskParams) (*cloud.CloudTask, error) {
	t, err := a.h.cloudMgr.SubmitAndStart(method, url, filename, totalSize, syncCtx, owner, params)
	if err != nil || t == nil {
		return t, err
	}
	// 返回**快照**：HTTP 层在解锁后序列化响应，而下载 goroutine 会并发改写任务字段
	// （Diagnostics/Progress/Chunks）⇒ 直接返回活对象会 DATA RACE（2026-11-27 审查）。
	if snap, ok := a.h.cloudMgr.SnapshotTask(t.ID, owner); ok {
		return snap, nil
	}
	return t, nil
}

func (a *cloudTasksAdapter) SnapshotTask(id, owner string) (*cloud.CloudTask, bool) {
	return a.h.cloudMgr.SnapshotTask(id, owner)
}

func (a *cloudTasksAdapter) SnapshotTasks(ids []string, owner string) []*cloud.CloudTask {
	return a.h.cloudMgr.SnapshotTasks(ids, owner)
}

func (a *cloudTasksAdapter) ListTasks(status string, offset, limit int, owner string) ([]*cloud.CloudTask, int) {
	return a.h.cloudMgr.ListTasks(status, offset, limit, owner)
}

// SearchTasks 实现 cloudtasks.TaskSearcher（可选能力）：搜索在全量上做，而非已加载子集。
func (a *cloudTasksAdapter) SearchTasks(q, status string, offset, limit int, owner string) ([]*cloud.CloudTask, int) {
	return a.h.cloudMgr.SearchTasks(q, status, offset, limit, owner)
}

// QueryTasks 实现 cloudtasks.TaskQuerier（可选能力）：卷/大小/文本过滤都在全量上做。
func (a *cloudTasksAdapter) QueryTasks(f cloud.TaskFilter, owner string) ([]*cloud.CloudTask, int) {
	return a.h.cloudMgr.QueryTasks(f, owner)
}

// VolumeCounts 实现 cloudtasks.TaskQuerier：卷筛选条的真实计数。
func (a *cloudTasksAdapter) VolumeCounts(f cloud.TaskFilter, owner string) map[string]int {
	return a.h.cloudMgr.VolumeCounts(f, owner)
}

func (a *cloudTasksAdapter) CancelTask(id, owner string) error {
	return a.h.cloudMgr.CancelTask(id, owner)
}

func (a *cloudTasksAdapter) DeleteTask(id, owner string) error {
	return a.h.cloudMgr.DeleteTask(id, owner)
}

func (a *cloudTasksAdapter) ResumeTask(id string, force bool, owner string) error {
	return a.h.cloudMgr.ResumeTask(id, force, owner)
}

// ApplyTaskAction 执行细粒度人工处理（续传/仅转存/覆盖转存/换链接/换源/清残留）。
func (a *cloudTasksAdapter) ApplyTaskAction(id string, action cloud.TaskAction, owner string) (*cloud.CloudTask, error) {
	return a.h.cloudMgr.ApplyTaskAction(id, action, owner)
}

// ApplyTaskActionRequest 支持带参数的动作（retry_from_url 的 url）。
func (a *cloudTasksAdapter) ApplyTaskActionRequest(id string, req cloud.TaskActionRequest, owner string) (*cloud.CloudTask, error) {
	return a.h.cloudMgr.ApplyTaskActionRequest(id, req, owner)
}

// SelectRetryable 按条件选出可重试任务（跨失败任务保留期，供 retry 端点与事项执行器共用）。
func (a *cloudTasksAdapter) SelectRetryable(sel cloud.RetrySelector) []string {
	return a.h.cloudMgr.SelectRetryable(sel)
}

// RetryTasks 按条件重试（复用 ResumeTask 内核）。
func (a *cloudTasksAdapter) RetryTasks(sel cloud.RetrySelector, force bool) ([]string, map[string]error) {
	return a.h.cloudMgr.RetryTasks(sel, force)
}

// ---- Groups ----

func (a *cloudTasksAdapter) SubmitAndStartGroup(name string, urls []cloudfilename.Entry,
	owner string, params cloud.TaskParams) (*cloud.CloudTaskGroup, error) {
	return a.h.cloudMgr.SubmitAndStartGroup(name, urls, owner, params)
}

func (a *cloudTasksAdapter) GetGroup(id, owner string) (*cloud.CloudTaskGroup, bool) {
	return a.h.cloudMgr.GetGroup(id, owner)
}

func (a *cloudTasksAdapter) ListGroups(status string, offset, limit int, owner string) ([]*cloud.CloudTaskGroup, int) {
	return a.h.cloudMgr.ListGroups(status, offset, limit, owner)
}

func (a *cloudTasksAdapter) CancelGroup(groupID, owner string) error {
	return a.h.cloudMgr.CancelGroup(groupID, owner)
}

func (a *cloudTasksAdapter) DeleteGroup(groupID, owner string) error {
	return a.h.cloudMgr.DeleteGroup(groupID, owner)
}

func (a *cloudTasksAdapter) ResumeGroup(groupID string, force bool, owner string) error {
	return a.h.cloudMgr.ResumeGroup(groupID, force, owner)
}

// SetGroupArchiveFile 记录组归档引用。cloudMgr 未装配（装配层直调转存路径的测试夹具）时
// 空操作——与迁移前 `if h.cloudMgr != nil` 判等（HTTP 路径必经 GetGroup，恒已装配）。
func (a *cloudTasksAdapter) SetGroupArchiveFile(groupID, archiveFile string) {
	if a.h.cloudMgr == nil {
		return
	}
	a.h.cloudMgr.SetGroupArchiveFile(groupID, archiveFile)
}

func (a *cloudTasksAdapter) UpdateGroupStatus(groupID string) {
	a.h.cloudMgr.UpdateGroupStatus(groupID)
}

// ---- Tenants ----

func (a *cloudTasksAdapter) TenantFor(owner string) *storage.Tenant {
	return a.h.tenantFor(owner)
}

// ---- Volumes ----

func (a *cloudTasksAdapter) Allowed(owner, name string) bool {
	return a.h.volumeAllowedFor(owner, name)
}

func (a *cloudTasksAdapter) TransferFS(owner, name string) (syncpkg.FS, string, volume.Volume, bool) {
	return a.h.externalVolumeTransferFS(owner, name)
}

func (a *cloudTasksAdapter) IsLocal(owner, name string) bool {
	return a.h.volSet != nil && a.h.volSet.HasLocalRootFor(owner, name)
}

func (a *cloudTasksAdapter) LocalPool(owner, name string) *quota.Pool {
	if a.h.volSet == nil {
		return nil
	}
	return a.h.volSet.PoolFor(owner, name)
}

func (a *cloudTasksAdapter) PhysFootprint(name, owner, userRel string) (int64, bool) {
	return filesphys.Footprinter{Set: func() *registry.Set { return a.h.volSet }}.PhysFootprint(name, owner, userRel)
}

// ---- Quota ----

func (a *cloudTasksAdapter) BucketScope(owner, bucket string) *quota.Scope {
	return a.h.quotaBucketFor(owner, bucket)
}

func (a *cloudTasksAdapter) ScopeFor(owner, rel string) *quota.Scope {
	return a.h.quotaScopeFor(owner, rel)
}

func (a *cloudTasksAdapter) WaitTimeout() time.Duration {
	return a.h.quotaWaitTimeout
}

// ReserveFallback 使用容量回退账本（scope==nil 时的既有分支）；未装配时为空操作。
func (a *cloudTasksAdapter) ReserveFallback(ctx context.Context, n int64, timeout time.Duration) error {
	if a.h.storageMgr == nil {
		return nil
	}
	return a.h.storageMgr.WaitReserve(ctx, n, capacity.CategoryCloud, timeout)
}

func (a *cloudTasksAdapter) ReleaseFallback(n int64) {
	if a.h.storageMgr != nil {
		a.h.storageMgr.Release(n, capacity.CategoryCloud)
	}
}

func (a *cloudTasksAdapter) TryReserveFallback(n int64) error {
	if a.h.storageMgr == nil {
		return nil
	}
	return a.h.storageMgr.TryReserve(n, capacity.CategoryCloud)
}

// ---- Quota（归档，P1-c S3a） ----

// ReserveArchive 委托装配层的归档预留（含 cloud_archive_max_bytes 上限校验）。
func (a *cloudTasksAdapter) ReserveArchive(ctx context.Context, owner string, totalSourceSize int64) (*quota.Settlement, int64, int, string) {
	return a.h.archiveReserveQuota(ctx, owner, totalSourceSize)
}

// SettleArchive 委托装配层的归档对账（scope: Reconcile+Commit；回退: Release+TryReserve）。
func (a *cloudTasksAdapter) SettleArchive(root *storage.Root, rel string, reservation *quota.Settlement, pre int64, logger *slog.Logger) (int64, int, string) {
	return a.h.archiveSettleQuota(root, rel, reservation, pre, logger)
}

// ReleaseArchive 委托装配层的预留释放（幂等）。
func (a *cloudTasksAdapter) ReleaseArchive(reservation *quota.Settlement, pre int64) {
	releaseArchiveReservation(reservation, a.h.storageMgr, pre)
}

// ---- Targets ----

func (a *cloudTasksAdapter) StagingFS(owner string, fs syncpkg.FS) syncpkg.FS {
	return a.h.stagingQuotaFS(owner, fs)
}

func (a *cloudTasksAdapter) Lock(owner, fsKey string) (func(), bool) {
	return a.h.transferWriteLock(owner, fsKey)
}

func (a *cloudTasksAdapter) RecordBypassChecksum(owner, rel, checksum, volume string) {
	a.h.fileService().RecordBypassChecksum(owner, rel, checksum, volume)
}

func (a *cloudTasksAdapter) RecordBypassWrite(owner, rel string, size int64, checksum, volume string, root *storage.Root) {
	a.h.fileService().RecordBypassWrite(owner, rel, size, checksum, volume, root)
}

func (a *cloudTasksAdapter) SkipVerify() bool {
	return a.h.verifySkipped()
}

func (a *cloudTasksAdapter) MaxArchiveBytes() int64 {
	if a.h.cfgPtr == nil {
		return 0
	}
	cfg := a.h.cfgPtr.Load()
	if cfg == nil {
		return 0
	}
	return cfg.CloudArchiveMaxBytes
}

func (a *cloudTasksAdapter) ArchiveKey() []byte {
	if a.h.cfgPtr == nil {
		return nil
	}
	return a.h.archiveKey()
}

// ---- Audit ----

func (a *cloudTasksAdapter) Record(ctx context.Context, action, objectType, object, result, detail string) {
	a.h.RecordAudit(ctx, AuditEvent{
		Action:     action,
		ObjectType: objectType,
		Object:     object,
		Result:     result,
		Detail:     detail,
	})
}
