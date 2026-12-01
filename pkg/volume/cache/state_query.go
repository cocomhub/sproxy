// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// CRUD、索引与指标（Get/Put/Delete/Snapshot/Keys/Layout/Metrics）（state.go 拆分，2026-12，纯搬移）。
package cache

import (
	"sort"
	"time"
)

// Get 返回 ref 对应条目的独立副本。不存在返回零值与 false。
func (s *Store) Get(ref EntryRef) (Entry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.entries[ref.key()]
	if !ok {
		return Entry{}, false
	}
	return cloneEntry(e), true
}

// Put 写入（或覆盖）条目并标记为待落盘（Flush 时才写盘）。
//
// 条目身份先经 EntryRef.Validate 校验：不安全路径/位点一律拒绝，避免把不可落盘的
// 身份写进状态库。
func (s *Store) Put(e Entry) error {
	ref := e.Ref()
	if err := ref.Validate(); err != nil {
		return err
	}
	key := ref.key()
	s.mu.Lock()
	defer s.mu.Unlock()
	old, existed := s.entries[key]
	if existed {
		if old.Storage != e.Storage {
			s.indexRemoveStorageLocked(old.Storage, key)
		}
	} else {
		s.indexAddFileLocked(key, e)
	}
	s.indexAddStorageLocked(key, e)
	s.entries[key] = cloneEntry(e)
	s.touchAccessLocked(key, e.AccessAt)
	s.markDirtyLocked()
	return nil
}

// UpdateAccess 只更新内存中的 accessAt（LRU 访问聚合），实际落盘由周期性合并落盘完成。
//
// **不标记主快照 dirty、不推进 rev**：纯读命中因此不会让每个落盘周期重写整库（P1-6）。
// access 经独立的 `<pool>.access.json` 落盘，丢失只影响 LRU 精度。
//
// 秒级节流：同一秒内的重复命中不重复更新——热门条目每个请求都改一次会在热路径上放大
// 写锁竞争，而 LRU 只需要秒级精度。at 应传 Unix 秒。
//
// 条目不存在时为空操作（不会凭空创建记录）。
func (s *Store) UpdateAccess(ref EntryRef, at int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := ref.key()
	e, ok := s.entries[key]
	if !ok {
		return
	}
	if e.AccessAt >= at {
		return
	}
	e.AccessAt = at
	s.entries[key] = e
	s.touchAccessLocked(key, at)
}

// touchAccessLocked 同步 access 侧表并在值前进时标脏（调用方须持有写锁）。
func (s *Store) touchAccessLocked(key string, at int64) {
	if at <= 0 {
		return
	}
	if s.access == nil {
		s.access = make(map[string]int64)
	}
	if s.access[key] >= at {
		return
	}
	s.access[key] = at
	s.accessDirty = true
	s.accessRev++
}

// Delete 从状态库移除条目（仅内存；Flush 后持久化）。条目不存在时为空操作。
func (s *Store) Delete(ref EntryRef) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := ref.key()
	old, ok := s.entries[key]
	if !ok {
		return
	}
	delete(s.entries, key)
	s.indexRemoveStorageLocked(old.Storage, key)
	s.indexRemoveFileLocked(key, old)
	if _, had := s.access[key]; had {
		delete(s.access, key)
		s.accessDirty = true
		s.accessRev++
	}
	s.markDirtyLocked()
}

// Snapshot 返回全部条目的独立副本，按稳定键排序（落盘输出确定、便于测试对比）。
//
// 这是**全表克隆 + 排序**：只有诊断/落盘/聚合等非热路径可以调用；淘汰/核对/失效的候选
// 汇总必须走 Range（不排序、不构造键）或 Keys/KeysByStorage/KeysForFile（只取键）。
func (s *Store) Snapshot() []Entry {
	start := time.Now()
	s.mu.RLock()
	out := s.snapshotReadLocked()
	s.mu.RUnlock()
	s.snapCalls.Add(1)
	d := time.Since(start).Nanoseconds()
	s.snapNanos.Add(d)
	atomicMax(&s.snapMaxNanos, d)
	return out
}

// Range 按**未排序**顺序迭代全部条目的独立副本；fn 返回 false 提前结束。
//
// 与 Snapshot 的区别只在「不排序」：淘汰/核对/失效的候选汇总用它，避免把 O(n log n)
// 的键构造与排序压进锁内（P0-2/P1-3）。fn 在状态库读锁内执行，**不得**回调 Put/Delete/
// UpdateAccess（会自锁）；需要改状态时先收集键，迭代结束后再改。
//
// 成本说明：仍会对每条 `cloneEntry`（防调用方改写内部 Part 指针），因此是一次 O(条目数)
// 的只读遍历；它只用于低频后台轮次，不在命中读热路径上。
func (s *Store) Range(fn func(Entry) bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.entries {
		if !fn(cloneEntry(e)) {
			return
		}
	}
}

