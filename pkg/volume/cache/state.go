// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 状态库是**多文件快照**（无 WAL）：
//
//   - `<pool>.json`            清单（manifest）：版本 + 代数 + 分片名单 + `locals_complete`；
//   - `<pool>.d/<N>.json`      主快照分片（**独立子目录**，与任何池的主文件名不同域），按
//     `Entry.Storage`（盘索引）切分，降低单文件规模；
//   - `<pool>.localonly.json`  `local_only` 条目的**独立小文件**（该代完整的 local_only
//     键集，唯一本地副本，永不因主库过大/损坏而丢弃）；
//   - `<pool>.access.json`     `accessAt` 侧文件（LRU 依据，可丢失；纯读不再重写主快照）。
//
// 所有文件都是同目录 tmp + rename 原子替换（0600）。写序为
// **local_only 侧文件 → 分片 → 清单**；清单只对「分片名集合」构成提交点，各文件携带快照
// 代际 gen，载入时据此判定 local_only 的权威来源（见 load / resolveLocalOnly）。
//
// 载入采用**流式解码**并带条数上限：超限/中途损坏时**保留已解出的条目**并告警，绝不整库
// 丢弃（历史事故：40 万条目 78 MiB > 64 MiB 上限 ⇒ 空库 ⇒ 重建把 local_only 变
// unverified+Rebuilt ⇒ 幽灵保护永久拒绝补传）。
const (
	// stateSnapshotVersion 是当前快照 schema 版本；清单/分片/侧文件都写该版本。
	// v3 起分片迁入独立子目录 `<pool>.d/`（v2 的平铺 `<pool>.s<N>.json` 与兄弟池主文件名
	// 同域，存在 parser differential）并加入 `locals_complete` 与快照代际语义。升级时
	// v2 清单按不兼容处理：元数据由启动重建恢复，local_only 由侧文件保守合并保护。
	stateSnapshotVersion = 3
	// stateLegacyVersion 是旧的单文件快照版本（`{"version":1,"entries":[...]}`），
	// 首次启动时兼容读取并迁移到当前 schema。
	stateLegacyVersion = 1
	// stateLegacyFlatVersion 是「平铺分片」布局的 schema 版本（`<base>.s<N>.json`）。
	// 它已升级为 `<base>.d/<N>.json`（与兄弟池主文件名不同域），清单按不兼容处理，其分片
	// 文件在首次升级落盘后一次性回收。
	stateLegacyFlatVersion = 2
	// maxSnapshotEntries 是单文件载入的条目数上限（防被注入超大 JSON 的 OOM）：
	// 超限时**保留已解出的条目**并告警，不像旧实现那样整库丢弃。
	maxSnapshotEntries = 2_000_000
	// stateTempBase 是快照临时文件名的公共前缀；临时文件名还要嵌入**本池标识**
	// （见 stateTempPrefix），使重建清理只命中自己的残留，不波及同目录其它池的临时文件。
	stateTempBase = ".cache-state-"
	// stateTempSuffix 是快照临时文件后缀。
	stateTempSuffix = ".tmp"
	// stateTempTagMaxLen 限制嵌入文件名的池标识长度（连同前后缀与随机段后仍远小于段名上限）。
	stateTempTagMaxLen = 32
	// stateTempTagHashLen 是池标识退化为哈希时的 hex 字符数（4 字节）。
	stateTempTagHashLen = 8
)

// snapshotFile 是分片/side 文件/旧版单文件共用的落盘 JSON 形态。
//
// Entries 用切片而非「键 → 条目」map：条目的稳定键含 NUL 分隔符，切片 + 稳定排序
// 让快照对人类与 diff 友好，也避免 JSON 键转义带来的读噪声。分片与 local_only/access
// 文件的条目都按稳定键升序写出（结果确定）。
type snapshotFile struct {
	Version int    `json:"version"`
	Gen     uint64 `json:"gen,omitempty"`
	// LocalsComplete 只对 local_only 侧文件有意义：true 表示 Entries 是**该代完整的
	// local_only 键集**（缺席 = 非 local_only）。
	LocalsComplete bool    `json:"locals_complete,omitempty"`
	Entries        []Entry `json:"entries"`
}

