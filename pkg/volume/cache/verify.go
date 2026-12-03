// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 本文件实现缓存池的**新鲜度核对**：把重建后遗留的 unverified 条目与读缓存条目按
// `ttl_verify` 周期抽样比对远端 Stat，使「本地内容是否仍与远端一致」有收敛路径。
//
// 为什么必须有它：淘汰只接受 clean（设计 §11），而启动重建把新发现的物理文件一律登记为
// unverified ⇒ 没有核对，这些条目**永不**变成可淘汰状态，缓存容量只增不减。核对就是
// unverified → clean 的唯一通道（设计 §12）。
//
// 四条不可协商的语义：
//  1. **awaiting_upload 不参与**：其数据尚未上传远端，远端 Stat 既不能证明也不能否定它；
//     删掉它会丢失补传依据（数据丢失）。
//  2. **成组判定**：同一 (owner, volume, path) 的完整条目与全部部分条目共享同一个远端
//     对象，任一条目判定陈旧 ⇒ 整组清出；组内出现 awaiting_upload 等受保护成员 ⇒ 整组跳过
//     （宁可少清，也不删待补传的数据）。
//  3. **远端真错误不降级**：超时/权限等错误只计数并触发本轮失败退避，条目原样保留
//     （缓存是加速层，远端抖动不得变成缓存数据被删）。
//  4. **远端调用一律在池锁外**：锁内只取候选快照、复核并摘除记录（记账与 EvictTo 走同一
//     路径 `accounted` + `syncUsageLocked`），物理删除在锁外（复用淘汰的删除前复核）。
//
// 大小判据：完整条目按整体 Size；部分条目按「远端大小截断到 [Off, End) 后的应有字节数」。
//
// mtime 判据（远端基线模型）：**首轮核对只记录基线** `Entry.RemoteMTime`（不与任何本地时间
// 比对——`Entry.MTime` 是本地副本落盘时刻，不同源），此后「远端 mtime ≠ 基线」即判陈旧。
// `LastVerifyAt` 只用于轮转顺序（最久未核对的先核对），不再参与新鲜度判定。
//
// 已知残留盲区（接受，方向安全或落在设计 §12 的最终一致边界内）：
//   - **首次核对无法发现同尺寸覆盖**：尚无远端基线，只按大小判定 ⇒ 最坏一个 `ttl_verify`
//     窗口内可能读到旧副本（与设计「读命中不回源、后台抽样核对」的前提一致）。
//   - **后端不报 mtime**（回调恒返回 0）：永远只有大小判据，同尺寸覆盖检测不到。
//   - **mtime 粒度粗**（FAT 2s、部分网盘只给秒级）：一个粒度内的覆盖可能同 mtime ⇒ 漏判。
//   - **mtime 变但内容未变**（touch / 重传同字节 / 元数据刷新）：误判陈旧 ⇒ 删缓存后回源一次，
//     只损失命中率，不丢数据。
package cache

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultVerifyInterval 是后台核对 worker 的缺省周期（配置项 ttl_verify 的缺省值同值）。
	DefaultVerifyInterval = 24 * time.Hour
	// verifyFailureBackoff 是单轮内允许的**连续** Stat 错误上限：达到即提前结束本轮。
	// 远端整体不可用时继续打满预算只会加剧拥塞（设计 §12「须设失败退避」）。
	verifyFailureBackoff = 3
	// verifyMaxRatePerSecond 是「budget=0 按条目数自动」时的速率上限（设计 §5.1「上限 8/s」）。
	verifyMaxRatePerSecond = 8
	// verifyAutoBaseline 是自动预算的基准周期：设计口径为「每 24h 覆盖条目集一遍」。
	verifyAutoBaseline = 24 * time.Hour
)

// StatFunc 返回远端对象的 size（字节）与 mtime（**UnixNano**，与 sync.Entry.MTime 同口径；
// 0 = 后端不提供）。
//
// 以 **EntryRef** 为参数（含 Owner/Volume/Path）：同一缓存池可能服务多个卷，远端相对路径
// 不含卷名，实现必须按 ref.Volume 解析对应卷视图。多卷共池才能安全核对（I2）。
//
// 远端对象不存在必须以 fs.ErrNotExist 表达（经 errors.Is 识别）；其它错误视为「本轮无法
// 判定」，条目原样保留。
type StatFunc func(ctx context.Context, ref EntryRef) (size, mtime int64, err error)

// TTLFunc 返回条目的**核对到期周期**（策略 `policy[].ttl` 的接线点）。
//
// 语义：条目在 `LastVerifyAt + TTL` 之前跳过核对，到期后进入候选并按到期时间优先核对。
// **TTL 不是硬删除定时器**——到期只意味着「该重新比对远端了」，删除仍只由核对不一致 /
// LRU / 显式 purge 触发。返回 0 表示「不额外限制」：每轮都是候选（节流由 worker ticker 承担）。
//
// 与 StatFunc 同口径以 **EntryRef** 为参数（含 Volume）：实现必须按 ref.Volume 解析对应
// 卷策略（多卷共池各自独立的 ttl 规则）。size 传条目记录的字节数（体积区间规则据此命中；
// 应传**记录值**而非远端实际值，否则「远端已变」的条目会路由到另一条规则）。
//
// 每次判定现算（不在 worker 启动时固化）：规则/判定的运行期变化即时生效。
type TTLFunc func(ref EntryRef, size int64) time.Duration

// VerifyStats 是一轮核对的计数（供调用方记录日志 / metrics）。
type VerifyStats struct {
	// Checked 是本轮发起远端 Stat 的条目数。
	Checked int
	// Promoted 是因与远端一致而**由 unverified 升为 clean** 的条目数。
	Promoted int
	// Removed 是因陈旧/远端不存在而被清出的条目数（成组清出时按实际条目数计）。
	Removed int
	// Preserved 是远端不存在但**保留为 awaiting_upload** 的条目数（重建条目的唯一本地副本，
	// 见 handleRemoteMissing；这些条目随后由补传流程收口）。
	Preserved int
	// Failed 是远端 Stat 返回真错误（含非法 size）的条目数。
	Failed int
}

