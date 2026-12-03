// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 落盘（Flush/writeMainSnapshot/writeAccessSnapshot/清理陈旧分片）（state.go 拆分，2026-12，纯搬移）。
package cache

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Flush 把内存状态原子落盘。无变更时为空操作。
//
// 主快照 = 分片 + awaiting_upload 侧文件 + 清单（提交点）；access 侧文件只在 accessAt 前进时才写，
// 因此**纯读命中不会重写主快照**。并发契约：Flush 可被多个 goroutine 并发调用；物理写入由
// 内部 flushMu 串行化，保证最后落盘的快照不早于任何已完成的 Put/Delete/UpdateAccess。
// 写盘期间发生的新变更会保留 dirty，由下一次 Flush 落盘。写入失败时返回错误并保留 dirty
// 标记（调用方可稍后重试）。
func (s *Store) Flush() error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	start := time.Now()

	s.mu.RLock()
	needMain := s.dirty
	needAccess := s.accessDirty
	if !needMain && !needAccess {
		s.mu.RUnlock()
		return nil
	}
	rev, accessRev := s.rev, s.accessRev
	gen := s.gen + 1
	var byStorage map[int][]Entry
	var locals []Entry
	var access []accessRecord
	if needMain {
		byStorage, locals = s.snapshotForFlushRLocked()
	}
	if needAccess {
		access = s.accessRecordsRLocked()
	}
	s.mu.RUnlock()
	if s.flushSnapshotHook != nil {
		s.flushSnapshotHook()
	}

	if needMain {
		if err := s.writeMainSnapshot(gen, byStorage, locals); err != nil {
			return err
		}
		s.flushes.Add(1)
	}
	if needAccess {
		if err := s.writeAccessSnapshot(access); err != nil {
			return err
		}
		s.accessFlushes.Add(1)
	}

	d := time.Since(start).Nanoseconds()
	s.flushNanos.Add(d)
	atomicMax(&s.flushMaxNanos, d)

	s.mu.Lock()
	// 仅当写盘期间没有新变更时才清掉 dirty，避免把并发 Put 的脏状态误标为已落盘。
	if s.rev == rev {
		s.dirty = false
	}
	if s.accessRev == accessRev {
		s.accessDirty = false
	}
	if needMain && gen > s.gen {
		s.gen = gen
	}
	s.mu.Unlock()
	return nil
}

// writeMainSnapshot 按 **awaiting_upload 侧文件 → 分片 → 清单** 的顺序落盘，最后尽力清理不再
// 被引用的旧分片。
//
// 提交点语义（收窄）：清单只对「**分片名集合**」构成提交点。侧文件先于分片落盘且携带代数
// 与「完整键集」语义（清单同时写 locals_complete），载入时只有清单与侧文件**健康且同代**
// 才以侧文件为准；其余组合保守合并（出现即 awaiting_upload）。因此崩溃在任意两次写之间都不会
// 把已转 clean 的条目复活为 awaiting_upload，也不会丢掉唯一本地副本。
func (s *Store) writeMainSnapshot(gen uint64, byStorage map[int][]Entry, locals []Entry) error {
	localData, err := json.Marshal(snapshotFile{Version: stateSnapshotVersion, Gen: gen, LocalsComplete: true, Entries: locals})
	if err != nil {
		return fmt.Errorf("cache: 序列化 awaiting_upload 侧文件: %w", err)
	}
	if werr := writeStateFileAtomic(s.localOnlyPath(), s.tempPrefix, localData); werr != nil {
		return werr
	}
	indexes := make([]int, 0, len(byStorage))
	for idx := range byStorage {
		indexes = append(indexes, idx)
	}
	sort.Ints(indexes)
	dir := filepath.Dir(s.path)
	shards := make([]string, 0, len(indexes))
	for _, idx := range indexes {
		data, merr := json.Marshal(snapshotFile{Version: stateSnapshotVersion, Gen: gen, Entries: byStorage[idx]})
		if merr != nil {
			return fmt.Errorf("cache: 序列化状态分片 %d: %w", idx, merr)
		}
		name := s.shardName(idx)
		if werr := writeStateFileAtomic(filepath.Join(dir, name), s.tempPrefix, data); werr != nil {
			return werr
		}
		shards = append(shards, name)
	}
	manifest, err := json.Marshal(stateManifest{
		Version: stateSnapshotVersion, Gen: gen, LocalsComplete: true, Layout: s.currentLayout(), Shards: shards,
	})
	if err != nil {
		return fmt.Errorf("cache: 序列化状态清单: %w", err)
	}
	if werr := writeStateFileAtomic(s.path, s.tempPrefix, manifest); werr != nil {
		return werr
	}
	s.removeStaleShards(shards)
	s.removeLegacyShards()
	return nil
}

