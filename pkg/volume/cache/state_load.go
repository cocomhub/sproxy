// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 加载与合并（loadMain/loadShards/loadSideEntries/合并策略）（state.go 拆分，2026-12，纯搬移）。
package cache

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
)

// load 载入清单 + 分片 + awaiting_upload/access 侧文件；损坏一律降级（仅告警，保留已解出部分）。
//
// awaiting_upload 的权威来源由 resolveAwaitingUpload 判定：只有「清单健康 + 声明 locals_complete +
// 侧文件健康且**代数相同**」才以侧文件为完整键集（缺席 = 非 awaiting_upload）；其余任何组合都
// 走保守合并（出现即 awaiting_upload），绝不静默判 clean、也绝不丢弃非空侧文件。
func (s *Store) load() error {
	main, err := s.loadMain()
	if err != nil {
		return err
	}
	side := s.loadSideEntries(s.localOnlyPath())
	s.resolveAwaitingUpload(main, side)
	s.loadAccess()
	s.rebuildIndexesLocked()
	return nil
}

// mainSnapshotInfo 是清单载入的健康状况与代数（healthy=false 时 gen 置 0，不参与代数比较）。
type mainSnapshotInfo struct {
	gen            uint64
	localsComplete bool
	healthy        bool
}

// sideSnapshotInfo 是 awaiting_upload 侧文件的载入状况。
type sideSnapshotInfo struct {
	gen      uint64
	entries  []Entry
	complete bool
}

// resolveAwaitingUpload 依据清单/侧文件的健康状况与代数决定 awaiting_upload 的权威来源。
func (s *Store) resolveAwaitingUpload(main mainSnapshotInfo, side sideSnapshotInfo) {
	if sideIsAuthoritative(main, side) {
		s.applyAuthoritativeSide(side.entries)
		return
	}
	s.mergeSideProtectively(main, side)
}

// sideIsAuthoritative 报告侧文件是否可作为**该代完整 awaiting_upload 键集**：清单健康且声明
// complete、侧文件健康，且两者代数相同（写序保证它们同属一次 Flush）。
func sideIsAuthoritative(main mainSnapshotInfo, side sideSnapshotInfo) bool {
	return main.healthy && main.localsComplete && side.complete && side.gen == main.gen
}

// applyAuthoritativeSide 以完整 side 键集为准：缺席的 awaiting_upload 降为 unverified
// （由核对/补传重新判定，绝不静默判 clean），随后把 side 条目覆盖/合并进状态库。
func (s *Store) applyAuthoritativeSide(entries []Entry) {
	sideKeys := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		sideKeys[e.Ref().key()] = struct{}{}
	}
	downgraded := 0
	for key, e := range s.entries {
		if e.State != StateAwaitingUpload {
			continue
		}
		if _, ok := sideKeys[key]; ok {
			continue
		}
		e.State = StateUnverified
		s.entries[key] = e
		downgraded++
	}
	if downgraded > 0 {
		s.warn("awaiting_upload 侧文件（同代完整键集）未包含的条目已降为 unverified", "count", downgraded)
	}
	s.mergeEntries(entries, filepath.Base(s.localOnlyPath()))
}

// mergeSideProtectively 在无法确认 side 为「同代完整键集」时保守合并，绝不因代数不确定或
// 清单损坏而丢弃唯一副本。
//
// **回滚方向**（清单健康且侧文件代数更旧：侧文件落后于已提交的分片）：合并后把这些键一律
// 降为 `unverified`——保留数据（不丢），但**不得直接 awaiting_upload**（那会把已转 clean 的条目
// 复活为可上传状态，进而覆盖远端更新版本），也不得判 clean；由后台核对/补传重新判定。
func (s *Store) mergeSideProtectively(main mainSnapshotInfo, side sideSnapshotInfo) {
	if len(side.entries) == 0 {
		return
	}
	if main.healthy && side.gen < main.gen {
		s.mergeEntries(side.entries, filepath.Base(s.localOnlyPath()))
		s.downgradeMergedToUnverified(side.entries)
		s.warn("awaiting_upload 侧文件比清单陈旧（回滚方向），相关条目已降为 unverified（保留数据，待核对重判）",
			"side_gen", side.gen, "manifest_gen", main.gen, "entries", len(side.entries))
		return
	}
	if main.healthy && side.gen != main.gen {
		s.warn("awaiting_upload 侧文件与清单代数不同，按保守合并恢复（出现即 awaiting_upload）",
			"side_gen", side.gen, "manifest_gen", main.gen)
	}
	s.mergeEntries(side.entries, filepath.Base(s.localOnlyPath()))
}

