// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// 运行期缓存池管理的哨兵错误（HTTP 层据此映射状态码，不解析错误文本）。
var (
	// ErrCachePoolExists 表示同名池已存在（YAML 或 UI）。
	ErrCachePoolExists = errors.New("缓存池已存在")
	// ErrCachePoolNotFound 表示池不存在（或本进程未装配）。
	ErrCachePoolNotFound = errors.New("缓存池不存在")
	// ErrCachePoolInUse 表示池仍被卷引用（或已装饰卷在用）⇒ 必须先改卷配置。
	ErrCachePoolInUse = errors.New("缓存池仍被卷引用")
	// ErrCachePoolNotOwned 表示该池来自 sproxy.yaml（只能改配置文件删除，不能经 API 删）。
	ErrCachePoolNotOwned = errors.New("该缓存池由配置文件声明，只能通过修改配置删除")
)

// CreatePoolRuntime 运行期创建并打开一个池（调用方已完成校验、持久化与 cfg 追加）。
//
// 与启动路径完全同构：openCachePool 内部完成 Open → 加盘锁 → Rebuild → 淘汰 worker，
// 因此运行期新建的池具备与重启后相同的可用性语义（失败 ⇒ 池禁用并返回错误，不半装配）。
func (w *cacheWiring) CreatePoolRuntime(ctx context.Context, name string) error {
	if w == nil {
		return ErrCachePoolNotFound
	}
	w.cfgMu.Lock()
	defer w.cfgMu.Unlock()
	w.mu.Lock()
	closed := w.closed
	_, exists := w.pools[name]
	storeDir := w.storeDir
	runCtx := w.runCtx
	w.mu.Unlock()
	if closed {
		return cache.ErrPoolClosed
	}
	if exists {
		return ErrCachePoolExists
	}
	if runCtx == nil {
		runCtx = context.Background()
	}
	if storeDir == "" {
		return fmt.Errorf("缓存状态库目录未初始化")
	}
	// 清掉**同名残留**状态产物再打开。
	//
	// 为什么必须（2026-12-04 生产实测）：修复前的 `teardownPool` 只删主清单，删除过的池会留下
	// `<pool>.awaiting_upload.json`（生产：`probe-cli.awaiting_upload.json`）。此后任何人用同名
	// 重建池，`cache.Open` 就把它读成「待补传唯一副本」⇒ 待补传计数虚高、删除守卫永远 409，
	// 而界面完全看不出原因。
	//
	// 判据安全：本函数只在**运行期新建**时调用，且上面已确认 `w.pools[name]` 不存在 ⇒ 该名字
	// 此刻没有任何活池，同名文件必然无主。（YAML 池走启动装配，**不能**这样做 —— 那是它的
	// 正常持久状态。）
	if removed, rerr := cache.RemoveStateFilesIfPresent(filepath.Join(storeDir, name+".json")); rerr != nil {
		return fmt.Errorf("清理缓存池 %q 的同名残留状态文件: %w", name, rerr)
	} else if removed && w.log != nil {
		w.log.Warn("检测到同名残留状态文件并已清理（此前删池时漏清的侧文件，避免重建池继承旧条目）",
			"pool", name)
	}
	pool, err := w.openCachePool(runCtx, name, storeDir)
	if err != nil {
		return err
	}
	if pool == nil {
		return fmt.Errorf("缓存池 %q 打开失败（已禁用）", name)
	}
	w.mu.Lock()
	w.pools[name] = pool
	w.mu.Unlock()
	// 池若已有声明卷（YAML 中引用但此前未声明池）⇒ 尝试为已装饰卷启动核对。
	w.tryStartVerifyVolumeForPool(name)
	return nil
}

// DeletePoolRuntime 关闭并移除一个 UI 创建的池。
//
// 顺序（fail-closed）：引用检查 → awaiting_upload 守卫 → 逐条摘除物理缓存 → 停 worker/核对 →
// 关闭池 → 释放盘锁 → 内存/状态库清理。任何前置拒绝都发生在**删除之前**（不改状态）。
//
// **全程持 cfgMu**（2026-12-04 修复）：此前 preflight 与 teardown 各自加锁，两个并发 DELETE
// 都能通过守卫，随后各自 teardown —— `pool.Close()` 被调用多次仍返回 nil，于是**全部返回成功**
// （审计写出多条 cache_pool_delete，客户端以为删了多次）；若期间有同名池重建，旧 Close 还可能
// 覆盖新池状态库。现在「检查 + 执行」在同一临界区 ⇒ 恰好一次成功，其余幂等返回未找到。
func (w *cacheWiring) DeletePoolRuntime(name string, force bool) error {
	if w == nil {
		return ErrCachePoolNotFound
	}
	w.cfgMu.Lock()
	defer w.cfgMu.Unlock()
	pool, err := w.deletePoolPreflightLocked(name, force)
	if err != nil {
		return err
	}
	if err := purgePoolEntries(pool); err != nil {
		return err
	}
	if err := w.teardownPoolLocked(name, pool); err != nil {
		return err
	}
	w.cfg.RemoveCachePool(name)
	return nil
}