// removeLegacyShards 删除旧平铺布局（v2）清单点名的分片文件（升级后一次性回收）。
//
// **只按文件名删是不安全的**：池名允许 `.`，兄弟池 `p.s0` 的主清单就叫 `p.s0.json`，
// 与本池 `p` 的 v2 分片 0 同名。因此删除前必须**解码目标**：仅当它是 v2 分片
// （`version==2` 且不含 `shards` 字段）才删；v2/v3 清单（含 `shards`）一律保留。
// 失败只告警。
func (s *Store) removeLegacyShards() {
	if len(s.legacyShards) == 0 {
		return
	}
	dir := filepath.Dir(s.path)
	removed := 0
	for _, name := range s.legacyShards {
		full := filepath.Join(dir, name)
		if !isLegacyFlatShard(full) {
			continue
		}
		if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.warn("清理旧版平铺分片失败", "shard", name, "error", err)
			continue
		}
		removed++
	}
	if removed > 0 {
		s.warn("已回收旧版平铺布局的状态分片（升级到分片子目录布局）", "removed", removed)
	}
	s.legacyShards = nil
}

// isLegacyFlatShard 报告 path 的内容是否是**旧平铺分片**（而非任何池的主清单）：
// `version==2` 且不含 `shards` 字段。读取失败/内容不可判定 ⇒ 不删（安全侧失败）。
func isLegacyFlatShard(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	// limit=1：只解出版本与首个条目键，既能拿到 `shards` 是否出现，又不会整片读入内存。
	// 解码错误一律不删：截断在 `shards` 之前的 v2 清单会呈现 `version==2 && !shardsSeen`，
	// 若忽略 error 就会被误当成旧分片删除（「读取失败 ⇒ 不删」必须由代码保证，而非假设）。
	data, derr := decodeEntryFile(f, 1)
	if derr != nil {
		return false
	}
	return data.version == stateLegacyFlatVersion && !data.shardsSeen
}

