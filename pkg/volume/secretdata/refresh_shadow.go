// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// refresh_shadow.go：索引重建的**影子构建 + 原子换入 + 写屏障**（2026-12-05）。
//
// 背景（真机 + 代码证据）：原实现 `RefreshIndex` 对整段重扫持 `s.mu.Lock()`，而
// `ListDir`/`Stat`/`OpenRead` 都持同一把锁的读锁 ⇒ 5–40 分钟的重建期内**该卷所有读写请求
// 全部阻塞**（客户端表现为超时/播放中断）。HTTP 侧改成 202 只是把「响应」挪到后台，卷本身
// 仍在冻结。
//
// 本文件把重建改成标准形态：
//  1. **影子构建**：在独立的 `SecretdataFS` 镜像上跑同一条扫描管线（不触碰 live 状态、不持
//     live 写锁）⇒ 重建期间**读请求照常命中旧索引**；
//  2. **写屏障**：重建期间写操作快速失败 `ErrRefreshInProgress`（HTTP 503 + Retry-After），
//     而不是无声地挂在锁上——「刷新完成后再提供修改能力」语义显式化；
//  3. **原子换入**：成功后一次短写锁内替换状态映射 + 清空块级派生缓存；
//  4. **失败/取消**：丢弃影子，旧索引继续服务（零停机、零脏数据）。

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// ErrRefreshInProgress 表示该卷正在重建索引（写操作被屏障拒绝）。
//
// 语义：**可重试**（HTTP 侧 503 + Retry-After）。读操作不受影响。
var ErrRefreshInProgress = fmt.Errorf("secretdata: 卷索引重建中（写操作暂不可用，请稍后重试）: %w", syncpkg.ErrVolumeBusy)

// refreshPhase 表示重建阶段（供状态端点展示）。
type refreshPhase int32

const (
	refreshIdle     refreshPhase = 0
	refreshScanning refreshPhase = 1
	refreshSwapping refreshPhase = 2
)

// RefreshPhase 返回当前重建阶段（"idle" / "scanning" / "swapping"），供注册表可选能力读取。
func (s *SecretdataFS) RefreshPhase() string {
	switch refreshPhase(s.refreshPhase.Load()) {
	case refreshScanning:
		return "scanning"
	case refreshSwapping:
		return "swapping"
	default:
		return "idle"
	}
}

// Refreshing 报告当前是否在重建（状态端点用）。
func (s *SecretdataFS) Refreshing() bool { return s.refreshing.Load() }

// guardWritable 是写路径的**唯一屏障入口**。
func (s *SecretdataFS) guardWritable() error {
	if s.refreshing.Load() {
		return ErrRefreshInProgress
	}
	return nil
}

// newScanShadow 构造一个**只用于扫描**的镜像：共享只读配置与底层 FS，状态映射全新。
//
// 不复制 live 的锁/缓存/快照状态：影子只做「读底层 + 建索引」，不写任何 live 结构；
// 快照路径必须禁用（否则「重建」会命中旧快照 = 悄悄不重建）。
func (s *SecretdataFS) newScanShadow() *SecretdataFS {
	sh := &SecretdataFS{
		presenceRetryDelays: s.presenceRetryDelays,
		inner:               s.inner, secret: s.secret, algoVer: s.algoVer, convergent: s.convergent,
		opts:  s.opts,
		index: map[string]*metaEntry{}, dirs: map[string]struct{}{}, dirSegs: map[string]string{},
		dirIDs: map[string]string{}, dirParents: map[string]string{}, dirMTime: map[string]int64{},
		keyCache: newDeriveCache(64),
		// 派生并发上界与 NewFS **同源**（scrypt 内存决定）：写死小值会让大卷重建比启动扫描慢数倍。
		loadGate: make(chan struct{}, s.scanParallelism()), dedupPool: map[string]*dedupBlob{},
		// 元数据 L1b 必须有：扫描登记路径会 `Put` 并回收被淘汰的 meta 引用（nil 会 panic）。
		// 影子用**独立**缓存，避免与 live 缓存互相淘汰；扫描结束后整体丢弃。
		metaCache:       newMetaEntryCache(metaCacheBudget(s.opts.MetaCacheBytes.Bytes())),
		disableSnapshot: true,
		shadowScan:      true,
	}
	sh.basePolicy = s.basePolicy
	return sh
}

// swapFrom 在短写锁内一次换入影子状态（调用方保证此刻无并发写：屏障已生效）。
func (s *SecretdataFS) swapFrom(sh *SecretdataFS) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.index = sh.index
	s.dirs = sh.dirs
	s.dirSegs = sh.dirSegs
	s.dirIDs = sh.dirIDs
	s.dirParents = sh.dirParents
	s.dirMTime = sh.dirMTime
	s.usage = sh.usage
	s.volVersion = sh.volVersion
	s.dedupPool = sh.dedupPool
	s.dirPhysTotal = sh.dirPhysTotal
	// 旧索引的 key 在新索引下可能指向已删除/改名的对象 ⇒ 块级派生缓存同批失效。
	s.invalidateAllBlockCachesLocked()
}

// rebuildViaShadow 是 `RefreshIndex` 的实现主体（见文件头语义）。
func (s *SecretdataFS) rebuildViaShadow(ctx context.Context) error {
	s.refreshPhase.Store(int32(refreshScanning))
	sh := s.newScanShadow()
	if err := sh.loadIndex(ctx); err != nil {
		return fmt.Errorf("secretdata: 重建索引失败（旧索引继续服务）: %w", err)
	}
	s.refreshPhase.Store(int32(refreshSwapping))
	s.swapFrom(sh)
	return nil
}

// scanParallelism 与 NewFS 的 loadGate 上界同源（按已注册算法的 KDF 档位派生）。
func (s *SecretdataFS) scanParallelism() int {
	if alg, ok := shardseal.AlgoByVersion(s.algoVer); ok {
		return maxParallelLoads(&alg)
	}
	return 4
}

var _ = atomic.Bool{}
