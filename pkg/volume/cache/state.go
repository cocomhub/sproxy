// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
)

// 状态库是**多文件快照**（无 WAL）：
//
//   - `<pool>.json`            清单（manifest）：版本 + 代数 + 分片名单 + `locals_complete`；
//   - `<pool>.d/<N>.json`      主快照分片（**独立子目录**，与任何池的主文件名不同域），按
//     `Entry.Storage`（盘索引）切分，降低单文件规模；
//   - `<pool>.awaiting_upload.json`  `awaiting_upload` 条目的**独立小文件**（该代完整的 awaiting_upload
//     键集，唯一本地副本，永不因主库过大/损坏而丢弃）；
//   - `<pool>.access.json`     `accessAt` 侧文件（LRU 依据，可丢失；纯读不再重写主快照）。
//
// 所有文件都是同目录 tmp + rename 原子替换（0600）。写序为
// **awaiting_upload 侧文件 → 分片 → 清单**；清单只对「分片名集合」构成提交点，各文件携带快照
// 代际 gen，载入时据此判定 awaiting_upload 的权威来源（见 load / resolveAwaitingUpload）。
//
// 载入采用**流式解码**并带条数上限：超限/中途损坏时**保留已解出的条目**并告警，绝不整库
// 丢弃（历史事故：40 万条目 78 MiB > 64 MiB 上限 ⇒ 空库 ⇒ 重建把 awaiting_upload 变
// unverified+Rebuilt ⇒ 幽灵保护永久拒绝补传）。
const (
	// stateSnapshotVersion 是当前快照 schema 版本；清单/分片/侧文件都写该版本。
	// v3 起分片迁入独立子目录 `<pool>.d/`（v2 的平铺 `<pool>.s<N>.json` 与兄弟池主文件名
	// 同域，存在 parser differential）并加入 `locals_complete` 与快照代际语义。升级时
	// v2 清单按不兼容处理：元数据由启动重建恢复，awaiting_upload 由侧文件保守合并保护。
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
// 让快照对人类与 diff 友好，也避免 JSON 键转义带来的读噪声。分片与 awaiting_upload/access
// 文件的条目都按稳定键升序写出（结果确定）。
type snapshotFile struct {
	Version int    `json:"version"`
	Gen     uint64 `json:"gen,omitempty"`
	// LocalsComplete 只对 awaiting_upload 侧文件有意义：true 表示 Entries 是**该代完整的
	// awaiting_upload 键集**（缺席 = 非 awaiting_upload）。
	LocalsComplete bool    `json:"locals_complete,omitempty"`
	Entries        []Entry `json:"entries"`
}

// stateManifest 是主快照的清单（`<pool>.json`）。Shards 是**相对状态目录**的分片名
// （`<base>.d/<N>.json`），使状态目录整体搬迁后仍可用。清单只对「分片名集合」构成提交点：
// manifest rename 成功即代表该版本全部分片已落盘。LocalsComplete 表示同代的 awaiting_upload 侧
// 文件是**完整键集**（缺席 = 非 awaiting_upload），供载入判定权威来源。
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
// 由重建流程恢复；`awaiting_upload` 的补传依据由独立 side 文件兜底。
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
	// gen 是本 Store 下一次 Flush 使用的快照代际（持久化在清单/分片/awaiting_upload 侧文件里）：
	// 载入时取各文件最大值，写盘成功后前进。用于判定 awaiting_upload 侧文件是否比清单更新
	// （写序 awaiting_upload → 分片 → 清单；崩溃时旧侧文件不得覆盖新分片）。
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
