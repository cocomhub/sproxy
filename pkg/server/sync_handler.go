// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// syncNotConfigured 是 SyncManager 未装配时返回的响应。
// syncQuotaAdapter 把 StorageManager 适配为 syncmgr.QuotaStore（StorageCategory ↔ int）。
// 仅作 fallback：quotaBucketFor 返回 nil（globalPool 未装配）时回退全局账本（旧行为）。
type syncQuotaAdapter struct {
	sm *capacity.StorageManager
}

func (a syncQuotaAdapter) TryReserve(size int64, cat int) error {
	return a.sm.TryReserve(size, capacity.StorageCategory(cat))
}

func (a syncQuotaAdapter) Release(size int64, cat int) {
	a.sm.Release(size, capacity.StorageCategory(cat))
}

func (a syncQuotaAdapter) Usage() int64 { return a.sm.Usage() }

func (a syncQuotaAdapter) MaxBytes() int64 { return a.sm.MaxBytes() }

// scopeQuotaAdapter 把 *quota.Scope 适配为 syncmgr.QuotaStore（per-owner user 桶配额）。
// syncmgr 的 TryReserve/Release 是"单计数器"语义（预留即落地、释放即扣减）：
// TryReserve → scope.TryReserve + 立即 Commit（net committed += size、reserved 归零）；
// Release → scope.ReleaseUsage(size)（committed -= size）。沿父链聚合到租户上限与 globalPool，
// 使 owner_quotas 对 sync pull 生效（I3 修复：原 syncQuotaAdapter 只受全局 max_storage_bytes 约束）。
type scopeQuotaAdapter struct {
	scope *quota.Scope
}

func (a scopeQuotaAdapter) TryReserve(size int64, _ int) error {
	res, err := a.scope.TryReserve(size)
	if err != nil {
		return err
	}
	res.Commit(size)
	return nil
}

func (a scopeQuotaAdapter) Release(size int64, _ int) {
	a.scope.ReleaseUsage(size)
}

func (a scopeQuotaAdapter) Usage() int64 { return a.scope.Usage() }

func (a scopeQuotaAdapter) MaxBytes() int64 { return a.scope.MaxBytes() }

// SyncQuotaStore 返回按任务 owner 解析的配额存储解析器（P4/P5：sync pull 按 owner 在 user
// 桶 Scope 上预留/对账，使 owner_quotas 对同步生效）。未装配 quota（scope 不可用）时回退
// 全局 storageMgr 适配器（旧行为）。
func (h *Handlers) SyncQuotaStore() func(owner string) syncmgr.QuotaStore {
	return func(owner string) syncmgr.QuotaStore {
		if scope := h.quotaBucketFor(owner, "user"); scope != nil {
			return scopeQuotaAdapter{scope: scope}
		}
		return syncQuotaAdapter{sm: h.storageMgr}
	}
}

// SyncQuotaScope 返回按任务 owner 解析的 user 桶配额 *quota.Scope（供 syncexec.Executor
// 逐文件写前 guard 使用）。与服务端写路径同一引用（quotaBucketFor 缓存复用），未装配时 nil。
func (h *Handlers) SyncQuotaScope() func(owner string) *quota.Scope {
	return func(owner string) *quota.Scope {
		return h.quotaBucketFor(owner, "user")
	}
}

// SyncScopeFor 返回按 (owner, rel) 解析配额子 Scope 的解析器（供 syncexec.Executor 逐文件
// 写前 guard 按文件实际 rel 路由 bucket_limits 子目录配额；与服务端写路径 quotaScopeFor
// 同一引用，子目录配额对 sync pull 生效）。
func (h *Handlers) SyncScopeFor() func(owner, rel string) *quota.Scope {
	return h.quotaScopeFor
}