// VerifyOnce 核对一轮：按 budget 抽样 clean/unverified 条目，与远端 Stat 比对大小
// （及远端 mtime 基线证据）。
//
// 规则：一致 ⇒ clean（记录远端 mtime 基线、刷新 LastVerifyAt）；不一致 ⇒ **成组**删条目；
// 远端不存在 ⇒ 成组处理，其中「重建产出且从未核对过的完整条目」改写为 **awaiting_upload**
// （可能是唯一的本地副本，设计 §7），其余删除；远端 Stat 真错误（含非法 size 与负 size）
// ⇒ 保留条目并计数。awaiting_upload 不参与；组内受保护成员使整组跳过。
// 连续 Stat 错误达到 verifyFailureBackoff 时提前结束本轮（失败退避）。
//
// ttl 是**可选的条目级核对到期周期**（`policy[].ttl` 接线）：非 nil 时按条目自身的
// effectiveTTL 过滤（`LastVerifyAt==0` 或 TTL==0 ⇒ 恒到期；否则 `now >= LastVerifyAt+TTL`），
// 排序按到期时间升序；nil 时不做 TTL 过滤（历史行为，零回归）。TTL 只决定「何时核对」，
// **不直接删条目**；TTL==0 不在本层退化为池周期——节流由 worker ticker 本身承担。
//
// budget<=0 表示不设上限（核对全部候选）；后台 worker 会把配置的「0 = 自动」换算成具体
// 数值（见 autoVerifyBudget）后传入。重建进行中本轮直接跳过（返回零结果、nil error）；
// 池已关闭返回 ErrPoolClosed；stat 为 nil 返回错误（装配错误不得静默变成「永不核对」）。
func (p *Pool) VerifyOnce(ctx context.Context, budget int, stat StatFunc, ttl ...TTLFunc) (VerifyStats, error) {
	start := time.Now()
	stats, err := p.verifyOnce(ctx, budget, stat, firstTTL(ttl))
	p.observeVerify(time.Since(start))
	return stats, err
}

// firstTTL 取变参 TTLFunc 的首个非 nil（nil 表示不按 TTL 过滤）；未提供 ⇒ nil。
func firstTTL(ttl []TTLFunc) TTLFunc {
	for _, f := range ttl {
		if f != nil {
			return f
		}
	}
	return nil
}

// verifyOnce 是 VerifyOnce 的实现主体（单轮耗时观测包在外层）。
func (p *Pool) verifyOnce(ctx context.Context, budget int, stat StatFunc, ttl TTLFunc) (VerifyStats, error) {
	if stat == nil {
		return VerifyStats{}, errors.New("cache: 核对缺少远端 Stat 回调")
	}
	cands, err := p.verifyCandidates(ctx, budget, ttl)
	if err != nil {
		return VerifyStats{}, err
	}
	var stats VerifyStats
	var consecutive int
	for _, c := range cands {
		if ctx.Err() != nil {
			p.stats.verifyChecked.Add(int64(stats.Checked))
			p.stats.verifyMismatch.Add(int64(stats.Removed))
			return stats, ctx.Err()
		}
		res := p.verifyCandidate(ctx, c, stat)
		stats.add(res)
		if res.failed == 0 {
			consecutive = 0
			continue
		}
		consecutive++
		if consecutive >= verifyFailureBackoff {
			slog.Warn("缓存核对连续失败达到上限，本轮提前结束", "failures", consecutive)
			break
		}
	}
	if stats.Promoted > 0 || stats.Preserved > 0 || stats.Removed > 0 {
		// 状态迁移必须落盘：升 clean 不落盘会在重启后回落 unverified（只多一次核对）；
		// awaiting_upload 不落盘则补传依据随进程消失。删除路径内部已各自 Flush，这里幂等。
		if ferr := p.store.Flush(); ferr != nil {
			slog.Warn("缓存核对状态落盘失败", "error", ferr)
		}
	}
	p.stats.verifyChecked.Add(int64(stats.Checked))
	p.stats.verifyMismatch.Add(int64(stats.Removed))
	return stats, nil
}

// add 把单条候选的判定结果累加进统计。
func (s *VerifyStats) add(r verifyResult) {
	s.Checked += r.checked
	s.Promoted += r.promoted
	s.Removed += r.removed
	s.Preserved += r.preserved
	s.Failed += r.failed
}

// verifyResult 是单条候选的判定结果。
type verifyResult struct {
	checked   int
	promoted  int
	removed   int
	preserved int
	failed    int
}

// verifyTarget 是一条待核对条目：成组的代表条目（远端坐标与条目 Path 相同）。
//
// 只携带身份、远端坐标与**形态指纹**：组内容**不得**随候选带出并用于授权删除——远端 Stat
// 期间组可能变化，判定必须由 classifyGroupLocked 在锁内重取当前组后给出（MEDIUM-3）。
// fingerprint 只做「组是否在采样后被改写」的变更检测：不匹配即整组本轮跳过（下一轮以新
// 形态重新采样远端），避免用陈旧采样结论误删并发写入的新条目（C-1.5）。
type verifyTarget struct {
	entry Entry
	// remoteRel 是远端卷内相对路径（与 Entry.Path 相同；显式命名以强调这是远端坐标）。
	remoteRel string
	// fingerprint 是候选组在**远端 Stat 之前**的形态指纹（见 groupFingerprint）。
	fingerprint string
}

// verifiableGroup 是一个可核对的成组单元。
type verifiableGroup struct {
	entries []Entry
	head    Entry
	// orderKey 是组代表的稳定键（排序预计算，避免比较函数里反复构造键）。
	orderKey string
	// dueNanos 是组代表的核对**到期时刻**（UnixNano，仅 TTL 模式下使用；按到期时间排序）。
	dueNanos int64
}

// verifyCandidates 挑出本轮待核对的组代表。
//
// 锁纪律（P1-3）：候选汇总（成型 + 排序）在池锁外完成，**不按候选重新遍历全表**——
// 旧实现在每个候选处理时都会在 p.mu 内 Snapshot 一次全表，使单候选成本 ∝ N（40k 条目
// 每候选约 108ms）。现在组内容随候选带出，单候选成本只与**组大小**有关。
//
// ttl 非 nil 时按条目级到期时间过滤与排序（`policy[].ttl` 接线）；nil 时保持历史行为。
func (p *Pool) verifyCandidates(ctx context.Context, budget int, ttl TTLFunc) ([]verifyTarget, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, ErrPoolClosed
	}
	if p.rebuilding.Load() {
		p.mu.Unlock()
		return nil, nil
	}
	now := time.Now()
	p.purgeExpiredPinsLocked(now)
	pinned := make(map[affinityKey]struct{}, len(p.pins))
	for key := range p.pins {
		pinned[key] = struct{}{}
	}
	roots := p.roots
	p.mu.Unlock()

	groups := p.verifiableGroups(roots, pinned, ttl, now.UnixNano())
	sortVerifiableGroups(groups, ttl != nil)
	limit := budget
	if limit <= 0 || limit > len(groups) {
		limit = len(groups)
	}
	out := make([]verifyTarget, 0, limit)
	for _, g := range groups[:limit] {
		out = append(out, verifyTarget{
			entry:       g.head,
			remoteRel:   g.head.Path,
			fingerprint: groupFingerprint(g.entries),
		})
	}
	return out, nil
}