// deletePoolPreflightLocked 做删除前的全部守卫并返回目标池（调用方必须持 cfgMu）。
func (w *cacheWiring) deletePoolPreflightLocked(name string, force bool) (*cache.Pool, error) {
	if w == nil {
		return nil, ErrCachePoolNotFound
	}
	w.mu.Lock()
	closed := w.closed
	pool := w.pools[name]
	w.mu.Unlock()
	if closed {
		return nil, cache.ErrPoolClosed
	}
	if pool == nil {
		return nil, ErrCachePoolNotFound
	}
	if !w.cfg.UICachePool(name) {
		return nil, ErrCachePoolNotOwned
	}
	if used := w.poolUsers(name); len(used) > 0 {
		return nil, fmt.Errorf("%w: %v", ErrCachePoolInUse, used)
	}
	// 只取**一次**快照：`Entries()` 是全量拷贝，同一表达式调两次等于在锁内做两遍 O(n) 分配。
	if n := countAwaitingUpload(pool.Entries()); !force && n > 0 {
		return nil, fmt.Errorf("%w（%d 条）", cache.ErrAwaitingUploadPending, n)
	}
	return pool, nil
}

// countAwaitingUpload 统计 awaiting_upload 条目数（唯一副本，默认不可删）。
func countAwaitingUpload(entries []cache.Entry) int {
	n := 0
	for _, e := range entries {
		if e.State == cache.StateAwaitingUpload {
			n++
		}
	}
	return n
}

// purgePoolEntries 逐条精确删除池内条目（失败即中止，保留池与剩余条目）。
func purgePoolEntries(pool *cache.Pool) error {
	for _, e := range pool.Entries() {
		if _, err := pool.DeleteEntry(e.Volume, e.Path, true); err != nil && !errors.Is(err, cache.ErrEntryNotFound) {
			return fmt.Errorf("清理缓存条目 %s/%s: %w", e.Volume, e.Path, err)
		}
	}
	return nil
}

// teardownPoolLocked 停后台 → 关池 → 释放盘锁 → 摘除内存登记 → 删状态产物（幂等收敛）。
// 调用方必须持 cfgMu（由 DeletePoolRuntime 统一持有，见其注释）。
func (w *cacheWiring) teardownPoolLocked(name string, pool *cache.Pool) error {
	w.mu.Lock()
	worker := w.workersByPool[name]
	delete(w.workersByPool, name)
	storeDir := w.storeDir
	w.mu.Unlock()
	if worker != nil {
		worker.Stop()
	}
	pool.StopVerify()
	if err := pool.Close(); err != nil {
		return fmt.Errorf("关闭缓存池 %q: %w", name, err)
	}
	w.unlockDisksForPool(name)
	w.mu.Lock()
	delete(w.pools, name)
	delete(w.volList, name)
	delete(w.declared, name)
	delete(w.verifyPools, name)
	delete(w.verifyVolume, name)
	w.mu.Unlock()
	// 删**全部**状态产物（主清单 + `.d` 分片目录 + awaiting_upload/access 侧文件）。
	// 只删主清单会留下 awaiting_upload.json ⇒ 重建同名池时读到旧「唯一副本」清单。
	if err := cache.RemoveStateFiles(filepath.Join(storeDir, name+".json")); err != nil {
		if w.log != nil {
			w.log.Warn("删除缓存池状态库失败（残留由下次启动重建收敛）", "pool", name, "error", err)
		}
	}
	return nil
}

// poolUsers 返回引用该池的卷（声明集合 ∪ 已装饰卷）；非空即不可删除。
func (w *cacheWiring) poolUsers(name string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, 4)
	for _, v := range w.cfg.CachePoolVolumes(name) {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	for _, v := range w.decoratedVolumesForPool(name) {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// tryStartVerifyVolumeForPool 在池新建后，为「已装饰且声明该池」的卷尝试启动核对 worker。
func (w *cacheWiring) tryStartVerifyVolumeForPool(poolName string) {
	for _, vol := range w.decoratedVolumesForPool(poolName) {
		w.tryStartVerifyVolume(vol)
	}
}