// syncTenantRoot 按任务 owner 解析租户 user 根与 meta/sync 持久化目录绝对路径。
// 空 owner → anonymous 租户；租户不可用（非法 owner / 存储根未装配）返回 ok=false
// （写路径 fail-closed，绝不回落全局根）。装配层与 syncmgr.TenantRootResolver 对接，
// 同步 src/dst 相对租户 user 根解析（<root>/<tenant>/user），任务状态落 meta/sync。
//
// 排除面边界（F4 review 成文）：sync pull 目标解析到**默认卷** user 根属默认卷 ACL 排除面的
// 设计内例外（服务端自有 meta/sync 桶 + 同步目标按 owner 逻辑树解析，非 T6b 门禁入口）。
// 见 volumes.go defaultVolumeAllows 边界注释。不改行为，仅记录避免未来误判为漏洞。
// SyncTenantRootFS 是「Root 感知本地 FS 提供者」（供 syncexec 本地侧使用）：返回根在该
// 租户**租户根**的 FS——经 `storage.Root` 入口 ⇒ 本地侧自动获得 at-rest 透明加解密与封印
// 语义（评审 P0：sync pull/push 此前用裸 LocalFS，加密卷上落明文/传密文）。
// 返回 ok=false 时调用方回落路径式 LocalFS（fail-open 仅限未装配场景；生产恒注入）。
func (h *Handlers) SyncTenantRootFS(owner string) (syncpkg.FS, bool) {
	tnt := h.tenantFor(owner)
	if tnt == nil || tnt.Root() == nil {
		return nil, false
	}
	return NewRootFS(tnt.Root()), true
}

// SyncTenantPhysSize 返回该租户卷的**记账口径折算**（加密卷 ⇒ 密文长度；明文 ⇒ 恒等 / nil），
// 供 `pkg/syncexec` 的逐文件配额记账按同一口径折算（2026-10-16 高风险区审核修复）。
//
// 为何必须：sync pull 的本地目标经 `SyncTenantRootFS` = `NewRootFS(tnt.Root())` ⇒ **透明加密
// 落盘**（物理 > 逻辑），而逐文件记账此前用源条目 `size`（**逻辑**）⇒ owner Scope **少记**
// （且 owner 配额侧**永不收敛**，只有卷池靠磁盘扫描收敛）⇒ **可超真实配额**（违反 G1）。
// 与 `pkg/files` 的 `RootPhysSizer` **同源**（同一事实源，禁各写一份公式）。
func (h *Handlers) SyncTenantPhysSize(owner string) func(int64) int64 {
	tnt := h.tenantFor(owner)
	if tnt == nil || tnt.Root() == nil {
		return nil
	}
	return files.RootPhysSizer(tnt.Root())
}

func (h *Handlers) syncTenantRoot(owner string) (userRootAbs, persistDirAbs string, ok bool) {
	tnt := h.tenantFor(owner)
	if tnt == nil {
		return "", "", false
	}
	userAbs, ok1 := tnt.Root().Abs(tnt.UserRoot())
	if !ok1 {
		return "", "", false
	}
	metaAbs, ok2 := tnt.Root().Abs("meta/sync")
	if !ok2 {
		return "", "", false
	}
	return userAbs, metaAbs, true
}

// SyncTenantResolver 返回 syncmgr.TenantRootResolver（按任务 owner 解析租户 user/meta 根，
// 供 SyncManager 与 syncexec.Executor 装配）。
func (h *Handlers) SyncTenantResolver() syncmgr.TenantRootResolver { return h.syncTenantRoot }

// SyncTenantList 返回租户名列表函数（磁盘扫描，供 SyncManager 恢复遍历全部租户的 meta/sync）。
func (h *Handlers) SyncTenantList() func() []string { return h.listTenantIDs }

// Volumes 返回装配后的卷集合（registry.Set，含外部卷 external 句柄）。
// 装配层（cmd/sproxy）经此取 Set 供 baidupcs 工厂查询外部卷（Set.External(volume)）。
func (h *Handlers) Volumes() *registry.Set { return h.volSet }