// effectiveVerifyTTL 返回条目的**核对到期周期**：策略 TTL>0 用之；**TTL==0 表示无额外限制**
// （返回 0，退化为历史「每轮全部候选」，由 worker ticker 自身节流）。
//
// **不得**把 0 回退为池 interval：`promoteGroupLocked` 写入 `LastVerifyAt=现在`，而 worker 每
// interval 一整轮 ⇒ 下一 tick 恰好 `now ≈ LastVerifyAt+interval`，秒级持久化精度会让
// `now >= LastVerifyAt+interval` 精确边界几乎恒不满足 ⇒ 条目被整轮跳过、实际周期约 2×
// `ttl_verify`（且空轮/满轮交替，autoVerifyBudget 的「24h 覆盖全集」失效）。
func effectiveVerifyTTL(e Entry, ttl TTLFunc) time.Duration {
	if ttl != nil {
		if d := ttl(e.Ref(), e.Size); d > 0 {
			return d
		}
	}
	return 0
}

// verifyDueNanos 返回条目的核对到期时刻（UnixNano）。LastVerifyAt 是 Unix 秒（与状态库
// 持久化口径一致），转换为纳秒后与 TTL（Duration）同量纲比较；TTL==0 ⇒ 到期时刻即
// LastVerifyAt（恒已到期）。
func verifyDueNanos(e Entry, ttl TTLFunc) int64 {
	return e.LastVerifyAt*int64(time.Second) + int64(effectiveVerifyTTL(e, ttl))
}

// verifyDue 报告条目本轮是否已到核对期：从未核对（LastVerifyAt==0）或 effectiveTTL==0
// 恒到期；否则 `now >= LastVerifyAt + effectiveTTL`。TTL 只决定「何时核对」，不直接删条目。
func verifyDue(e Entry, ttl TTLFunc, nowNanos int64) bool {
	if e.LastVerifyAt == 0 || effectiveVerifyTTL(e, ttl) <= 0 {
		return true
	}
	return nowNanos >= verifyDueNanos(e, ttl)
}

// groupFingerprint 返回一组条目的形态指纹（顺序无关的确定性串）：身份之外还覆盖核对/写穿
// 会**改变远端比对结论**的字段（State/Size/MTime/Rebuilt/LocalHash/LastVerifyAt/RemoteMTime）。
//
// **刻意不含 AccessAt**：它只是 LRU 依据，每次读命中都会推进；若纳入，持续被读的热条目会在
// 每轮都被判「已改写」而永远跳过核对——那会让 unverified 热条目永不收敛为 clean（C-1.6 的
// 反面）。不含它不影响安全性（陈旧采样误删的风险来自「成员/大小/状态变了」）。
//
// 用途：远端 Stat 是网络调用（可能耗时数秒），期间组可能被并发改写（例如刚提交的 clean
// 新条目、核对升 clean、补传回填）。classifyGroupLocked 在锁内重取当前组后比对指纹；
// 不匹配 ⇒ 本轮整组跳过——远端 Stat 反映的是**采样时刻**的远端，与改写后的组不再可比，
// 继续用陈旧结论会误删新记录（C-1.5）。下一轮以新形态重新采样，最终一致。
//
// **刻意不含 `MissingRounds` / `StaleRounds`**：核对自己会在「判否定结论」时递增这两个
// 计数并写回状态库（见 bumpEvidenceRounds），而随后的成组摘除仍要拿**同一个**指纹
// 比对。把它们纳入指纹会让「自己刚写的计数」把自我比对打破 ⇒ 永远 `done=false`，
// 判了陈旧却永不删。它们不改变远端比对结论，本就不属于「形态变了」。
//
// 上界：**持续被写的组每轮都会跳过**（每次写入都改变指纹），写停止后下一轮即恢复核对；
// 外部带外改写（不改变本地记录）不影响指纹，照常核对。
func groupFingerprint(entries []Entry) string {
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		parts = append(parts, strings.Join([]string{
			e.Ref().key(),
			string(e.State),
			strconv.Itoa(e.Storage),
			strconv.FormatInt(e.Size, 10),
			strconv.FormatInt(e.MTime, 10),
			strconv.FormatInt(e.LastVerifyAt, 10),
			strconv.FormatInt(e.RemoteMTime, 10),
			strconv.FormatBool(e.Rebuilt),
			e.LocalHash,
		}, "\x1f"))
	}
	sort.Strings(parts)
	return strings.Join(parts, "\x1e")
}

// verifiableGroups 汇总可核对的组（池锁外，经 Store.Range 一次遍历）：组内全部条目必须是
// clean/unverified 且落在池内已知盘上，且整组未被 pin（读者正在使用，本轮跳过）。
//
// ttl 非 nil 时按**组代表**（最早到期成员）的到期时间过滤：未到期的组本轮跳过（TTL 内
// 不重复核对；TTL 不删条目）。effectiveTTL==0（TTL 未声明/与池周期等价）恒到期。
// awaiting_upload 恒不参与（前述状态过滤已排除）。
func (p *Pool) verifiableGroups(roots map[int]*cacheRoot, pinned map[affinityKey]struct{},
	ttl TTLFunc, nowNanos int64) []verifiableGroup {
	buckets := make(map[affinityKey][]Entry)
	p.store.Range(func(e Entry) bool {
		if e.State != StateClean && e.State != StateUnverified {
			return true // awaiting_upload 不参与；未知状态同样跳过
		}
		if !rootKnown(roots, e.Storage) {
			return true
		}
		key := affinityKey{owner: e.Owner, volume: e.Volume, path: e.Path}
		if _, isPinned := pinned[key]; isPinned {
			return true
		}
		buckets[key] = append(buckets[key], e)
		return true
	})
	out := make([]verifiableGroup, 0, len(buckets))
	for _, entries := range buckets {
		head := oldestVerified(entries, ttl)
		if ttl != nil && !verifyDue(head, ttl, nowNanos) {
			continue // 整组未到核对期（代表即最早到期者）
		}
		out = append(out, verifiableGroup{
			entries:  entries,
			head:     head,
			orderKey: head.Ref().key(),
			dueNanos: verifyDueNanos(head, ttl),
		})
	}
	return out
}

// oldestVerified 返回组内**最早到期**（再按最久未访问、身份键）的条目，作为组的代表。
//
// 到期先后由 `LastVerifyAt + effectiveTTL` 决定；effectiveTTL==0 时等价于「最久未核对」。
func oldestVerified(entries []Entry, ttl TTLFunc) Entry {
	head := entries[0]
	headDue := verifyDueNanos(head, ttl)
	for _, e := range entries[1:] {
		due := verifyDueNanos(e, ttl)
		if due < headDue || (due == headDue && lessVerifyOrder(e, head)) {
			head, headDue = e, due
		}
	}
	return head
}

// lessVerifyOrder 是核对排序的次比较函数：(AccessAt↑, 身份键↑)——到期时间相同时的稳定序。
func lessVerifyOrder(a, b Entry) bool {
	if a.AccessAt != b.AccessAt {
		return a.AccessAt < b.AccessAt
	}
	return a.Ref().key() < b.Ref().key()
}

