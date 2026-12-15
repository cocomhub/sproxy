// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"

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
func (s *Service) CreatePoolRuntime(ctx context.Context, name string) error {
	if s == nil {
		return ErrCachePoolNotFound
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.mu.Lock()
	closed := s.closed
	_, exists := s.pools[name]
	storeDir := s.storeDir
	runCtx := s.runCtx
	s.mu.Unlock()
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
	pool, err := s.OpenCachePool(runCtx, name, storeDir)
	if err != nil {
		return err
	}
	if pool == nil {
		return fmt.Errorf("缓存池 %q 打开失败（已禁用）", name)
	}
	s.mu.Lock()
	s.pools[name] = pool
	// 运行期新建池必须同步登记声明卷集合（此前只在 BuildWith 构造 ⇒ UI 建池后
	// poolDeclaresVolume/CacheBaseline 恒判「未声明」，重启前任何卷都无法引用该池）。
	if _, exists := s.declared[name]; !exists {
		names := s.cfg.CachePoolVolumes(name)
		set := make(map[string]struct{}, len(names))
		for _, v := range names {
			set[v] = struct{}{}
		}
		s.declared[name] = set
		s.volList[name] = names
	}
	s.mu.Unlock()
	// 同名池此前可能因装配失败被禁用；现在成功建起来了，清掉禁用记录。
	s.unmarkPoolDisabled(name)
	// 池若已有声明卷（YAML 中引用但此前未声明池）⇒ 尝试为已装饰卷启动核对。
	s.tryStartVerifyVolumeForPool(name)
	// 空配置部署自举：启动时零池 ⇒ Build 未安装进程级 FS 装饰器；首个运行期池建成后补装，
	// 否则之后新建的带 extra.cache 卷在重启前都不会被缓存装饰。
	s.Install()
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
func (s *Service) DeletePoolRuntime(name string, force bool) error {
	if s == nil {
		return ErrCachePoolNotFound
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	pool, err := s.deletePoolPreflightLocked(name, force)
	if err != nil {
		return err
	}
	if err := purgePoolEntries(pool); err != nil {
		return err
	}
	if err := s.teardownPoolLocked(name, pool); err != nil {
		return err
	}
	s.cfg.RemoveCachePool(name)
	return nil
}

// deletePoolPreflightLocked 做删除前的全部守卫并返回目标池（调用方必须持 cfgMu）。
func (s *Service) deletePoolPreflightLocked(name string, force bool) (*cache.Pool, error) {
	if s == nil {
		return nil, ErrCachePoolNotFound
	}
	s.mu.Lock()
	closed := s.closed
	pool := s.pools[name]
	s.mu.Unlock()
	if closed {
		return nil, cache.ErrPoolClosed
	}
	if pool == nil {
		return nil, ErrCachePoolNotFound
	}
	if !s.cfg.UICachePool(name) {
		return nil, ErrCachePoolNotOwned
	}
	if used := s.PoolUsers(name); len(used) > 0 {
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

// purgePoolEntries 按卷批量清空池内条目（失败即中止，保留池与剩余条目）。
// 为什么按卷批量而不是逐条 `DeleteEntry`：每次 `DeleteEntry` 都以一次 `store.Flush()`（fsync）
// 收尾 ⇒ 10 万条目的池会做 10 万次 fsync（几十秒到分钟级），且中途失败留下「删了一半」的池。
// `PurgePrefix(volume, "", true)` 在**单个临界区**完成「统计 + 守卫 + 摘除」，末只落盘一次
// ⇒ 落盘次数从 O(条目数) 降到 O(卷数)。
//
// `force=true` 与逐条版的 `DeleteEntry(..., true)` 语义一致：调用方（DeletePoolRuntime）已在
// preflight 里按同一 `force` 参数做过 awaiting_upload 守卫。
func purgePoolEntries(pool *cache.Pool) error {
	volumes := make(map[string]struct{}, 4)
	for _, e := range pool.Entries() {
		volumes[e.Volume] = struct{}{}
	}
	names := make([]string, 0, len(volumes))
	for v := range volumes {
		names = append(names, v)
	}
	sort.Strings(names) // 确定性：日志/测试断言不依赖 map 迭代顺序
	for _, v := range names {
		if _, _, _, err := pool.PurgePrefix(v, "", true); err != nil && !errors.Is(err, cache.ErrEntryNotFound) {
			return fmt.Errorf("清空卷 %s 的缓存条目: %w", v, err)
		}
	}
	return nil
}

// teardownPoolLocked 停后台 → 关池 → 释放盘锁 → 摘除内存登记 → 删状态产物（幂等收敛）。
// 调用方必须持 cfgMu（由 DeletePoolRuntime 统一持有，见其注释）。
func (s *Service) teardownPoolLocked(name string, pool *cache.Pool) error {
	s.mu.Lock()
	worker := s.workersByPool[name]
	delete(s.workersByPool, name)
	storeDir := s.storeDir
	s.mu.Unlock()
	if worker != nil {
		worker.Stop()
	}
	pool.StopVerify()
	if err := pool.Close(); err != nil {
		return fmt.Errorf("关闭缓存池 %q: %w", name, err)
	}
	s.unlockDisksForPool(name)
	s.mu.Lock()
	delete(s.pools, name)
	delete(s.disabledPools, name)
	delete(s.volList, name)
	delete(s.declared, name)
	delete(s.verifyPools, name)
	delete(s.verifyVolume, name)
	s.mu.Unlock()
	// 删**全部**状态产物（主清单 + `.d` 分片目录 + awaiting_upload/access 侧文件）。
	// 只删主清单会留下 awaiting_upload.json ⇒ 重建同名池时读到旧「唯一副本」清单。
	if err := cache.RemoveStateFiles(filepath.Join(storeDir, name+".json")); err != nil {
		if s.log != nil {
			s.log.Warn("删除缓存池状态库失败（残留由下次启动重建收敛）", "pool", name, "error", err)
		}
	}
	return nil
}

// poolUsers 返回引用该池的卷（声明集合 ∪ 已装饰卷）；非空即不可删除。
func (s *Service) PoolUsers(name string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, 4)
	for _, v := range s.cfg.CachePoolVolumes(name) {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	for _, v := range s.decoratedVolumesForPool(name) {
		d := s.cacheDisplayName(v)
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	for _, v := range s.boundVolumesForPool(name) {
		d := s.cacheDisplayName(v)
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// tryStartVerifyVolumeForPool 在池新建后，为「已装饰且声明该池」的卷尝试启动核对 worker。
func (s *Service) tryStartVerifyVolumeForPool(poolName string) {
	for _, vol := range s.decoratedVolumesForPool(poolName) {
		s.tryStartVerifyVolume(vol)
	}
}