// stateManifest 是主快照的清单（`<pool>.json`）。Shards 是**相对状态目录**的分片名
// （`<base>.d/<N>.json`），使状态目录整体搬迁后仍可用。清单只对「分片名集合」构成提交点：
// manifest rename 成功即代表该版本全部分片已落盘。LocalsComplete 表示同代的 local_only 侧
// 文件是**完整键集**（缺席 = 非 local_only），供载入判定权威来源。
//
// Layout 是缓存条目的**物理布局版本**：0（缺省）= 旧布局（物理名不含卷名段），1 = 布局 v1
// （`<卷名>/<路径>`，部分条目 `.sproxy-parts/<卷名>/...`）。它不 bump schema 版本——旧快照
// 缺该字段即按 0 读入，启动重建据此执行一次性迁移（见 rebuild.go 的 migrateLayout）。
// `decodeField` 对未知字段一律跳过，因此旧版本程序读到带 layout 的新快照也只会忽略它。
type stateManifest struct {
	Version        int      `json:"version"`
	Gen            uint64   `json:"gen,omitempty"`
	LocalsComplete bool     `json:"locals_complete,omitempty"`
	Layout         int      `json:"layout,omitempty"`
	Shards         []string `json:"shards"`
}

// accessFile 是 `accessAt` 侧文件（`<pool>.access.json`）。
//
// 与主快照分离的原因：纯读命中只推进 accessAt，若写进主快照会让每个读周期都重写整库
// （P1-6）。access 是**可丢失的 LRU 精度信息**：丢失只影响淘汰顺序，不影响条目有效性。
type accessFile struct {
	Version int            `json:"version"`
	Access  []accessRecord `json:"access"`
}

// accessRecord 是一条 accessAt 记录（键是 EntryRef 的稳定字符串）。
type accessRecord struct {
	Key string `json:"key"`
	At  int64  `json:"at"`
}

// stateFileData 是流式解码的结果（允许部分成功：err != nil 时 entries 仍保留已解出的条目）。
type stateFileData struct {
	version        int
	gen            uint64
	localsComplete bool
	// layout 是清单声明的物理布局版本（0=旧布局，1=卷名段布局）。只对清单有意义。
	layout  int
	entries []Entry
	shards  []string
	// shardsSeen 表示文件里出现过 `shards` 字段（清单），用于把「清单」与「分片」区分开
	// ——二者文件名可能因池名含 `.` 而相同（p.s0.json 既是 p 的 v2 分片 0，也是池 p.s0 的
	// 主清单），删除前必须靠内容判断归属。
	shardsSeen bool
	truncated  bool
}