// downgradeMergedToUnverified 把刚合并进来的记录中仍为 awaiting_upload 的项降为 unverified。
func (s *Store) downgradeMergedToUnverified(entries []Entry) {
	for _, e := range entries {
		key := e.Ref().key()
		cur, ok := s.entries[key]
		if !ok || cur.State != StateAwaitingUpload {
			continue
		}
		cur.State = StateUnverified
		s.entries[key] = cur
	}
}

// loadMain 载入主快照：v2 清单 + 分片，或兼容旧版 v1 单文件；返回清单健康状况与代数。
//
// 只有「解码成功且版本为当前 schema」才视为健康并参与代数比较：清单损坏/版本不符时返回
// gen=0 且不推进本 Store 的代数——否则损坏的清单可能把非空的 awaiting_upload 侧文件误判为
// 「陈旧」而丢弃（丢唯一副本，安全方向反了）。
func (s *Store) loadMain() (mainSnapshotInfo, error) {
	f, err := os.Open(s.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// 无状态库：物理布局**不可判定**（可能是全新池，也可能是状态库丢失而盘上仍
			// 有旧布局文件）。交由启动重建做探测：盘上无旧布局候选 ⇒ 认定新布局；
			// 有候选 ⇒ 保持 layout=0，下次以可判定的状态重试（绝不按启发式误搬/误删）。
			return mainSnapshotInfo{}, nil
		}
		return mainSnapshotInfo{}, fmt.Errorf("cache: 打开状态库 %q: %w", s.path, err)
	}
	data, derr := decodeEntryFile(f, maxSnapshotEntries)
	_ = f.Close()
	if derr != nil {
		s.warn("缓存状态库解析中途失败，保留已解出的条目", "error", derr,
			"version", data.version, "decoded", len(data.entries))
	}
	if data.truncated {
		s.warn("缓存状态库条目数超过上限，保留已解出的条目", "limit", maxSnapshotEntries,
			"decoded", len(data.entries))
	}
	switch {
	case derr != nil:
		// 清单损坏：代数不可信（gen=0），不推进本 Store 代数；awaiting_upload 交由保守合并恢复。
		return mainSnapshotInfo{}, nil
	case data.version == stateSnapshotVersion:
		s.noteGen(data.gen)
		s.layout = data.layout
		s.layoutKnown = true
		s.loadShards(data.shards)
		return mainSnapshotInfo{gen: data.gen, localsComplete: data.localsComplete, healthy: true}, nil
	case data.version == stateLegacyVersion:
		s.noteGen(data.gen)
		s.mergeEntries(data.entries, "legacy")
		return mainSnapshotInfo{gen: data.gen}, nil
	default:
		s.warn("缓存状态库版本不兼容，按空库启动（旧版分片布局的元数据由启动重建恢复；"+
			"awaiting_upload 由侧文件保守合并保护）", "version", data.version)
		if data.version == stateLegacyFlatVersion {
			// 旧平铺分片（`<base>.s<N>.json`）由本池自己的清单点名，升级后一次性回收：
			// 否则这些死文件（可能数十~上百 MiB）会永久留在状态目录。
			s.legacyShards = filterLegacyShardNames(data.shards, s.path)
		}
		return mainSnapshotInfo{}, nil
	}
}

// noteGen 记录已见到的最大快照代数（下次 Flush 在其上 +1）。
func (s *Store) noteGen(gen uint64) {
	if gen > s.gen {
		s.gen = gen
	}
}

// loadShards 载入清单列出的分片（非法名一律跳过，防清单被篡改指向同目录其它文件）。
func (s *Store) loadShards(shards []string) {
	dir := filepath.Dir(s.path)
	s.loadedShards = make(map[string]struct{}, len(shards))
	for _, name := range shards {
		if !s.validShardName(name) {
			s.warn("状态清单含非法分片名，已跳过", "shard", name)
			continue
		}
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			s.warn("状态分片不可打开，已跳过", "shard", name, "error", err)
			continue
		}
		data, derr := decodeEntryFile(f, maxSnapshotEntries)
		_ = f.Close()
		// 只在「解码成功但版本不符」时整片跳过；解码**中途失败**时保留已解出的前缀
		// （缓存元数据可重建，已解析的条目无需丢弃）。
		if derr == nil && data.version != stateSnapshotVersion {
			s.warn("状态分片版本不兼容，已跳过", "shard", name, "version", data.version)
			continue
		}
		if data.version == stateSnapshotVersion {
			s.noteGen(data.gen)
		}
		if derr != nil {
			s.warn("状态分片解析中途失败，保留已解出的条目", "shard", name, "error", derr,
				"version", data.version, "decoded", len(data.entries))
		}
		if data.truncated {
			s.warn("状态分片条目数超过上限，保留已解出的条目", "shard", name,
				"limit", maxSnapshotEntries, "decoded", len(data.entries))
		}
		s.mergeEntries(data.entries, name)
		s.loadedShards[name] = struct{}{}
	}
}