// getByKey 按稳定键取条目副本（内部用：键来自 Keys*/Range 的派生索引，避免重建 EntryRef）。
func (s *Store) getByKey(key string) (Entry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.entries[key]
	if !ok {
		return Entry{}, false
	}
	return cloneEntry(e), true
}

// Keys 返回全部条目的稳定键（升序独立副本）：淘汰/核对候选在锁内只取键，Entry 详情
// 在锁外 Get，避免把全表克隆压在池锁上（P0-2）。
func (s *Store) Keys() []string {
	return s.sortedKeysCopy(-1)
}

// KeysByStorage 返回落在指定盘上的条目稳定键（按全局键序）。
func (s *Store) KeysByStorage(idx int) []string {
	return s.sortedKeysCopy(idx)
}

// sortedKeysCopy 返回排序键副本；idx>=0 时只取该盘条目（排序在**锁外**完成）。
func (s *Store) sortedKeysCopy(idx int) []string {
	s.mu.RLock()
	out := make([]string, 0, len(s.entries))
	for key, e := range s.entries {
		if idx >= 0 && e.Storage != idx {
			continue
		}
		out = append(out, key)
	}
	s.mu.RUnlock()
	sort.Strings(out)
	return out
}

// KeysForFile 返回同一 (owner, volume, path) 下全部条目的稳定键（完整条目 + 全部窗口部分
// 条目）。组大小通常是个位数，核对/失效按组取数因此与总条目数**解耦**（P1-3）。
// KeyCountForFile 返回同一 (owner, volume, path) 下的条目数（O(1)，不构造键集）。
//
// 供淘汰复核做「组在锁外收集后是否新增成员」的判定：键唯一 ⇒ 「计数相同且旧键全在」
// 即无新成员。调用方不得据此替代 KeyForFile 的取数语义。
func (s *Store) KeyCountForFile(owner, volume, path string) int {
	key := affinityKey{owner: owner, volume: volume, path: path}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.byFile[key])
}

func (s *Store) KeysForFile(owner, volume, path string) []string {
	s.keysForFileCalls.Add(1)
	key := affinityKey{owner: owner, volume: volume, path: path}
	s.mu.RLock()
	set := s.byFile[key]
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	s.mu.RUnlock()
	sort.Strings(out) // 组内确定性（条目数极少，代价可忽略）
	return out
}

// Len 返回条目数。
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.entries)
}

// Generation 返回条目集的变更代数：每次 Put/Delete 递增（UpdateAccess 不再推进，纯读
// 不会使按代缓存的聚合快照失效）。受 RLock 保护，只增不减；进程重启归零。
func (s *Store) Generation() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rev
}

// Layout 返回条目物理布局版本（0=旧布局，1=卷名段布局）。
//
// known=false 表示清单缺失/损坏、布局无法判定（调用方不得据此做启发式删除）。
func (s *Store) Layout() (layout int, known bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.layout, s.layoutKnown
}

// SetLayout 记录物理布局版本并标记主快照待落盘（下一次 Flush 写入清单）。
//
// 由启动重建在一次性迁移完成后调用；`layoutKnown` 同步置 true（此后布局已确定）。
func (s *Store) SetLayout(layout int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.layout == layout && s.layoutKnown {
		return
	}
	s.layout = layout
	s.layoutKnown = true
	s.markDirtyLocked()
}

// currentLayout 返回写入清单的布局版本（调用方须持有读锁或处于写盘临界区）。
func (s *Store) currentLayout() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.layout
}

// Dirty 报告是否存在尚未落盘的变更（主快照或 access 侧文件）。
func (s *Store) Dirty() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dirty || s.accessDirty
}

// FlushCount 返回本 Store 实例主快照实际写盘的次数（合并落盘观测/诊断点）。
func (s *Store) FlushCount() uint64 {
	return s.flushes.Load()
}

// AccessFlushCount 返回 access 侧文件实际写盘次数。
func (s *Store) AccessFlushCount() uint64 {
	return s.accessFlushes.Load()
}

// FlushMetrics 是状态库写盘/快照的进程内观测值（供池指标渲染）。
type FlushMetrics struct {
	Flushes          uint64
	AccessFlushes    uint64
	FlushNanos       int64
	FlushMaxNanos    int64
	SnapshotCalls    uint64
	SnapshotNanos    int64
	SnapshotMaxNanos int64
}

// Metrics 返回状态库的观测快照。
func (s *Store) Metrics() FlushMetrics {
	if s == nil {
		return FlushMetrics{}
	}
	return FlushMetrics{
		Flushes:          s.flushes.Load(),
		AccessFlushes:    s.accessFlushes.Load(),
		FlushNanos:       s.flushNanos.Load(),
		FlushMaxNanos:    s.flushMaxNanos.Load(),
		SnapshotCalls:    s.snapCalls.Load(),
		SnapshotNanos:    s.snapNanos.Load(),
		SnapshotMaxNanos: s.snapMaxNanos.Load(),
	}
}