// sortVerifiableGroups 按组代表的**到期时间**升序排序（结果确定性）；TTL 模式下预算截断时
// 先核最早到期者。排序键预先算好，比较函数内不再构造 EntryRef.key。
//
// withDue=false（TTL 未接线/nil）时退回历史顺序：`LastVerifyAt↑, AccessAt↑, 身份键↑`。
func sortVerifiableGroups(groups []verifiableGroup, withDue bool) {
	sort.Slice(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if withDue && a.dueNanos != b.dueNanos {
			return a.dueNanos < b.dueNanos
		}
		if a.head.LastVerifyAt != b.head.LastVerifyAt {
			return a.head.LastVerifyAt < b.head.LastVerifyAt
		}
		if a.head.AccessAt != b.head.AccessAt {
			return a.head.AccessAt < b.head.AccessAt
		}
		return a.orderKey < b.orderKey
	})
}

// verifyRoundsRequired 是「远端核对判定的否定结论」所需的**连续轮次**（佐证阈值）。
//
// 取 2：单轮误判（外部后端瞬时不可靠）不足以删除本地缓存；两轮仍如此则基本可确证。
// 同一阈值用于两类否定结论：
//   - 远端不存在（`Entry.MissingRounds`，2026-11-30 生产实测：5 条被误删 4 条）；
//   - 远端内容已变（`Entry.StaleRounds`，依赖后端报的 size/mtime，同样可能滞后/近似）。
const verifyRoundsRequired = 2

// bumpEvidenceRounds 递增组内条目的「否定结论」轮次计数并返回**最小**轮次。
//
// **自行取锁**（与 clearEvidenceRoundsForKey 同口径，2026-12-01 修正）：早先的实现名为
// `...Locked` 却在**不持锁**的调用点（applyVerifyResult / handleRemoteMissing）使用，
// 内部经 `verifiableGroupLocked` 读了 `p.closed`/`p.rebuilding`/`p.pins` —— 而 `Pin`/`Unpin`
// 正是持 p.mu 写这些字段 ⇒ 与并发读形成数据竞争（`p.pins` 是普通 map，读写并发可致崩溃）。
//
// pick 选出要递增的字段；组内任一成员未达阈值 ⇒ 整组本轮都不删（成组语义：附属条目随
// 主条目一起判定）。
func (p *Pool) bumpEvidenceRounds(key affinityKey, pick func(*Entry) *int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	group, ok := p.verifiableGroupLocked(key, time.Now())
	if !ok {
		return 0
	}
	least := verifyRoundsRequired
	for i := range group {
		e := &group[i]
		ctr := pick(e)
		*ctr++
		_ = p.store.Put(*e)
		if *ctr < least {
			least = *ctr
		}
	}
	return least
}

// clearEvidenceRoundsForKey 清零某组条目的两类否定结论计数（自行取锁）。
//
// 两类一起清：进入本函数的语义是「本轮远端事实与本组一致」——缺失与陈旧都被推翻，
// 各自计数都必须归零（否则交替抖动会累积到下一次误判）。
func (p *Pool) clearEvidenceRoundsForKey(c verifyTarget) {
	key := affinityKey{owner: c.entry.Owner, volume: c.entry.Volume, path: c.entry.Path}
	p.mu.Lock()
	defer p.mu.Unlock()
	if group, ok := p.verifiableGroupLocked(key, time.Now()); ok {
		p.clearEvidenceRoundsLocked(group)
	}
}

// clearEvidenceRoundsLocked 在核对成功时清零两类否定结论计数（调用方持 p.mu）。
func (p *Pool) clearEvidenceRoundsLocked(group []Entry) {
	for _, e := range group {
		if e.MissingRounds == 0 && e.StaleRounds == 0 {
			continue
		}
		e.MissingRounds = 0
		e.StaleRounds = 0
		_ = p.store.Put(e)
	}
}

// verifyCandidate 核对一条候选：远端 Stat（池锁外）→ 锁内复核并分类 → 升级/改写/摘除。
func (p *Pool) verifyCandidate(ctx context.Context, c verifyTarget, stat StatFunc) verifyResult {
	size, mtime, err := stat(ctx, c.entry.Ref())
	switch {
	case err == nil && size < 0:
		// 非法元信息按真错误处理（保留 + 计数）：据此删除条目是不可信的判定依据。
		slog.Warn("缓存核对收到非法远端大小（条目保留）", "path", c.remoteRel, "size", size)
		return verifyResult{checked: 1, failed: 1}
	case err == nil:
		return p.applyVerifyResult(c, size, mtime)
	case errors.Is(err, fs.ErrNotExist):
		return p.handleRemoteMissing(c)
	default:
		// 真错误：不降级、不删除（缓存是加速层，远端抖动不得导致缓存数据被删）。
		slog.Warn("缓存核对远端查询失败（条目保留）", "path", c.remoteRel, "error", err)
		return verifyResult{checked: 1, failed: 1}
	}
}

// applyVerifyResult 用远端事实判定组：一致 ⇒ 升 clean 并记录基线；陈旧 ⇒ 两轮佐证后成组删。
//
// **判定必须基于锁内重取的当前组**：远端 Stat 是网络调用（可能耗时数秒），期间组内可能
// 新增/改写成员；拿请求前的候选快照做「陈旧 ⇒ 删组」授权会误删新成员（MEDIUM-3 安全
// 审查）。classifyGroupLocked 在锁内重取整组并复核可核对性，统一由它给出判定。
//
// **陈旧同样需要两轮佐证**（与缺失对称，2026-12-01）：后端报的 size/mtime 可能滞后/近似，
// 单轮不一致即删会让一次不可靠读数丢掉有效缓存。只有「连续两轮判陈旧」才成组删；
// 任一轮判定一致 ⇒ 两类计数一起清零（见 clearEvidenceRoundsForKey）。
func (p *Pool) applyVerifyResult(c verifyTarget, size, mtime int64) verifyResult {
	stale, promoted, done := p.classifyGroupLocked(c, size, mtime)
	if !done {
		// 组在锁外 IO 期间被并发改写/移除（或出现受保护成员/被 pin）：本轮不改动。
		return verifyResult{checked: 1}
	}
	if !stale {
		// 本轮远端与本组一致 ⇒ 缺失/陈旧两类计数一起清零并升 clean。
		p.clearEvidenceRoundsForKey(c)
		return verifyResult{checked: 1, promoted: promoted}
	}
	// 陈旧：先计数，未达阈值本轮不删（与 handleRemoteMissing 同一纪律）。
	staleCtr := func(e *Entry) *int { return &e.StaleRounds }
	if rounds := p.bumpEvidenceRounds(affinityKeyFor(c), staleCtr); rounds < verifyRoundsRequired {
		slog.Warn("缓存核对判陈旧但轮次不足（保留，等待下一轮佐证）",
			"path", c.remoteRel, "remote_size", size, "rounds", rounds)
		return verifyResult{checked: 1}
	}
	return p.removeStaleGroup(c, "远端内容已变化")
}

