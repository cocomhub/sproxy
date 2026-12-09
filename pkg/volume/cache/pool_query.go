// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 池的查询与预约（Lookup/Entries/Entry/OpenEntry/Touch/Reserve/SetAvailable）（pool.go 拆分，2026-12，纯搬移）。
package cache

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"
)

// isClosed 报告池是否已关闭（并发安全）。
func (p *Pool) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// seedAccounting 以状态库快照重建各盘已用字节（点向未知盘的条目不计入）。
func (p *Pool) seedAccounting() {
	for _, e := range p.store.Snapshot() {
		if _, ok := p.roots[e.Storage]; ok {
			p.accounted[e.Storage] += nonNegative(e.Size)
		}
	}
}

// Root 返回盘索引对应的本地根目录绝对路径；未知索引（或该盘根目录启动时不可打开）返回空串。
//
// 仅供诊断/装配层展示；条目 IO 一律经 pool 的内部句柄（见 cacheRoot），不得据此自行拼接路径。
func (p *Pool) Root(idx int) string {
	if r, ok := p.roots[idx]; ok {
		return r.path
	}
	return ""
}

// Lookup 返回 ref 对应的条目副本。
//
// 元数据存在但物理文件缺失时视为不命中，并按状态做**分级自愈**（见 mayForgetMissing）：
// `awaiting_upload` 记录**永不**因单次 ErrNotExist 被移除（其数据尚未上传远端，删除会丢失
// 补传依据）；`unverified` 只在「重建已完成且盘健康」时才允许自愈删除（重建期/盘抖动
// 的 ErrNotExist 不足以证明文件真的不在了，删掉会连 salvage 线索一起丢）；`clean` 记录
// 直接移除并释放记账（对齐设计「evicting = clean 记录 + 物理文件缺失的自愈态」）。
// 其它 IO 错误同样按不命中处理（缓存是加速层，失败即回源）。
//
// 探测经根句柄 Lstat（不跟随末段符号链接）：缓存根内被放入的符号链接不得让读路径落到池外
// 文件（与 probeConflict 的目录项语义一致）；非普通文件一律按不命中处理。
func (p *Pool) Lookup(ref EntryRef) (Entry, bool) {
	e, ok := p.store.Get(ref)
	if !ok {
		return Entry{}, false
	}
	root, ok := p.roots[e.Storage]
	if !ok {
		return Entry{}, false
	}
	if info, lerr := lstatEntryNames(root, entryLocalNames(e)); lerr != nil || !info.Mode().IsRegular() {
		if errors.Is(lerr, fs.ErrNotExist) && p.mayForgetMissing(e) {
			p.forget(ref, e)
		}
		return Entry{}, false
	}
	return e, true
}

// Entries 返回本池**全部条目的快照**（独立副本，按稳定键排序）。
//
// **仅供诊断与测试观测**：消费层的读写路径仍走 Lookup/OpenEntry/BeginWrite（不据此拼接
// 物理路径——条目 IO 一律经池内句柄）；secretdata 测试用它断言「某 blob 的窗口条目数」。
func (p *Pool) Entries() []Entry {
	if p == nil {
		return nil
	}
	return p.store.Snapshot()
}

// RangeEntries 按**未排序**顺序迭代全部条目的独立副本，fn 返回 false 提前结束。
//
// 供**聚合/汇总类只读消费**（如「按原始文件聚合」的 HTTP 列表）：结果本来就要按别的维度
// 重新排序，所以不需要 `Entries()`（= `Store.Snapshot`）那份 O(n log n) 的键构造与排序
// ——后者在状态库**读锁内**完成，几十万条目的池上一次列表请求就会长时间占读锁（写入与
// 读命中都被拖住）。语义边界与 `Store.Range` 一致：fn 在读锁内执行，**不得**回调池的写入口
// （Put/Delete/BeginWrite 等），只应把条目拷出后处理。
func (p *Pool) RangeEntries(fn func(Entry) bool) {
	if p == nil || p.store == nil || fn == nil {
		return
	}
	p.store.Range(fn)
}

// Entry 返回 ref 对应条目的**状态库记录副本**，不探测物理文件（不存在返回 false）。
//
// 供读路径取「已记录的大小/状态」做边界判定（P1-4：命中路径不再先 Lookup 再 Open，
// 本方法只读内存索引）。需要确认物理文件存在/是普通文件时用 Lookup 或 OpenEntry。
func (p *Pool) Entry(ref EntryRef) (Entry, bool) {
	if p == nil || p.store == nil {
		return Entry{}, false
	}
	return p.store.Get(ref)
}

