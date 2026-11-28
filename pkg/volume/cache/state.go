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
)

// 状态库是**单文件快照**（无 WAL）：全部条目状态以 JSON 数组整体原子替换落盘。
// 缺失/损坏时以空库启动且不报错，随后由重建流程把完整条目建为 unverified。
const (
	// stateSnapshotVersion 是快照 schema 版本；仅同版本快照被接受，其余按损坏处理。
	stateSnapshotVersion = 1
	// maxSnapshotBytes 是快照读取上限（防被注入超大 JSON 的 OOM：快照可由重建流程再生）。
	maxSnapshotBytes = 64 << 20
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

// snapshotFile 是状态库的落盘 JSON 形态。
//
// Entries 用切片而非「键 → 条目」map：条目的稳定键含 NUL 分隔符，切片 + 稳定排序
// 让快照对人类与 diff 友好，也避免 JSON 键转义带来的读噪声。
type snapshotFile struct {
	Version int     `json:"version"`
	Entries []Entry `json:"entries"`
}

// Store 是缓存条目状态的单文件快照库（并发安全）。
//
// 键是 EntryRef 的稳定字符串（Owner/Volume/Path + 可选 Part 位点），因此完整条目与
// 部分条目（以及不同窗口的部分条目）互不覆盖。写盘只发生在 Flush：同目录临时文件 +
// rename 原子替换（0600），不引入 WAL——快照丢失/损坏可由重建流程恢复。
type Store struct {
	path string
	log  *slog.Logger
	// flushMu 串行化**物理写盘**（与 mu 分离）：Flush 在 mu 下取快照、释放 mu 后做 I/O，
	// 若不串行化，两个 Flush 可能乱序 rename——后启动者以旧快照覆盖新快照，且内存 rev
	// 已前进、dirty 被错误清除 ⇒ 更新的 Put 永不落盘。锁序恒为 flushMu → mu。
	flushMu sync.Mutex
	mu      sync.RWMutex
	entries map[string]Entry
	dirty   bool
	rev     uint64
	// flushes 是实际写盘次数（合并落盘的观测点：供测试断言「多次变更 ≤ 1 次落盘」；
	// 生产诊断亦可读）。原子计数，不参与锁序。
	flushes atomic.Uint64
}

// OpenStore 打开（或惰性创建）path 处的状态库快照。
//
// 文件缺失或损坏（读失败/超限/JSON 非法/版本不符）⇒ 返回**空库且不报错**，调用方
// 随后按重建流程处理。仅当路径为空或出现「不存在」以外的系统错误（如权限）时才返回
// 错误——那意味着状态无法被可靠加载，不应静默吞掉。
func OpenStore(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("cache: 状态库路径为空")
	}
	s := &Store{path: path, log: slog.Default(), entries: make(map[string]Entry)}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// load 载入快照；损坏一律降级为空库（仅告警）。
func (s *Store) load() error {
	f, err := os.Open(s.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("cache: 打开状态库 %q: %w", s.path, err)
	}
	defer func() { _ = f.Close() }()

	data, rerr := io.ReadAll(io.LimitReader(f, maxSnapshotBytes+1))
	if rerr != nil {
		s.warn("缓存状态库读取失败，以空库启动", "error", rerr)
		return nil
	}
	if len(data) > maxSnapshotBytes {
		s.warn("缓存状态库超过大小上限，以空库启动", "limit", maxSnapshotBytes)
		return nil
	}
	var snap snapshotFile
	if jerr := json.Unmarshal(data, &snap); jerr != nil {
		s.warn("缓存状态库 JSON 非法，以空库启动", "error", jerr)
		return nil
	}
	if snap.Version != stateSnapshotVersion {
		s.warn("缓存状态库版本不兼容，以空库启动", "version", snap.Version)
		return nil
	}
	var dropped int
	for _, e := range snap.Entries {
		ref := e.Ref()
		// 纵深防御：本地快照可能被篡改，非法身份不得进入状态库（否则 LocalName 可穿越）。
		if err := ref.Validate(); err != nil {
			dropped++
			continue
		}
		s.entries[ref.key()] = cloneEntry(e)
	}
	if dropped > 0 {
		s.warn("缓存状态库含非法条目，已跳过", "dropped", dropped)
	}
	return nil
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
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[ref.key()] = cloneEntry(e)
	s.markDirtyLocked()
	return nil
}

// UpdateAccess 只更新内存中的 accessAt（LRU 访问聚合），实际落盘由周期性合并落盘完成。
//
// 秒级节流：同一秒内的重复命中不重复更新（也不标脏）——热门条目每个请求都改一次会
// 在热路径上放大写锁竞争与快照 dirty，而 LRU 只需要秒级精度。at 应传 Unix 秒。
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
	s.markDirtyLocked()
}