// affinityKeyFor 返回核对目标对应的文件级键。
func affinityKeyFor(c verifyTarget) affinityKey {
	return affinityKey{owner: c.entry.Owner, volume: c.entry.Volume, path: c.entry.Path}
}

// classifyGroupLocked 在锁内复核组状态：一致 ⇒ 升 clean、记录远端 mtime 基线、刷新核对时间；
// 陈旧 ⇒ 返回 stale=true（摘除由 handle 在锁内重取全组后完成，保证成组原子性）。
//
// done=false 表示组已被并发改写（形态指纹不符或成员消失）、被 pin，或出现受保护成员
// （非 clean/unverified、所在盘不在池中）⇒ 调用方本轮不做任何改动（下一轮重新核对）。
func (p *Pool) classifyGroupLocked(c verifyTarget, size, mtime int64) (stale bool, promoted int, done bool) {
	key := affinityKey{owner: c.entry.Owner, volume: c.entry.Volume, path: c.entry.Path}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	group, ok := p.verifiableGroupLocked(key, now)
	if !ok {
		return false, 0, false
	}
	if c.fingerprint != "" && groupFingerprint(group) != c.fingerprint {
		// 远端 Stat 采样的组形态已不是当前组（例如刚提交了新 clean 条目）：本轮不动。
		return false, 0, false
	}
	if groupStale(group, size, mtime) {
		return true, 0, true
	}
	return false, p.promoteGroupLocked(group, mtime, now.Unix()), true
}

// verifiableGroupLocked 在锁内取组并复核整体可核对性：组非空、未被 pin、成员全部是
// clean/unverified 且落在池内已知盘上。任何一条不满足都返回 ok=false（本轮不动）。
func (p *Pool) verifiableGroupLocked(key affinityKey, now time.Time) ([]Entry, bool) {
	if p.closed || p.rebuilding.Load() || p.pinnedLocked(key, now) {
		return nil, false
	}
	group := p.groupEntriesLocked(key)
	if len(group) == 0 {
		return nil, false
	}
	for _, e := range group {
		if e.State != StateClean && e.State != StateUnverified {
			return nil, false // awaiting_upload 等受保护成员：整组不动
		}
		if !rootKnown(p.roots, e.Storage) {
			return nil, false // 所在盘不在池中：物理文件不可控（与淘汰同口径）
		}
	}
	return group, true
}

// groupStale 报告组内是否有成员与远端事实不符（大小或远端 mtime 基线）。
func groupStale(group []Entry, size, mtime int64) bool {
	for _, e := range group {
		if !entryBytesMatch(e, size) || mtimeChanged(mtime, e.RemoteMTime) {
			return true
		}
	}
	return false
}

// promoteGroupLocked 把整组升为 clean、记录远端 mtime 基线并刷新核对时间，返回新升的条目数。
// 写状态库失败时返回 0（本轮不计入 promoted，条目保持原状由下一轮重试）。调用方须持有 p.mu。
func (p *Pool) promoteGroupLocked(group []Entry, mtime, nowUnix int64) int {
	promoted := 0
	for i := range group {
		if group[i].State != StateClean {
			promoted++
		}
		group[i].State = StateClean
		group[i].LastVerifyAt = nowUnix
		if mtime > 0 {
			// 记录远端基线：下一轮「远端 mtime 变了」即判陈旧。远端不报 mtime 时保留旧基线。
			group[i].RemoteMTime = mtime
		}
		if perr := p.store.Put(group[i]); perr != nil {
			slog.Warn("缓存核对升级写入状态库失败", "path", group[i].Path, "error", perr)
			return 0
		}
	}
	return promoted
}

// groupEntriesLocked 返回同一文件级键下的全部条目副本。
//
// 经状态库的**文件级索引**按组取数（KeysForFile + getByKey）：成本只与组大小有关，
// 不再为每个候选在池锁内做一次全表 Snapshot（P1-3）。
func (p *Pool) groupEntriesLocked(key affinityKey) []Entry {
	keys := p.store.KeysForFile(key.owner, key.volume, key.path)
	out := make([]Entry, 0, len(keys))
	for _, k := range keys {
		if e, ok := p.store.getByKey(k); ok {
			out = append(out, e)
		}
	}
	return out
}

// rootKnown 报告盘索引在池中是否有对应根句柄。
func rootKnown(roots map[int]*cacheRoot, idx int) bool {
	_, ok := roots[idx]
	return ok
}

// handleRemoteMissing 处理「远端明确不存在」：成组处理，其中重建产出且从未核对过的完整
// 条目改写为 awaiting_upload 待补传（设计 §7），其余删除。
//
// 为什么保留：本地写成功、远端失败时缓存条目是 awaiting_upload；若状态库落盘失败/丢失，重启后
// 该物理文件会被重建登记为 `unverified + Rebuilt`。核对时远端不存在 ⇒ 若一律删除，**唯一的
// 本地副本就被永久删除**（数据丢失）。窗口碎片（Part!=nil）不保留：分片不可补传。
func (p *Pool) handleRemoteMissing(c verifyTarget) verifyResult {
	// 缺失需**连续两轮**佐证才删（见 Entry.MissingRounds）：外部后端的元信息查询可能瞬时
	// 不可靠，一轮判定即删会把有效缓存清空（生产实测 4/5 条目被误删）。
	key := affinityKeyFor(c)
	missingCtr := func(e *Entry) *int { return &e.MissingRounds }
	if rounds := p.bumpEvidenceRounds(key, missingCtr); rounds < verifyRoundsRequired {
		return verifyResult{checked: 1}
	}
	// Lstat 在**池锁外**完成（见 probeSalvageGroup）：锁内只做状态复核与改写。
	probes := p.probeSalvageGroup(key)
	p.mu.Lock()
	doomed, removed, preserved, done := p.detachVerifyGroupLocked(key, true, probes, c.fingerprint)
	p.mu.Unlock()
	if !done {
		return verifyResult{checked: 1}
	}
	return p.deleteDetached(doomed, removed, "远端不存在", preserved)
}

// probeSalvageGroup 在池锁外对组内「可转待补传」的成员做盘面探测（Lstat），返回
// 「条目稳定键 → 探测结局」。组不可核对/为空时返回 nil（调用方按本轮不动处理）。
func (p *Pool) probeSalvageGroup(key affinityKey) map[string]salvageStatus {
	p.mu.Lock()
	group, ok := p.verifiableGroupLocked(key, time.Now())
	p.mu.Unlock()
	if !ok {
		return nil
	}
	out := make(map[string]salvageStatus, len(group))
	for _, e := range group {
		if !salvageableAsAwaitingUpload(e) {
			continue
		}
		root, known := p.roots[e.Storage]
		if !known {
			out[e.Ref().key()] = salvageFailed
			continue
		}
		out[e.Ref().key()] = probeSalvageable(e, root)
	}
	return out
} // removeStaleGroup 处理「远端内容与本地不一致」：成组摘除（组内无补传保护对象）。
func (p *Pool) removeStaleGroup(c verifyTarget, reason string) verifyResult {
	key := affinityKey{owner: c.entry.Owner, volume: c.entry.Volume, path: c.entry.Path}
	p.mu.Lock()
	doomed, removed, preserved, done := p.detachVerifyGroupLocked(key, false, nil, c.fingerprint)
	p.mu.Unlock()
	if !done {
		return verifyResult{checked: 1}
	}
	return p.deleteDetached(doomed, removed, reason, preserved)
}