// OpenEntry 打开一条本地条目的只读句柄（带读保护 pin：Close 时释放）。
//
// 供**消费层**（如 secretdata 的窗口密文缓存）按条目身份直接读部分条目；语义与
// `CachedFS` 的本地读一致（Pin 先于打开，打开失败/未命中返回 false 由调用方回源）。
// 缓存是加速层：任何本地错误都只表达「本次未命中」，绝不升级为业务错误。
// 命中时推进 accessAt（LRU 依据，见 TouchEntry）。
func (p *Pool) OpenEntry(ref EntryRef) (io.ReadCloser, bool) {
	if p == nil {
		return nil, false
	}
	f, _, ok := p.openPinnedEntry(ref)
	if !ok {
		return nil, false
	}
	p.TouchEntry(ref)
	return &pinnedReadCloser{rc: f, release: func() { p.Unpin(ref) }}, true
}

// pinForRead 在一次锁内完成「deleting 栅栏检查 + 读 pin」：热路径不再为检查栅栏
// 额外加一次锁（此前 Pin 与 deleting 检查各锁一次）。closed/deleting ⇒ false。
func (p *Pool) pinForRead(ref EntryRef) bool {
	key := pinKey(ref)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	if _, deleting := p.deleting[key]; deleting {
		return false
	}
	st := p.pins[key]
	st.count++
	st.expiresAt = time.Now().Add(p.pinLease)
	p.pins[key] = st
	return true
}

// openPinnedEntry 打开 ref 的物理文件并持有读保护 pin，返回句柄与**物理大小**。
//
// 读路径唯一入口：不再「Lookup 的 Lstat → openEntry 的 Open」两步（P1-4），改为
// `openNoFollow` 打开后以 `fstat`（`(*os.File).Stat`）判定普通文件；不存在/非普通文件/
// 打开失败一律返回未命中（调用方回源）。物理文件缺失时按与 Lookup 相同的分级自愈规则
// （见 mayForgetMissing：clean 直接移除；unverified 需重建完成；awaiting_upload 永不移除——
// 那是待补传的唯一副本）。
//
// **解析次数按平台不同**（P1-4 的单次解析只在 Unix 成立）：
//   - Linux：`openat2(RESOLVE_NO_SYMLINKS|RESOLVE_BENEATH)` 一次系统调用（内核 <5.6 回落
//     逐段 openat）；其他 Unix：逐段 `openat(O_NOFOLLOW)` —— 判定与打开同一次调用，
//     无 TOCTOU 窗口；
//   - Windows / js：无 openat 等价物 ⇒ `Lstat` 判非链接 + `Open` **两次**解析，
//     其检查-打开窗口由 `openCacheRoot` 的**启动期独占校验**兜底（盘根仅服务账号可写）。
//     Windows 的 junction/重解析点不表现为 ModeSymlink，但打开后 `fstat` 非普通文件 ⇒
//     同样按未命中回源。
//
// 句柄必须由调用方关闭，并在满足条件时 Unpin（成功返回时 pin 已持有；false 时已释放）。
// 另外，任何并发 `BeginWrite` 仍可能在 Unbind 之后重新 Bind 同一文件的亲和（首次绑定
// 优先，均并发安全，不影响数据面），见 affinity 回收的注释。
func (p *Pool) openPinnedEntry(ref EntryRef) (*os.File, int64, bool) {
	if !p.pinForRead(ref) {
		return nil, 0, false
	}
	e, ok := p.store.Get(ref)
	if !ok {
		p.Unpin(ref)
		return nil, 0, false
	}
	root, ok := p.roots[e.Storage]
	if !ok {
		p.Unpin(ref)
		return nil, 0, false
	}
	// **拒绝符号链接**（P2-2）：保留旧 Lookup（Lstat 拒链接）的语义——缓存根内被放入的
	// 链接不得让读路径读到另一份缓存文件的字节。Unix 走 openat2/逐段 openat（无 TOCTOU
	// 窗口），Windows/js 走 Lstat+Open（窗口由启动期独占校验兜底）。旧布局迁移失败的
	// awaiting_upload（LegacyPath）在新路径不存在时回落到旧路径。
	f, _, err := openEntryNames(root, e)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) && p.mayForgetMissing(e) {
			p.forget(ref, e)
		}
		p.Unpin(ref)
		return nil, 0, false
	}
	info, serr := f.Stat()
	if serr != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		p.Unpin(ref)
		return nil, 0, false
	}
	return f, info.Size(), true
}