// Store 是缓存条目状态的多文件快照库（并发安全）。
//
// 键是 EntryRef 的稳定字符串（Owner/Volume/Path + 可选 Part 位点），因此完整条目与
// 部分条目（以及不同窗口的部分条目）互不覆盖。写盘只发生在 Flush：分片/侧文件先写、
// 清单最后写（同目录临时文件 + rename 原子替换，0600）。不引入 WAL——快照丢失/损坏可
// 由重建流程恢复；`local_only` 的补传依据由独立 side 文件兜底。
//
// 索引（byStorage/byFile）是**内存派生数据**，维护在 Put/Delete 中；供淘汰/核对按盘或按
// 文件精确取候选，避免在池锁内做全表克隆（P0-2/P1-3）。键排序**按需在本地切片上完成**
// （读锁下），不存在共享的排序键缓存。
type Store struct {
	path string
	// tempPrefix 是本池所有状态文件共享的临时文件名前缀（清理时只命中本池残留）。
	tempPrefix string
	log        *slog.Logger
	// flushMu 串行化**物理写盘**（与 mu 分离）：Flush 在 mu 下取快照、释放 mu 后做 I/O，
	// 若不串行化，两个 Flush 可能乱序 rename——后启动者以旧快照覆盖新快照，且内存 rev
	// 已前进、dirty 被错误清除 ⇒ 更新的 Put 永不落盘。锁序恒为 flushMu → mu。
	flushMu sync.Mutex
	mu      sync.RWMutex
	entries map[string]Entry
	dirty   bool
	rev     uint64
	// access 是 accessAt 的权威内存副本（与 entries 内值同步），单独落盘。
	access      map[string]int64
	accessDirty bool
	accessRev   uint64
	// keysForFileCalls 是 `KeysForFile` 的调用计数（进程内）。仅供测试做结构性断言：
	// 淘汰路径不得按条目调用它（否则 20 万条目淘汰会因建索引/排序而退化）。
	keysForFileCalls atomic.Uint64

	// byStorage/byFile 是候选索引（值集合；顺序不承诺，取用方按需排序）。
	byStorage map[int]map[string]struct{}
	byFile    map[affinityKey]map[string]struct{}
	// loadedShards 是上次载入的清单分片名（Flush 成功后清理不再引用的旧分片）。
	loadedShards map[string]struct{}
	// legacyShards 是旧版（v2 平铺布局）清单列出的分片名：升级后它们不再被载入，
	// 首次成功落盘新布局时一次性删除（见 writeMainSnapshot）。
	legacyShards []string
	// gen 是本 Store 下一次 Flush 使用的快照代际（持久化在清单/分片/localonly 侧文件里）：
	// 载入时取各文件最大值，写盘成功后前进。用于判定 local_only 侧文件是否比清单更新
	// （写序 localonly → 分片 → 清单；崩溃时旧侧文件不得覆盖新分片）。
	gen uint64
	// layout 是条目的物理布局版本（0=旧布局，1=卷名段布局），持久化在清单里（见 stateManifest）。
	// layoutKnown 为 false 表示清单缺失/损坏、无法判定物理布局——此时启动迁移不得依据启发式
	// 删除盘上文件（安全侧：只做可证明的归属迁移）。
	layout      int
	layoutKnown bool
	// flushSnapshotHook 在 Flush 完成「读锁下取快照」之后、物理写盘之前被调用（生产恒为
	// nil）：供测试证明快照构造不需要写锁（读者持 RLock 时仍能完成）。
	flushSnapshotHook func()

	// 观测计数（原子；不参与锁序）。
	flushes       atomic.Uint64
	accessFlushes atomic.Uint64
	flushNanos    atomic.Int64
	flushMaxNanos atomic.Int64
	snapCalls     atomic.Uint64
	snapNanos     atomic.Int64
	snapMaxNanos  atomic.Int64
}