// detachVerifyGroupLocked 在池锁内按 key **重新取全组**复核并摘除记录，返回待物理删除的
// 条目、已摘除记录数与被改写为 awaiting_upload 的条目数（成组原子性：候选快照之后新增的成员同样
// 参与保护判定）。
//
// done=false 表示本轮不得改动：池已关闭 / 正在重建（锁内复核，兜住「检查后摘除前」的窗口）、
// 组被 pin、组内出现受保护成员（非 clean/unverified），或成员所在盘不在池中（物理文件不可控；
// 也避免空根拼出相对路径，让删除/Lstat 落到进程工作目录）。fingerprint 非空时还要求组形态
// 与远端 Stat 采样时一致——不符即整组跳过（见 groupFingerprint；classify 与 detach 两段
// 之间同样可能有并发写入）。
//
// salvageRemoteMissing=true 时（远端明确不存在），把组内「Rebuilt && LastVerifyAt==0 &&
// Part==nil」的成员按**锁外探测结果**分流（probes 由 probeSalvageGroup 给出）：
//   - 物理文件仍在且是普通文件 ⇒ 锁内复核记录未变后改写为 awaiting_upload（唯一本地副本）；
//   - 无法确证（瞬时 Lstat 错误 / 探测期间记录被改写）⇒ 记录原样保留（本轮不动，下一轮重试）；
//   - 确证不存在 / 存在但非普通文件 ⇒ 只摘记录，**不**进物理删除队列（前者已无文件可删；
//     后者不是本层写的副本，删除无数据依据）。
//
// 其余成员照删并进入物理删除队列（删除前另有大小/mtime 复核）。
func (p *Pool) detachVerifyGroupLocked(key affinityKey, salvageRemoteMissing bool, probes map[string]salvageStatus, fingerprint string) (doomed []Entry, removed, preserved int, done bool) {
	group, ok := p.verifiableGroupLocked(key, time.Now())
	if !ok {
		return nil, 0, 0, false
	}
	if fingerprint != "" && groupFingerprint(group) != fingerprint {
		return nil, 0, 0, false
	}
	touched := make(map[int]struct{}, len(group))
	for _, e := range group {
		if salvageRemoteMissing && salvageableAsAwaitingUpload(e) {
			rem, pres := p.settleSalvageCandidateLocked(e, probes, touched)
			removed += rem
			preserved += pres
			continue
		}
		p.store.Delete(e.Ref())
		p.accounted[e.Storage] -= nonNegative(e.Size)
		touched[e.Storage] = struct{}{}
		removed++
		doomed = append(doomed, e)
	}
	for idx := range touched {
		p.syncUsageLocked(idx)
	}
	return doomed, removed, preserved, true
}

// settleSalvageCandidateLocked 按锁外探测结局收口一条「可转待补传」候选（调用方须持有
// p.mu）。返回本轮摘除的记录数与转 awaiting_upload 的条目数；已摘除的记录写进 touched（供
// 调用方回填记账）。
func (p *Pool) settleSalvageCandidateLocked(e Entry, probes map[string]salvageStatus, touched map[int]struct{}) (removed, preserved int) {
	st, probed := probes[e.Ref().key()]
	if !probed {
		return 0, 0 // 探测缺失（成员在探测后新增）：本轮不动，下一轮重试
	}
	switch st {
	case salvageDone:
		if p.salvageLocked(e) == salvageDone {
			return 0, 1
		}
		// 探测期间记录被改写/写状态库失败：记录原样保留，本轮不删数据。
		return 0, 0
	case salvageNotRegular, salvageGone:
		// 确证物理文件不可删（非普通文件 / 已不存在）⇒ 只摘记录，不入物理删除队列。
		p.dropRecordLocked(e)
		touched[e.Storage] = struct{}{}
		return 1, 0
	default: // salvageFailed：瞬时错误，记录原样保留
		return 0, 0
	}
}

// dropRecordLocked 只从状态库移除记录并释放记账（不做物理删除）。调用方须持有 p.mu。
func (p *Pool) dropRecordLocked(e Entry) {
	p.store.Delete(e.Ref())
	p.accounted[e.Storage] -= nonNegative(e.Size)
}

// salvageableAsAwaitingUpload 报告条目是否是「重建产出、从未核对过的完整条目」：远端不存在时它是
// 唯一的本地副本（可能是写成功但上传失败的数据），必须转为待补传而不是删除。窗口碎片
// （Part!=nil）不可补传，不予保留。
func salvageableAsAwaitingUpload(e Entry) bool {
	return e.Rebuilt && e.LastVerifyAt == 0 && e.Part == nil
}

// salvageStatus 是 salvageLocked 的三种结局。
type salvageStatus int

const (
	// salvageDone 表示条目已成功改写为 awaiting_upload。
	salvageDone salvageStatus = iota
	// salvageGone 表示**确证**物理文件已不在（fs.ErrNotExist）：记录不应保留为待补传
	// （留下「有记录无数据」的幽灵），但也没有任何物理文件可删（不进入删除队列）。
	salvageGone
	// salvageNotRegular 表示路径存在但不是普通文件（符号链接/目录/设备等）：记录按普通
	// 条目移除，但**不得**把它放进物理删除队列——它不是本层写的副本，删除没有数据依据，
	// 且可能与「临时错误」竞态（宁可留下异类对象，也不误删唯一副本）。
	salvageNotRegular
	// salvageFailed 表示无法确证物理文件的状态（Lstat 返回瞬时错误，如超时/EACCES/IO 错误）
	// 或状态库写入失败：记录原样保留，本轮不删数据（下一轮重试）。
	//
	// 瞬时错误绝不能被当成「不存在」：那会把唯一的本地副本（重建登记、尚未上传远端的数据）
	// 连记录一起删掉。只有 errors.Is(err, fs.ErrNotExist) 才允许走「确证不存在」路径。
	salvageFailed
)