// TouchEntry 记录一次读命中：把条目的 accessAt 推进到当前秒（LRU 淘汰依据）。
//
// 这是命中路径刷新访问时间的**唯一入口**（CachedFS 的整文件/区间命中与 Pool.OpenEntry
// 共用）。秒级节流分两层：本方法的 accessSeen 表避免同一秒内重复进状态库，
// `Store.UpdateAccess` 再做一次「不前进就不标脏」的兜底——热门条目因此不会把每个读请求
// 都变成一次状态库写锁 + 一次快照 dirty。
//
// 不阻塞命中路径：状态库更新在锁外（Store 自持锁），池关闭后为空操作。
func (p *Pool) TouchEntry(ref EntryRef) {
	if p == nil || p.store == nil {
		return
	}
	now := time.Now().Unix()
	key := pinKey(ref)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	if seen, ok := p.accessSeen[key]; ok && seen >= now {
		p.mu.Unlock()
		return
	}
	if p.accessSeen == nil {
		p.accessSeen = make(map[affinityKey]int64)
	}
	if len(p.accessSeen) > 2*p.store.Len()+1024 {
		// 已删除条目的键会留在节流表里：超过「两倍条目数 + 余量」时整体清空重建
		// （最坏代价是下一轮命中各多一次状态库更新），避免长期运行后表无界增长。
		p.accessSeen = make(map[affinityKey]int64, p.store.Len())
	}
	p.accessSeen[key] = now
	p.mu.Unlock()
	p.store.UpdateAccess(ref, now)
}

// MarkStorageUnavailable 把某块盘标记为不可用（写路径遇到 ENOSPC/EIO 等磁盘级错误时调用），
// 选盘器随即跳过它，存量条目保留（补传/核对仍可处理）。
//
// 恢复由下一次成功的容量探测完成：`SetAvailable(idx, available>=0)` 会清除该标记。
// 未知索引返回错误（装配错误，调用方只告警）。
func (p *Pool) MarkStorageUnavailable(idx int) error {
	if p == nil {
		return ErrPoolClosed
	}
	if _, ok := p.roots[idx]; !ok {
		return fmt.Errorf("cache: 存储盘 %d 不在池中", idx)
	}
	p.sel.MarkUnavailable(idx, true)
	return nil
}

// mayForgetMissing 报告「物理文件 ErrNotExist」是否足以自愈删除该记录（C-4）。
//
// 分级判据（方向安全：宁可不删，也不误删可恢复的记录）：
//   - `awaiting_upload` ⇒ false：数据尚未上传远端，删除会丢补传依据（永不自愈删除）。
//   - `unverified` ⇒ 仅当**启动重建已完成且盘健康**时为 true：重建期/盘抖动期的
//     ErrNotExist 不足以证明文件真的不在了（盘被临时摘除也可能表现为不存在），删掉会连
//     salvage 线索（Rebuilt + 本地文件）一起丢掉。重建完成 + 盘在池中时，物理缺失就是
//     确定的本地缺失，删除与 clean 同口径安全（远端是真相源，读路径会回源）。
//   - `clean`（及其它状态）⇒ true：可丢弃的缓存副本，物理缺失即自愈移除。
//
// 盘健康以「该盘根句柄在池中」为准：`Open` 阶段打不开的盘已不在 p.roots，其记录本就被
// 保留（与 Rebuild 的盘级容错一致），读路径也不会命中它。
func (p *Pool) mayForgetMissing(e Entry) bool {
	switch e.State {
	case StateAwaitingUpload:
		return false
	case StateUnverified:
		p.mu.Lock()
		built := p.built
		p.mu.Unlock()
		return built
	default:
		return true
	}
}

// forget 自愈移除一条已确认物理缺失的记录（仅当记录**未被并发替换**时）。
//
// 判据必须覆盖「同一 ref 被并发重新写入」的窗口：只比 State/Storage/Size 时，一个
// 大小相同、状态相同的新记录（re-commit / clean 回填）会被当成同一条而被误删。因此
// 额外比较 MTime/AccessAt（Store 快照里都有）以及 Rebuilt/LocalHash（核对升 clean 会
// 改写 LastVerifyAt/RemoteMTime 但保留 Rebuilt；补传回填会写 LocalHash）——任一变化都
// 视为「记录已被替换」，保留新记录。
func (p *Pool) forget(ref EntryRef, stale Entry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.store.Get(ref)
	if !ok || !sameEntryRecord(cur, stale) {
		return
	}
	p.store.Delete(ref)
	if _, known := p.roots[cur.Storage]; known {
		p.accounted[cur.Storage] -= nonNegative(cur.Size)
		p.syncUsageLocked(cur.Storage)
	}
	p.unbindGoneFilesLocked([]Entry{cur})
}