// Delete 从状态库移除条目（仅内存；Flush 后持久化）。条目不存在时为空操作。
func (s *Store) Delete(ref EntryRef) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := ref.key()
	if _, ok := s.entries[key]; !ok {
		return
	}
	delete(s.entries, key)
	s.markDirtyLocked()
}

// Snapshot 返回全部条目的独立副本，按稳定键排序（落盘输出确定、便于测试对比）。
func (s *Store) Snapshot() []Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshotLocked()
}

// Len 返回条目数。
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.entries)
}

// Generation 返回状态库的变更代数：每次 Put/Delete/UpdateAccess 递增（受 RLock 保护）。
//
// 供读面（运维 API / `/metrics`）判断「条目集是否变化」以复用聚合快照——避免在每次
// 抓取时对百万级条目重建 map。代数只增不减；进程重启归零（缓存随之重建）。
func (s *Store) Generation() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rev
}

// Dirty 报告内存状态是否有尚未落盘的变更（合并落盘 worker 据此跳过空转写盘）。
func (s *Store) Dirty() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dirty
}

// FlushCount 返回本 Store 实例实际写盘的次数（合并落盘观测/诊断点）。
func (s *Store) FlushCount() uint64 {
	return s.flushes.Load()
}

// Flush 把内存状态原子落盘（同目录 tmp + rename，0600）。无变更时为空操作。
//
// 并发契约：Flush 可被多个 goroutine 并发调用；物理写入由内部 flushMu 串行化，保证
// **最后落盘的快照不早于任何已完成的 Put/Delete/UpdateAccess**（旧快照绝不会覆盖新
// 快照）。写盘期间 Get/Put/Snapshot 仍可并发进行；写盘期间发生的新变更会保留 dirty，
// 由下一次 Flush 落盘。写入失败时返回错误并保留 dirty 标记（调用方可稍后重试）。
func (s *Store) Flush() error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()

	s.mu.RLock()
	if !s.dirty {
		s.mu.RUnlock()
		return nil
	}
	rev := s.rev
	entries := s.snapshotLocked()
	s.mu.RUnlock()

	data, err := json.Marshal(snapshotFile{Version: stateSnapshotVersion, Entries: entries})
	if err != nil {
		return fmt.Errorf("cache: 序列化状态库: %w", err)
	}
	if werr := writeSnapshotAtomic(s.path, data); werr != nil {
		return werr
	}
	s.flushes.Add(1)

	s.mu.Lock()
	// 仅当写盘期间没有新变更时才清掉 dirty，避免把并发 Put 的脏状态误标为已落盘。
	if s.rev == rev {
		s.dirty = false
	}
	s.mu.Unlock()
	return nil
}

// snapshotLocked 返回排序后的条目副本（调用方须持有读锁或写锁）。
func (s *Store) snapshotLocked() []Entry {
	out := make([]Entry, 0, len(s.entries))
	for _, e := range s.entries {
		out = append(out, cloneEntry(e))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Ref().key() < out[j].Ref().key()
	})
	return out
}

// markDirtyLocked 标记内存状态与磁盘不一致（调用方须持有写锁）。
func (s *Store) markDirtyLocked() {
	s.dirty = true
	s.rev++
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

// writeSnapshotAtomic 以「同目录临时文件 + rename」原子替换 path，权限 0600。
//
// 临时文件名嵌入**本池标识**（stateTempPrefix），因此同目录可能有多个池的快照：
// 重建清理时只按本池前缀匹配，绝不会删掉另一个池正在写入的临时文件（删掉会让它的
// rename 以 ENOENT 失败、丢失一次快照落盘）。
func writeSnapshotAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cache: 创建状态库目录 %q: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, stateTempPrefix(path)+"*"+stateTempSuffix)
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