// lstatEntryNames 按序 Lstat 条目可能存在的物理名（新布局在前，见 entryLocalNames），
// 返回首个成功探测的项。双路径兜底时**任一名失败都继续试下一个**（新路径父目录可能被
// 占位成普通文件而返回 ENOTDIR，不代表旧路径不可读）；全部失败时返回首个错误。
func lstatEntryNames(root *cacheRoot, names []string) (fs.FileInfo, error) {
	var firstErr error
	for _, rel := range names {
		info, err := root.h.Lstat(filepath.FromSlash(rel))
		if err == nil {
			return info, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return nil, firstErr
}

// probeSalvageable 在**池锁外**对候选做盘面探测，返回其结局（salvageDone 之外的三种
// 结局可直接用于分流；salvageDone 表示「确证是普通文件、可以改写」）。
//
// 为什么分两段：Lstat 是文件系统 IO，在 p.mu 内做会把整池的 Lookup/Commit/淘汰都堵住。
// 先锁外探测、再锁内按 ref 重取并复核「仍是可转候选」后才改写，改动窗口极小且不持 IO。
func probeSalvageable(e Entry, root *cacheRoot) salvageStatus {
	info, err := lstatEntryNames(root, entryLocalNames(e))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		slog.Warn("重建条目转待补传前确证本地文件已不存在，按普通条目处理",
			"path", e.Path, "error", err)
		return salvageGone
	case err != nil:
		slog.Warn("重建条目转待补传前检查本地文件失败（瞬时错误，记录保留待下轮重试）",
			"path", e.Path, "error", err)
		return salvageFailed
	case !info.Mode().IsRegular():
		slog.Warn("重建条目转待补传前发现本地路径不是普通文件（记录按普通条目处理，不物理删除）",
			"path", e.Path)
		return salvageNotRegular
	}
	return salvageDone
}

// salvageLocked 把候选条目改写为 awaiting_upload 并落状态库（调用方须持有 p.mu）。
//
// 探测（Lstat）已由调用方在**锁外**用 probeSalvageable 完成（log/IO 都不进池锁）；
// 本方法只用候选的**身份**在锁内重取记录，复核「仍是同一份可转候选（Rebuilt &&
// LastVerifyAt==0 && Part==nil）」，通过后才改写——探测期间被并发改写/移除的记录直接
// 放弃（下一轮重试）。
//
// 结局严格区分（安全审查义务）：
//   - `fs.ErrNotExist` ⇒ salvageGone（确证不存在，允许摘记录；无文件可删）；
//   - 存在但不是普通文件（符号链接/目录）⇒ salvageNotRegular（摘记录，但**不得**物理删除）；
//   - 其它错误（瞬时 IO/权限）⇒ salvageFailed：保留记录，本轮不删任何东西。
//
// 写状态库失败同样返回 salvageFailed（记录原样保留，本轮不删数据）。
func (p *Pool) salvageLocked(e Entry) salvageStatus {
	cur, ok := p.store.Get(e.Ref())
	if !ok || !salvageableAsAwaitingUpload(cur) {
		return salvageFailed // 记录在锁外探测期间被改写/移除：本轮不动
	}
	cur.State = StateAwaitingUpload
	perr := p.store.Put(cur)
	if perr != nil {
		slog.Warn("缓存核对转待补传写入状态库失败（记录保持原状）", "path", cur.Path, "error", perr)
		return salvageFailed
	}
	slog.Warn("远端已不存在，重建条目转为待补传（awaiting_upload）", "path", cur.Path, "bytes", nonNegative(cur.Size))
	return salvageDone
}

// deleteDetached 在池锁外删除已被摘除条目的物理文件并落盘（复用淘汰的删除前复核），
// 汇总本轮计数：removed 是**本轮摘除的条目数**（含未进入物理删除队列的记录，如确证不存在/
// 非普通文件），doomed 是其中待物理删除的部分。
func (p *Pool) deleteDetached(doomed []Entry, removed int, reason string, preserved int) verifyResult {
	if len(doomed) > 0 {
		files := make([]evictedFile, 0, len(doomed))
		for _, e := range doomed {
			root, known := p.roots[e.Storage]
			if !known {
				continue // 纵深防御：未知盘不得拼相对路径（M-1）
			}
			files = append(files, evictedFileFromEntry(root, e))
		}
		// 物理删除在池锁外执行（复用淘汰的删除前复核，语义一致）。
		if derr := removeEvictedFiles(files); derr != nil {
			slog.Warn("缓存核对删除物理文件失败", "reason", reason, "error", derr)
		}
	}
	if removed > 0 {
		slog.Info("缓存核对清出条目", "reason", reason, "entries", removed)
	}
	if removed > 0 || preserved > 0 {
		if ferr := p.store.Flush(); ferr != nil {
			slog.Warn("缓存核对落盘状态库失败", "error", ferr)
		}
	}
	return verifyResult{checked: 1, removed: removed, preserved: preserved}
}

// entryBytesMatch 报告条目的本地字节数与远端大小是否相容。
//
// 完整条目（Part==nil）要求严格相等；部分条目只覆盖一个对齐窗口，故按远端大小截断到
// [Off, End) 后应有 bytes 比对——末窗口随远端文件尾截断，远端短于窗口起点即不相容。
func entryBytesMatch(e Entry, remoteSize int64) bool {
	if e.Part == nil {
		return nonNegative(e.Size) == remoteSize
	}
	want := e.Part.End - e.Part.Off
	if remoteSize < e.Part.Off {
		return false
	}
	if avail := remoteSize - e.Part.Off; avail < want {
		want = avail
	}
	return nonNegative(e.Size) == want
}

// mtimeChanged 报告远端 mtime 是否偏离了上次记录的**远端基线**。
//
// 远端不报 mtime（<=0）或尚无基线（RemoteMTime<=0）时无法判定，返回 false（首轮只记录基线）。
// 记录侧 MTime 是**本地副本落盘时刻**，与远端对象 mtime 不同源，故这里刻意不与它比对
// （按等值比对会在第一次核对时删掉全部读缓存条目）。
func mtimeChanged(remoteMTime, baseline int64) bool {
	if remoteMTime <= 0 || baseline <= 0 {
		return false
	}
	return remoteMTime != baseline
}

// autoVerifyBudget 把「budget<=0 = 按条目数自动」换算为每轮条目数：以 24h 覆盖条目集一遍
// 为基准按 interval 分摊，每轮至少 1 条，且不超过 verifyMaxRatePerSecond × interval 的
// 速率上限（设计 §5.1「N/86400 上限 8/s」）。
func autoVerifyBudget(entries int, interval time.Duration) int {
	if entries <= 0 {
		return 0
	}
	if interval <= 0 {
		interval = DefaultVerifyInterval
	}
	base := max(int64(verifyAutoBaseline/interval), 1)
	budget := max((int64(entries)+base-1)/base, 1)
	if cap := rateBudget(interval); budget > cap {
		budget = cap
	}
	return int(budget)
}

// rateBudget 返回 interval 内按 verifyMaxRatePerSecond 允许的条目数（至少 1）。
func rateBudget(interval time.Duration) int64 {
	perSecond := int64(interval / time.Second)
	if perSecond < 1 {
		return 1
	}
	if perSecond > math.MaxInt64/verifyMaxRatePerSecond {
		return math.MaxInt64
	}
	return perSecond * verifyMaxRatePerSecond
}

// verifiableCount 返回当前可核对的条目数（clean/unverified 且落在池内已知盘上）。
func (p *Pool) verifiableCount() int {
	p.mu.Lock()
	roots := p.roots
	p.mu.Unlock()
	n := 0
	p.store.Range(func(e Entry) bool {
		if e.State != StateClean && e.State != StateUnverified {
			return true
		}
		if !rootKnown(roots, e.Storage) {
			return true
		}
		n++
		return true
	})
	return n
}

// VerifyWorker 是缓存池的后台新鲜度核对 worker。
//
// 与淘汰 worker 同一生命周期模式：显式 Start/Stop（或取消 Start 传入的 ctx），
// **默认不启动**——由装配层按 `ttl_verify`/`verify_budget` 决定。库内绝不自行拉起无生命
// 周期的 goroutine。worker 不持有 p.mu：每轮调用 VerifyOnce（内部自行加锁、锁外做远端 IO）。
type VerifyWorker struct {
	pool     *Pool
	interval time.Duration
	budget   int
	stat     StatFunc
	// ttl 是条目级核对到期周期（`policy[].ttl` 接线；nil = 不按 TTL 过滤）。
	ttl TTLFunc
	// roundHook 在每轮结束后被调用，供测试注入确定性观察点（生产恒为 nil）。
	roundHook func()

	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	done    chan struct{}
}

// StartVerify 启动后台核对循环（非阻塞）：先立即执行一轮，之后按 interval 巡检，ctx 取消
// 或 StopVerify 时退出。interval<=0 ⇒ DefaultVerifyInterval；budget<=0 ⇒ 按条目数自动；
// stat 为 nil ⇒ 不启动并告警（缺回调是装配错误，不得静默变成「永不核对」）。
//
// ttl 是**可选的条目级核对到期周期**（`policy[].ttl` 接线）：非 nil 时每轮按到期时间筛选
// 候选（未到期条目跳过；池 ticker 仍为 interval ⇒ 短 TTL（< interval）最多晚一个 interval
// 才核对）。条目 TTL 为 0 表示「无额外限制」⇒ 每轮都参与候选（节流由 ticker 承担，不会
// 退化成 2× interval 的精确边界等待）。nil 时与历史行为一致。
//
// 重复 StartVerify 为空操作；已停止后可再次 StartVerify。running 置位在 p.mu 临界区里完成，
// 并发 StartVerify 不会拉起两个循环。
func (p *Pool) StartVerify(ctx context.Context, interval time.Duration, budget int, stat StatFunc, ttl ...TTLFunc) {
	if stat == nil {
		slog.Warn("缓存核对未提供远端 Stat 回调，worker 不启动", "state_path", p.store.path)
		return
	}
	if interval <= 0 {
		interval = DefaultVerifyInterval
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		slog.Warn("缓存池已关闭，核对 worker 不启动", "state_path", p.store.path)
		return
	}
	w := p.verify
	if w == nil {
		w = &VerifyWorker{pool: p}
		p.verify = w
	}
	if w.beginRun() {
		p.mu.Unlock()
		return // 已在运行：空操作
	}
	w.interval, w.budget, w.stat, w.ttl = interval, budget, stat, firstTTL(ttl)
	runCtx, done := w.armRunLocked(ctx)
	p.verifyDone = done
	p.mu.Unlock()
	go w.loop(runCtx, done)
}

// StopVerify 停止后台核对循环并等待其 goroutine 退出（幂等；未启动时为空操作）。
func (p *Pool) StopVerify() {
	p.mu.Lock()
	w := p.verify
	p.verify = nil
	p.mu.Unlock()
	if w != nil {
		w.Stop()
	}
}

// VerifyRunning 报告后台核对循环当前是否在运行（只读、并发安全）。
//
// 判据分两级：
//   - 已登记 worker：以它的 `running` 标记为准（循环是否仍在干活）；
//   - **未登记但最近一次运行的 goroutine 尚未退出**：经 `verifyDone` 通道非阻塞探测检出。
//
// 只查登记表（`p.verify != nil`）无法区分「已注销但 goroutine 仍在跑」——这是装配层重估
// 要消除的错配（worker 会继续用旧卷视图 Stat 池内其它卷的 rel ⇒ 误删条目），故用 done
// 通道兜住这段窗口。`StopVerify` 正常返回时 goroutine 已 join，探测结果为 false。
func (p *Pool) VerifyRunning() bool {
	p.mu.Lock()
	w := p.verify
	done := p.verifyDone
	p.mu.Unlock()
	if w != nil {
		w.mu.Lock()
		running := w.running
		w.mu.Unlock()
		return running
	}
	if done == nil {
		return false
	}
	select {
	case <-done:
		return false // 最近一次运行的 goroutine 已退出
	default:
		return true // 已注销但仍在退出途中（或 Stop 未等待 join）
	}
}

// beginRun 在 worker 未运行时原子地置位 running（判空与置位在同一临界区，调用方须持有 p.mu，
// 因此并发 StartVerify 只有一个能把 running 从 false 翻到 true）。返回 true 表示**此前已在运行**。
func (w *VerifyWorker) beginRun() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running {
		return true
	}
	w.running = true
	return false
}