// filterLegacyShardNames 从旧版清单的分片名单里筛出「本池平铺分片」形态的文件名：
// `<base>.s<规范十进制>.json`（防清单被篡改指向其它文件）。statePath 是本池清单路径。
func filterLegacyShardNames(names []string, statePath string) []string {
	prefix := filepath.Base(stateBasePath(statePath)) + ".s"
	out := make([]string, 0, len(names))
	for _, name := range names {
		if name == "" || filepath.Base(name) != name || strings.ContainsAny(name, `/\`) {
			continue
		}
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		stem := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".json")
		idx, err := strconv.Atoi(stem)
		if err != nil || idx < 0 || strconv.Itoa(idx) != stem {
			continue
		}
		out = append(out, name)
	}
	return out
}

// writeAccessSnapshot 写 access 侧文件（条目按稳定键排序，输出确定）。
func (s *Store) writeAccessSnapshot(access []accessRecord) error {
	data, err := json.Marshal(accessFile{Version: stateSnapshotVersion, Access: access})
	if err != nil {
		return fmt.Errorf("cache: 序列化 access 侧文件: %w", err)
	}
	return writeStateFileAtomic(s.accessPath(), s.tempPrefix, data)
}

// removeStaleShards 删除上次载入但本次不再引用的分片文件（尽力而为：失败只告警）。
func (s *Store) removeStaleShards(current []string) {
	if len(s.loadedShards) == 0 {
		return
	}
	keep := make(map[string]struct{}, len(current))
	for _, name := range current {
		keep[name] = struct{}{}
	}
	dir := filepath.Dir(s.path)
	for name := range s.loadedShards {
		if _, ok := keep[name]; ok {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.warn("清理旧状态分片失败", "shard", name, "error", err)
		}
	}
	s.loadedShards = keep
}

// snapshotForFlushRLocked 在**读锁**下构造可落盘的条目分组：按盘分片的主条目 + awaiting_upload
// 独立条目（各自按键升序，输出确定）。主快照条目一律清空 AccessAt（由 access 侧文件承载）。
//
// 关键：排序在本地键切片上完成，**不改动任何 Store 共享缓存**；克隆 + 排序都在 RLock 下，
// 读者（Get/Lookup）可并发进行，只有写者（Put/Delete）短暂等待——旧实现把这一步放在写锁内，
// 会让大池淘汰末尾的同步 Flush 独占整池。
func (s *Store) snapshotForFlushRLocked() (map[int][]Entry, []Entry) {
	keys := make([]string, 0, len(s.entries))
	for key := range s.entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	byStorage := make(map[int][]Entry, len(s.byStorage))
	locals := make([]Entry, 0)
	for _, key := range keys {
		e, ok := s.entries[key]
		if !ok {
			continue
		}
		e.AccessAt = 0
		e = cloneEntry(e)
		if e.State == StateAwaitingUpload {
			locals = append(locals, e)
			continue
		}
		byStorage[e.Storage] = append(byStorage[e.Storage], e)
	}
	return byStorage, locals
}

// accessRecordsRLocked 返回 access 侧记录（只含 >0，按稳定键排序）。调用方须持有读锁。
func (s *Store) accessRecordsRLocked() []accessRecord {
	out := make([]accessRecord, 0, len(s.access))
	for key, at := range s.access {
		if at <= 0 {
			continue
		}
		out = append(out, accessRecord{Key: key, At: at})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// snapshotReadLocked 返回排序后的条目副本（调用方须持有读锁；排序只在本地键切片上进行）。
func (s *Store) snapshotReadLocked() []Entry {
	keys := make([]string, 0, len(s.entries))
	for key := range s.entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]Entry, 0, len(keys))
	for _, key := range keys {
		if e, ok := s.entries[key]; ok {
			out = append(out, cloneEntry(e))
		}
	}
	return out
}

// indexAddStorageLocked / indexRemoveStorageLocked 维护「盘索引 → 键集合」。
func (s *Store) indexAddStorageLocked(key string, e Entry) {
	set := s.byStorage[e.Storage]
	if set == nil {
		set = make(map[string]struct{})
		s.byStorage[e.Storage] = set
	}
	set[key] = struct{}{}
}

func (s *Store) indexRemoveStorageLocked(idx int, key string) {
	if set := s.byStorage[idx]; set != nil {
		delete(set, key)
		if len(set) == 0 {
			delete(s.byStorage, idx)
		}
	}
}

// indexAddFileLocked / indexRemoveFileLocked 维护「文件级键 → 条目键集合」。
func (s *Store) indexAddFileLocked(key string, e Entry) {
	ak := affinityKey{owner: e.Owner, volume: e.Volume, path: e.Path}
	set := s.byFile[ak]
	if set == nil {
		set = make(map[string]struct{})
		s.byFile[ak] = set
	}
	set[key] = struct{}{}
}

func (s *Store) indexRemoveFileLocked(key string, e Entry) {
	ak := affinityKey{owner: e.Owner, volume: e.Volume, path: e.Path}
	if set := s.byFile[ak]; set != nil {
		delete(set, key)
		if len(set) == 0 {
			delete(s.byFile, ak)
		}
	}
}

// markDirtyLocked 标记主快照与磁盘不一致（调用方须持有写锁）。
func (s *Store) markDirtyLocked() {
	s.dirty = true
	s.rev++
}