// OpenStore 打开（或惰性创建）path 处的状态库快照。
//
// 文件缺失或损坏（读失败/JSON 非法/版本不符）⇒ 返回**已成功解析的部分条目**且不报错，
// 调用方随后按重建流程处理。仅当路径为空或出现「不存在」以外的系统错误（如权限）时才返回
// 错误——那意味着状态无法被可靠加载，不应静默吞掉。
func OpenStore(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("cache: 状态库路径为空")
	}
	assertNotForeignShardPath(path)
	s := &Store{
		path:       path,
		tempPrefix: stateTempPrefix(path),
		log:        slog.Default(),
		entries:    make(map[string]Entry),
		access:     make(map[string]int64),
		byStorage:  make(map[int]map[string]struct{}),
		byFile:     make(map[affinityKey]map[string]struct{}),
		gen:        1,
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// load 载入清单 + 分片 + local_only/access 侧文件；损坏一律降级（仅告警，保留已解出部分）。
//
// local_only 的权威来源由 resolveLocalOnly 判定：只有「清单健康 + 声明 locals_complete +
// 侧文件健康且**代数相同**」才以侧文件为完整键集（缺席 = 非 local_only）；其余任何组合都
// 走保守合并（出现即 local_only），绝不静默判 clean、也绝不丢弃非空侧文件。
func (s *Store) load() error {
	main, err := s.loadMain()
	if err != nil {
		return err
	}
	side := s.loadSideEntries(s.localOnlyPath())
	s.resolveLocalOnly(main, side)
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

// sideSnapshotInfo 是 local_only 侧文件的载入状况。
type sideSnapshotInfo struct {
	gen      uint64
	entries  []Entry
	complete bool
}

// resolveLocalOnly 依据清单/侧文件的健康状况与代数决定 local_only 的权威来源。
func (s *Store) resolveLocalOnly(main mainSnapshotInfo, side sideSnapshotInfo) {
	if sideIsAuthoritative(main, side) {
		s.applyAuthoritativeSide(side.entries)
		return
	}
	s.mergeSideProtectively(main, side)
}

// sideIsAuthoritative 报告侧文件是否可作为**该代完整 local_only 键集**：清单健康且声明
// complete、侧文件健康，且两者代数相同（写序保证它们同属一次 Flush）。
func sideIsAuthoritative(main mainSnapshotInfo, side sideSnapshotInfo) bool {
	return main.healthy && main.localsComplete && side.complete && side.gen == main.gen
}

// applyAuthoritativeSide 以完整 side 键集为准：缺席的 local_only 降为 unverified
// （由核对/补传重新判定，绝不静默判 clean），随后把 side 条目覆盖/合并进状态库。
func (s *Store) applyAuthoritativeSide(entries []Entry) {
	sideKeys := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		sideKeys[e.Ref().key()] = struct{}{}
	}
	downgraded := 0
	for key, e := range s.entries {
		if e.State != StateLocalOnly {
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
		s.warn("local_only 侧文件（同代完整键集）未包含的条目已降为 unverified", "count", downgraded)
	}
	s.mergeEntries(entries, filepath.Base(s.localOnlyPath()))
}

// mergeSideProtectively 在无法确认 side 为「同代完整键集」时保守合并，绝不因代数不确定或
// 清单损坏而丢弃唯一副本。
//
// **回滚方向**（清单健康且侧文件代数更旧：侧文件落后于已提交的分片）：合并后把这些键一律
// 降为 `unverified`——保留数据（不丢），但**不得直接 local_only**（那会把已转 clean 的条目
// 复活为可上传状态，进而覆盖远端更新版本），也不得判 clean；由后台核对/补传重新判定。
func (s *Store) mergeSideProtectively(main mainSnapshotInfo, side sideSnapshotInfo) {
	if len(side.entries) == 0 {
		return
	}
	if main.healthy && side.gen < main.gen {
		s.mergeEntries(side.entries, filepath.Base(s.localOnlyPath()))
		s.downgradeMergedToUnverified(side.entries)
		s.warn("local_only 侧文件比清单陈旧（回滚方向），相关条目已降为 unverified（保留数据，待核对重判）",
			"side_gen", side.gen, "manifest_gen", main.gen, "entries", len(side.entries))
		return
	}
	if main.healthy && side.gen != main.gen {
		s.warn("local_only 侧文件与清单代数不同，按保守合并恢复（出现即 local_only）",
			"side_gen", side.gen, "manifest_gen", main.gen)
	}
	s.mergeEntries(side.entries, filepath.Base(s.localOnlyPath()))
}

// downgradeMergedToUnverified 把刚合并进来的记录中仍为 local_only 的项降为 unverified。
func (s *Store) downgradeMergedToUnverified(entries []Entry) {
	for _, e := range entries {
		key := e.Ref().key()
		cur, ok := s.entries[key]
		if !ok || cur.State != StateLocalOnly {
			continue
		}
		cur.State = StateUnverified
		s.entries[key] = cur
	}
}

// loadMain 载入主快照：v2 清单 + 分片，或兼容旧版 v1 单文件；返回清单健康状况与代数。
//
// 只有「解码成功且版本为当前 schema」才视为健康并参与代数比较：清单损坏/版本不符时返回
// gen=0 且不推进本 Store 的代数——否则损坏的清单可能把非空的 local_only 侧文件误判为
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
		// 清单损坏：代数不可信（gen=0），不推进本 Store 代数；local_only 交由保守合并恢复。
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
			"local_only 由侧文件保守合并保护）", "version", data.version)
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

// loadSideEntries 解析独立小文件条目（local_only）并返回其代数与健康状况；合并与降级
// 由 resolveLocalOnly 依据「清单/侧文件是否健康且同代」决定。
//
// 这是「无论主库多大/损坏，local_only 永不丢失」的保证：侧文件与主快照分开写；载入采用
// 保守合并（见 resolveLocalOnly），不会因代数不确定而丢弃唯一副本。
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
	// 完整性必须由**侧文件自身**声明：未声明完整的侧文件不构成「缺席 = 非 local_only」
	// 的依据（否则把非完整快照当权威会误降其它 local_only）。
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
// Existing=false 表示清单缺失/损坏、布局无法判定（调用方不得据此做启发式删除）。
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

// Flush 把内存状态原子落盘。无变更时为空操作。
//
// 主快照 = 分片 + local_only 侧文件 + 清单（提交点）；access 侧文件只在 accessAt 前进时才写，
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

// writeMainSnapshot 按 **local_only 侧文件 → 分片 → 清单** 的顺序落盘，最后尽力清理不再
// 被引用的旧分片。
//
// 提交点语义（收窄）：清单只对「**分片名集合**」构成提交点。侧文件先于分片落盘且携带代数
// 与「完整键集」语义（清单同时写 locals_complete），载入时只有清单与侧文件**健康且同代**
// 才以侧文件为准；其余组合保守合并（出现即 local_only）。因此崩溃在任意两次写之间都不会
// 把已转 clean 的条目复活为 local_only，也不会丢掉唯一本地副本。
func (s *Store) writeMainSnapshot(gen uint64, byStorage map[int][]Entry, locals []Entry) error {
	localData, err := json.Marshal(snapshotFile{Version: stateSnapshotVersion, Gen: gen, LocalsComplete: true, Entries: locals})
	if err != nil {
		return fmt.Errorf("cache: 序列化 local_only 侧文件: %w", err)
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

// snapshotForFlushRLocked 在**读锁**下构造可落盘的条目分组：按盘分片的主条目 + local_only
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
		if e.State == StateLocalOnly {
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

// stateBasePath 返回状态库主路径去掉扩展名后的前缀（分片/侧文件共用）。
func stateBasePath(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path))
}

// shardDirSuffix 是分片子目录后缀（`<base>.d`），与任何池的主文件名不同域。
const shardDirSuffix = ".d"

// shardName 返回盘索引对应的分片相对名（相对状态目录，"/" 分隔）：
// `<base>.d/<idx>.json`。
func (s *Store) shardName(idx int) string {
	return filepath.Base(stateBasePath(s.path)) + shardDirSuffix + "/" + strconv.Itoa(idx) + ".json"
}

// localOnlyPath 返回 local_only 侧文件路径。
func (s *Store) localOnlyPath() string { return stateBasePath(s.path) + ".localonly.json" }

// accessPath 返回 access 侧文件路径。
func (s *Store) accessPath() string { return stateBasePath(s.path) + ".access.json" }

// validShardName 报告清单里的分片名是否可安全读取：必须是**本池分片子目录**下的
// `<N>.json`（`<base>.d/<N>.json`），`<N>` 是规范十进制盘索引。
//
// 分片放在独立子目录而非与池主文件同域（旧形态 `<base>.s<N>.json` 恰是兄弟池 `p.s<N>`
// 的主文件名 ⇒ parser differential / 跨池污染），因此这里**拒绝**任何平铺名。
func (s *Store) validShardName(name string) bool {
	if name == "" || strings.ContainsRune(name, '\\') || strings.ContainsRune(name, 0) {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) != 2 {
		return false
	}
	if parts[0] != filepath.Base(stateBasePath(s.path))+shardDirSuffix {
		return false
	}
	stem, ok := strings.CutSuffix(parts[1], ".json")
	if !ok || stem == "" {
		return false
	}
	idx, err := strconv.Atoi(stem)
	return err == nil && idx >= 0 && strconv.Itoa(idx) == stem
}

// assertNotForeignShardPath 在启动期对「状态库路径本身是别池分片形态」给出告警：
// 父目录以 `.d` 结尾且文件名是纯数字 ⇒ 该路径看起来是某个池的分片子目录内容。
func assertNotForeignShardPath(path string) {
	dir := filepath.Base(filepath.Dir(path))
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if !strings.HasSuffix(dir, shardDirSuffix) {
		return
	}
	if _, err := strconv.Atoi(stem); err == nil {
		slog.Warn("缓存状态库路径疑似为其它池的分片文件（配置错误？），本池仍按主文件处理",
			"path", path)
	}
}

// decodeEntryFile 流式解码 {"version":N,"entries":[...],"shards":[...]}。
//
// 关键语义：**中途失败也返回已解出的条目**（调用方保留它们并告警），并受 limit 条数上限
// 保护（超限置 truncated 且停止读取）。这保证超大/部分损坏的快照不会导致整库丢弃。
func decodeEntryFile(r io.Reader, limit int) (stateFileData, error) {
	var out stateFileData
	dec := json.NewDecoder(r)
	if err := expectDelim(dec, '{', "cache: 状态文件不是 JSON 对象"); err != nil {
		return out, err
	}
	for dec.More() {
		key, err := nextFieldKey(dec)
		if err != nil {
			return out, err
		}
		truncated, err := decodeField(dec, key, limit, &out)
		if err != nil {
			return out, err
		}
		if truncated {
			return out, nil
		}
	}
	return out, nil
}

// expectDelim 读取下一个 token 并要求它是指定分隔符（否则返回 msg 描述的错误）。
func expectDelim(dec *json.Decoder, want json.Delim, msg string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != want {
		return errors.New(msg)
	}
	return nil
}

// nextFieldKey 读取对象的下一个字段名。
func nextFieldKey(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	key, _ := tok.(string)
	return key, nil
}

// decodeField 解码一个字段；truncated=true 表示 entries 达到条数上限，调用方应停止读取。
func decodeField(dec *json.Decoder, key string, limit int, out *stateFileData) (truncated bool, err error) {
	switch key {
	case "version":
		return false, dec.Decode(&out.version)
	case "gen":
		return false, dec.Decode(&out.gen)
	case "entries":
		if derr := decodeEntriesArray(dec, limit, out); derr != nil {
			return false, derr
		}
		return out.truncated, nil
	case "shards":
		out.shardsSeen = true
		return false, dec.Decode(&out.shards)
	case "locals_complete":
		return false, dec.Decode(&out.localsComplete)
	case "layout":
		return false, dec.Decode(&out.layout)
	default:
		var skip json.RawMessage
		return false, dec.Decode(&skip)
	}
}

// decodeEntriesArray 逐条解码 entries 数组（不把整个数组读进内存）。
func decodeEntriesArray(dec *json.Decoder, limit int, out *stateFileData) error {
	if err := expectDelim(dec, '[', "cache: 状态文件 entries 不是数组"); err != nil {
		return err
	}
	for dec.More() {
		if limit > 0 && len(out.entries) >= limit {
			out.truncated = true
			return nil
		}
		var e Entry
		if derr := dec.Decode(&e); derr != nil {
			return derr
		}
		out.entries = append(out.entries, e)
	}
	_, err := dec.Token() // 消费 ']'
	return err
}

// stateTempPrefix 返回 path 这个状态库**专属**的临时文件前缀（`.cache-state-<tag>-`）。
//
// tag 取文件名去扩展名（如 `default.json` → `default`）；名字过长或含非安全字符时退化为
// 文件名的定长短哈希，保证临时文件名不超过文件系统段名上限且不引入通配/分隔歧义。
// **tag 禁止含 `-`**：前缀以 `-` 收尾，若 tag 自身可含 `-`，池名成前缀关系时（`cache` 与
// `cache-2`）两者前缀会互相包含，清理一个池会误删另一个池的临时文件。
func stateTempPrefix(path string) string {
	return stateTempBase + stateTempTag(filepath.Base(path)) + "-"
}

// stateTempTag 由状态库文件名导出临时文件名里的池标识。
func stateTempTag(base string) string {
	tag := strings.TrimSuffix(base, filepath.Ext(base))
	if tag != "" && len(tag) <= stateTempTagMaxLen && safeStateTempTag(tag) {
		return tag
	}
	sum := sha256.Sum256([]byte(base))
	return hex.EncodeToString(sum[:])[:stateTempTagHashLen]
}

// safeStateTempTag 报告 tag 只含文件名安全字符（字母/数字/`_`/`.`），可原样嵌入临时文件名。
//
// 刻意**不接受 `-`**：它是前缀的终止符，允许它会让「标签 A 是标签 B 前缀」成为可能，
// 从而破坏「本池前缀不覆盖其它池临时文件」的边界（hit 即退化哈希，代价只是可读性）。
func safeStateTempTag(tag string) bool {
	if strings.ContainsRune(tag, '-') {
		return false
	}
	for _, r := range tag {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// writeStateFileAtomic 以「同目录临时文件 + rename」原子替换 path，权限 0600。
//
// 临时文件名用**池级前缀**（而非目标文件名派生），因此本池的全部状态文件（清单/侧文件在
// 状态库目录、分片在 `<base>.d/`）的临时残留都能被重建按同一条前缀扫描命中——分片子目录
// 由 cleanStateTemps 一并扫描；同目录其它池的临时文件不会被误删。
func writeStateFileAtomic(path, tempPrefix string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cache: 创建状态库目录 %q: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, tempPrefix+"*"+stateTempSuffix)
	if err != nil {
		return fmt.Errorf("cache: 创建状态库临时文件: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // rename 成功后为 no-op；失败时清理残留
	if _, werr := tmp.Write(data); werr != nil {
		_ = tmp.Close()
		return fmt.Errorf("cache: 写状态库临时文件: %w", werr)
	}
	if serr := tmp.Sync(); serr != nil {
		_ = tmp.Close()
		return fmt.Errorf("cache: 同步状态库临时文件: %w", serr)
	}
	if cerr := tmp.Close(); cerr != nil {
		return fmt.Errorf("cache: 关闭状态库临时文件: %w", cerr)
	}
	if rerr := os.Rename(tmpName, path); rerr != nil {
		return fmt.Errorf("cache: 替换状态库 %q: %w", path, rerr)
	}
	return nil
}

// atomicMax 以 CAS 更新最大值（避免读-改-写竞态丢失较大的观测值）。
func atomicMax(v *atomic.Int64, n int64) {
	for {
		cur := v.Load()
		if n <= cur || v.CompareAndSwap(cur, n) {
			return
		}
	}
}

// Ref 提取条目的身份（Entry 是 EntryRef 的超集）。
//
// 唯一导出真身：状态库键、条目 IO 定位与消费层按身份查询都走它（不留同义薄封装）。
func (e Entry) Ref() EntryRef {
	return EntryRef{Owner: e.Owner, Volume: e.Volume, Path: e.Path, Part: e.Part}
}

// key 返回 EntryRef 的稳定字符串键。
//
// Owner/Volume/Path 由 EntryRef.Validate 保证不含 NUL，故 NUL 作分隔符不会歧义；
// 前缀 F/P 区分「完整条目」与「部分条目」，并编码窗口位点，两类身份永不互覆。
func (r EntryRef) key() string {
	if r.Part == nil {
		return "F\x00" + r.Owner + "\x00" + r.Volume + "\x00" + r.Path
	}
	return "P\x00" + r.Owner + "\x00" + r.Volume + "\x00" + r.Path +
		"\x00" + strconv.Itoa(r.Part.Window) +
		"\x00" + strconv.FormatInt(r.Part.Off, 10) +
		"\x00" + strconv.FormatInt(r.Part.End, 10)
}

// cloneEntry 深拷贝条目的可变字段（Part 指针），避免调用方与状态库互相污染。
func cloneEntry(e Entry) Entry {
	if e.Part != nil {
		part := *e.Part
		e.Part = &part
	}
	return e
}