// loadSideEntries 解析独立小文件条目（awaiting_upload）并返回其代数与健康状况；合并与降级
// 由 resolveAwaitingUpload 依据「清单/侧文件是否健康且同代」决定。
//
// 这是「无论主库多大/损坏，awaiting_upload 永不丢失」的保证：侧文件与主快照分开写；载入采用
// 保守合并（见 resolveAwaitingUpload），不会因代数不确定而丢弃唯一副本。
func (s *Store) loadSideEntries(path string) sideSnapshotInfo {
	f, err := os.Open(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.warn("缓存状态侧文件不可打开，已跳过", "side", path, "error", err)
		}
		return sideSnapshotInfo{}
	}
	data, derr := decodeEntryFile(f, maxSnapshotEntries)
	_ = f.Close()
	if derr != nil || data.version != stateSnapshotVersion {
		if derr != nil {
			s.warn("缓存状态侧文件解析中途失败，保留已解出的条目", "side", path, "error", derr,
				"decoded", len(data.entries))
		}
		if derr == nil {
			s.warn("缓存状态侧文件版本不兼容，按保守合并处理", "version", data.version)
		}
		return sideSnapshotInfo{entries: data.entries, complete: false}
	}
	s.noteGen(data.gen)
	if data.truncated {
		s.warn("缓存状态侧文件条目数超过上限，保留已解出的条目", "side", path,
			"limit", maxSnapshotEntries, "decoded", len(data.entries))
		return sideSnapshotInfo{gen: data.gen, entries: data.entries, complete: false}
	}
	// 完整性必须由**侧文件自身**声明：未声明完整的侧文件不构成「缺席 = 非 awaiting_upload」
	// 的依据（否则把非完整快照当权威会误降其它 awaiting_upload）。
	return sideSnapshotInfo{gen: data.gen, entries: data.entries, complete: data.localsComplete}
}

// loadAccess 载入 accessAt 侧文件（可丢失：只影响 LRU 精度）。
func (s *Store) loadAccess() {
	f, err := os.Open(s.accessPath())
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.warn("缓存 access 侧文件不可打开，已跳过", "error", err)
		}
		return
	}
	defer func() { _ = f.Close() }()
	var af accessFile
	if derr := json.NewDecoder(f).Decode(&af); derr != nil {
		s.warn("缓存 access 侧文件解析失败，已跳过", "error", derr)
		return
	}
	if af.Version < stateLegacyVersion || af.Version > stateSnapshotVersion {
		s.warn("缓存 access 侧文件版本不兼容，已跳过", "version", af.Version)
		return
	}
	for _, rec := range af.Access {
		if rec.At <= 0 {
			continue
		}
		e, ok := s.entries[rec.Key]
		if !ok {
			continue // 条目已不存在：access 记录无意义
		}
		if rec.At > e.AccessAt {
			e.AccessAt = rec.At
			s.entries[rec.Key] = e
		}
	}
}

// mergeEntries 校验并合并一批条目（先到者先入，后者覆盖同键）。
func (s *Store) mergeEntries(entries []Entry, source string) {
	var dropped int
	for _, e := range entries {
		if err := e.Ref().Validate(); err != nil {
			dropped++
			continue
		}
		s.entries[e.Ref().key()] = cloneEntry(e)
	}
	if dropped > 0 {
		s.warn("缓存状态文件含非法条目，已跳过", "source", source, "dropped", dropped)
	}
}

// rebuildIndexesLocked 依据 entries 重建全部派生索引（仅载入阶段调用，无并发）。
func (s *Store) rebuildIndexesLocked() {
	s.byStorage = make(map[int]map[string]struct{}, len(s.entries))
	s.byFile = make(map[affinityKey]map[string]struct{}, len(s.entries))
	if s.access == nil {
		s.access = make(map[string]int64, len(s.entries))
	}
	for key, e := range s.entries {
		s.indexAddStorageLocked(key, e)
		s.indexAddFileLocked(key, e)
		if e.AccessAt > 0 && e.AccessAt > s.access[key] {
			s.access[key] = e.AccessAt
		}
	}
}

// warn 输出状态库告警（快照是加速层，损坏只降级不影响正确性）。
func (s *Store) warn(msg string, args ...any) {
	logger := s.log
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn(msg, append([]any{"path", s.path}, args...)...)
}