// armRunLocked 为一次运行准备 cancel/done 句柄（调用方须持有 p.mu 且已通过 beginRun 置位）。
func (w *VerifyWorker) armRunLocked(ctx context.Context) (context.Context, chan struct{}) {
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	w.cancel, w.done = cancel, done
	return runCtx, done
}

// Stop 停止后台循环并等待其 goroutine 退出（幂等；未启动时为空操作）。
func (w *VerifyWorker) Stop() {
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.cancel, w.done, w.running = nil, nil, false
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// loop 是后台核对循环：立即执行一轮，之后按 interval 巡检，ctx 取消即退出。
func (w *VerifyWorker) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	defer w.clearRun(done)
	w.round(ctx)
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.round(ctx)
		}
	}
}

// clearRun 在循环退出时复位 running 状态（仅当 done 仍是本次运行的句柄）。
func (w *VerifyWorker) clearRun(done chan struct{}) {
	w.mu.Lock()
	if w.done == done {
		w.running, w.cancel, w.done = false, nil, nil
	}
	w.mu.Unlock()
}

// round 执行一轮核对：单轮的远端错误只告警（条目原样保留），不中断后续轮次。
func (w *VerifyWorker) round(ctx context.Context) {
	if w.roundHook != nil {
		defer w.roundHook()
	}
	budget := w.budget
	if budget <= 0 {
		budget = autoVerifyBudget(w.pool.verifiableCount(), w.interval)
	}
	stats, err := w.pool.VerifyOnce(ctx, budget, w.stat, w.ttl)
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.Warn("缓存核对失败", "error", err)
		return
	}
	if stats.Checked > 0 {
		slog.Info("缓存核对完成", "checked", stats.Checked, "promoted", stats.Promoted,
			"removed", stats.Removed, "preserved", stats.Preserved, "failed", stats.Failed)
	}
}