// unbindGoneFilesLocked 释放「文件已无任何缓存条目」的亲和绑定（P2-9）。
//
// 亲和只在 Bind 时写入；若不在条目全部摘除时回收，历史路径会单调堆积（百万路径量级
// 达到百 MB 级）。部分条目与完整条目共享同一文件键，故必须查 `KeysForFile` 确认整组
// 条目都已摘除（例如失效 clean 时同路径的 awaiting_upload 仍保留，亲和不释放）。
// 调用方须持有 p.mu；Store 查询在 mu → Store.mu 的既有锁序内。
func (p *Pool) unbindGoneFilesLocked(removed []Entry) {
	seen := make(map[affinityKey]struct{}, len(removed))
	for _, e := range removed {
		key := pinKey(e.Ref())
		if _, done := seen[key]; done {
			continue
		}
		seen[key] = struct{}{}
		if len(p.store.KeysForFile(key.owner, key.volume, key.path)) == 0 {
			p.sel.Unbind(e.Ref())
		}
	}
}

// sameEntryRecord 报告当前记录与观察到的那份是否仍是同一条（用于「观察后删除」的幂等自愈）。
//
// 比较范围必须覆盖所有**核对/补传会改写**的字段：State/Storage/Size 只描述「物理条目」，
// 但「刚被核对升 clean 的同 size/mtime/accessAt 记录」仍可能与观察到的那份违反同一性
// （Rebuilt 保留、LocalHash 由补传回填）。比较它们成本为 O(1) 字符串/布尔，能封住该理论窗口。
func sameEntryRecord(cur, seen Entry) bool {
	return sameEntryContentRecord(cur, seen) &&
		cur.AccessAt == seen.AccessAt && cur.LastVerifyAt == seen.LastVerifyAt
}

// sameEntryContentRecord 只比较**内容/身份**字段，忽略读命中会推进的 AccessAt 与核对时间。
func sameEntryContentRecord(cur, seen Entry) bool {
	return cur.State == seen.State && cur.Storage == seen.Storage &&
		cur.Size == seen.Size && cur.MTime == seen.MTime &&
		cur.Rebuilt == seen.Rebuilt && cur.LocalHash == seen.LocalHash &&
		cur.RemoteMTime == seen.RemoteMTime
}

// Reserve 做一次**非变更**的容量预检：当前记账下是否存在能容纳 size 字节的盘。
//
// 它不占位（BeginWrite 才做原子预留），用于调用方在消费输入流前判断「值不值得
// 进入缓存写路径」。size 为负 ⇒ ErrInvalidSize；超过单条目上限 ⇒ ErrEntryTooLarge。
func (p *Pool) Reserve(size int64) error {
	if size < 0 {
		return ErrInvalidSize
	}
	if p.cfg.MaxEntryBytes > 0 && size > p.cfg.MaxEntryBytes {
		return ErrEntryTooLarge
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrPoolClosed
	}
	_, err := p.sel.Pick(size)
	return err
}

// SetAvailable 回填某块盘最近一次探测到的可用字节（<0 表示探测失效/未知）。
//
// 度量回传义务：选盘器在每次 SetUsage 时都需要**最近一次探测值**，传 0 会把
// 「未知」误判为「已满」。池内部保留该值并在 Commit/预留/失效时一并回传，
// 装配层的周期性探测结果经本方法更新。
//
// **恢复语义**：available >= 0 表示探测成功 ⇒ 同时清除该盘的不可用标记（写路径遇
// ENOSPC 等错误时由 MarkStorageUnavailable 置位）。available < 0 表示探测失效，不做恢复。
func (p *Pool) SetAvailable(idx int, available int64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrPoolClosed
	}
	if _, ok := p.roots[idx]; !ok {
		return fmt.Errorf("cache: 存储盘 %d 不在池中", idx)
	}
	p.available[idx] = available
	if available >= 0 {
		// 成功的容量探测是「盘恢复」的证据：清掉写路径留下的不可用标记（见 MarkStorageUnavailable）。
		p.sel.MarkUnavailable(idx, false)
	}
	p.syncUsageLocked(idx)
	return nil
}
