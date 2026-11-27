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
//  1. **local_only 不参与**：其数据尚未上传远端，远端 Stat 既不能证明也不能否定它；
//     删掉它会丢失补传依据（数据丢失）。
//  2. **成组判定**：同一 (owner, volume, path) 的完整条目与全部部分条目共享同一个远端
//     对象，任一条目判定陈旧 ⇒ 整组清出；组内出现 local_only 等受保护成员 ⇒ 整组跳过
//     （宁可少清，也不删待补传的数据）。
//  3. **远端真错误不降级**：超时/权限等错误只计数并触发本轮失败退避，条目原样保留
//     （缓存是加速层，远端抖动不得变成缓存数据被删）。
//  4. **远端调用一律在池锁外**：锁内只取候选快照、复核并摘除记录（记账与 EvictTo 走同一
//     路径 `accounted` + `syncUsageLocked`），物理删除在锁外（复用淘汰的删除前复核）。
//
// 大小判据：完整条目按整体 Size；部分条目按「远端大小截断到 [Off, End) 后的应有字节数」。
// mtime 判据：条目记录的 MTime 是**本地副本落盘时刻**，与远端对象 mtime 无同源关系，故只
// 把「远端 mtime 晚于 LastVerifyAt」当作陈旧证据（远端不报 mtime 时只看大小）。
package cache

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"path/filepath"
	"sort"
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
// 远端对象不存在必须以 fs.ErrNotExist 表达（经 errors.Is 识别）；其它错误视为「本轮无法
// 判定」，条目原样保留。rel 是远端卷内相对路径（含 owner 首段）。
type StatFunc func(ctx context.Context, rel string) (size, mtime int64, err error)

// VerifyStats 是一轮核对的计数（供调用方记录日志 / metrics）。
type VerifyStats struct {
	// Checked 是本轮发起远端 Stat 的条目数。
	Checked int
	// Promoted 是因与远端一致而**由 unverified 升为 clean** 的条目数。
	Promoted int
	// Removed 是因陈旧/远端不存在而被清出的条目数（成组清出时按实际条目数计）。
	Removed int
	// Failed 是远端 Stat 返回真错误的条目数。
	Failed int
}

// VerifyOnce 核对一轮：按 budget 抽样 clean/unverified 条目，与远端 Stat 比对大小
// （及 mtime 新鲜度证据）。
//
// 规则：一致 ⇒ clean（刷新 LastVerifyAt）；不一致或远端不存在 ⇒ **成组**删条目
// （local_only 不参与；组内受保护成员使整组跳过）；远端 Stat 真错误 ⇒ 保留条目并计数。
// 连续 Stat 错误达到 verifyFailureBackoff 时提前结束本轮（失败退避）。
//
// budget<=0 表示不设上限（核对全部候选）；后台 worker 会把配置的「0 = 自动」换算成具体
// 数值（见 autoVerifyBudget）后传入。重建进行中本轮直接跳过（返回零结果、nil error）；
// 池已关闭返回 ErrPoolClosed；stat 为 nil 返回错误（装配错误不得静默变成「永不核对」）。
func (p *Pool) VerifyOnce(ctx context.Context, budget int, stat StatFunc) (VerifyStats, error) {
	if stat == nil {
		return VerifyStats{}, errors.New("cache: 核对缺少远端 Stat 回调")
	}
	cands, err := p.verifyCandidates(ctx, budget)
	if err != nil {
		return VerifyStats{}, err
	}
	var stats VerifyStats
	var consecutive int
	for _, c := range cands {
		if ctx.Err() != nil {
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
	if stats.Promoted > 0 {
		// 升 clean 的状态迁移必须落盘，否则重启后又退回 unverified（只多一次核对，但会让
		// 「已核对」信息随进程消失）。
		if ferr := p.store.Flush(); ferr != nil {
			slog.Warn("缓存核对升级落盘失败", "error", ferr)
		}
	}
	return stats, nil
}

// add 把单条候选的判定结果累加进统计。
func (s *VerifyStats) add(r verifyResult) {
	s.Checked += r.checked
	s.Promoted += r.promoted
	s.Removed += r.removed
	s.Failed += r.failed
}

// verifyResult 是单条候选的判定结果。
type verifyResult struct {
	checked  int
	promoted int
	removed  int
	failed   int
}

// verifyTarget 是一条待核对条目：成组的代表条目（远端坐标与条目 Path 相同）。
type verifyTarget struct {
	entry Entry
	// remoteRel 是远端卷内相对路径（与 Entry.Path 相同；显式命名以强调这是远端坐标）。
	remoteRel string
}

// verifiableGroup 是一个可核对的成组单元。
type verifiableGroup struct {
	entries []Entry
	head    Entry
}

// verifyCandidates 在池锁内按预算挑出本轮待核对的组代表。
//
// 排序键恒为 `(LastVerifyAt↑, AccessAt↑, 身份键↑)`：最久未核对者优先，其次最久未访问者
// （冷数据最可能在远端已被替换），身份键兜底保证结果确定（不依赖 map 顺序）。
func (p *Pool) verifyCandidates(ctx context.Context, budget int) ([]verifyTarget, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	if p.rebuilding.Load() {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	groups := p.verifiableGroupsLocked()
	sortVerifiableGroups(groups)
	limit := budget
	if limit <= 0 || limit > len(groups) {
		limit = len(groups)
	}
	out := make([]verifyTarget, 0, limit)
	for _, g := range groups[:limit] {
		out = append(out, verifyTarget{entry: g.head, remoteRel: g.head.Path})
	}
	return out, nil
}

// verifiableGroupsLocked 汇总可核对的组：组内全部条目必须是 clean/unverified 且落在池内
// 已知盘上，且整组未被 pin（读者正在使用，本轮跳过；租约到期后自然恢复）。
// 调用方须持有 p.mu。
func (p *Pool) verifiableGroupsLocked() []verifiableGroup {
	now := time.Now()
	p.purgeExpiredPinsLocked(now)
	byKey := make(map[affinityKey]*[]Entry)
	for _, e := range p.store.Snapshot() {
		if e.State != StateClean && e.State != StateUnverified {
			continue // local_only 不参与；未知状态同样跳过
		}
		if _, known := p.roots[e.Storage]; !known {
			continue
		}
		key := affinityKey{owner: e.Owner, volume: e.Volume, path: e.Path}
		if p.pinnedLocked(key, now) {
			continue
		}
		slice, ok := byKey[key]
		if !ok {
			slice = &[]Entry{}
			byKey[key] = slice
		}
		*slice = append(*slice, e)
	}
	out := make([]verifiableGroup, 0, len(byKey))
	for _, entries := range byKey {
		out = append(out, verifiableGroup{entries: *entries, head: oldestVerified(*entries)})
	}
	return out
}

// oldestVerified 返回组内最久未核对（再按最久未访问、身份键）的条目，作为组的代表。
func oldestVerified(entries []Entry) Entry {
	head := entries[0]
	for _, e := range entries[1:] {
		if lessVerifyOrder(e, head) {
			head = e
		}
	}
	return head
}

// lessVerifyOrder 是核对排序的比较函数：(LastVerifyAt↑, AccessAt↑, 身份键↑)。
func lessVerifyOrder(a, b Entry) bool {
	if a.LastVerifyAt != b.LastVerifyAt {
		return a.LastVerifyAt < b.LastVerifyAt
	}
	if a.AccessAt != b.AccessAt {
		return a.AccessAt < b.AccessAt
	}
	return a.ref().key() < b.ref().key()
}

// sortVerifiableGroups 按组代表条目的核对顺序排序（结果确定性）。
func sortVerifiableGroups(groups []verifiableGroup) {
	sort.Slice(groups, func(i, j int) bool { return lessVerifyOrder(groups[i].head, groups[j].head) })
}

// verifyCandidate 核对一条候选：远端 Stat（池锁外）→ 锁内复核并分类 → 升级或摘除。
func (p *Pool) verifyCandidate(ctx context.Context, c verifyTarget, stat StatFunc) verifyResult {
	size, mtime, err := stat(ctx, c.remoteRel)
	switch {
	case err == nil:
		return p.applyVerifyResult(c, size, mtime)
	case errors.Is(err, fs.ErrNotExist):
		return p.dropStaleGroup(c, "远端不存在")
	default:
		// 真错误：不降级、不删除（缓存是加速层，远端抖动不得导致缓存数据被删）。
		slog.Warn("缓存核对远端查询失败（条目保留）", "path", c.remoteRel, "error", err)
		return verifyResult{checked: 1, failed: 1}
	}
}

// applyVerifyResult 用远端事实判定组：一致 ⇒ 升 clean 并刷新核对时间；陈旧 ⇒ 成组删。
func (p *Pool) applyVerifyResult(c verifyTarget, size, mtime int64) verifyResult {
	stale, promoted, done := p.classifyGroupLocked(c, size, mtime)
	if !done {
		// 组在锁外 IO 期间被并发改写/移除（或出现受保护成员/被 pin）：本轮不改动。
		return verifyResult{checked: 1}
	}
	if len(stale) > 0 {
		return p.removeStaleEntries(stale, "远端内容已变化")
	}
	return verifyResult{checked: 1, promoted: promoted}
}

// classifyGroupLocked 在锁内复核组状态并分类：返回需摘除的条目（陈旧）或升级条目数。
//
// done=false 表示组已被并发改写（成员状态/大小变化）、被 pin，或出现 local_only 等受保护
// 成员 ⇒ 调用方本轮不做任何改动（下一轮重新核对）。
func (p *Pool) classifyGroupLocked(c verifyTarget, size, mtime int64) (stale []Entry, promoted int, done bool) {
	key := affinityKey{owner: c.entry.Owner, volume: c.entry.Volume, path: c.entry.Path}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.rebuilding.Load() {
		return nil, 0, false
	}
	if p.pinnedLocked(key, now) {
		return nil, 0, false
	}
	group := p.groupEntriesLocked(key)
	if len(group) == 0 {
		return nil, 0, false
	}
	staleNow := false
	for i := range group {
		e := group[i]
		switch {
		case e.State != StateClean && e.State != StateUnverified:
			return nil, 0, false // local_only 等受保护成员：整组不动
		case !entryBytesMatch(e, size):
			staleNow = true
		case mtimeIsNewer(mtime, e.LastVerifyAt):
			staleNow = true
		}
	}
	if staleNow {
		return group, 0, true
	}
	nowUnix := now.Unix()
	for i := range group {
		if group[i].State != StateClean {
			promoted++
		}
		group[i].State = StateClean
		group[i].LastVerifyAt = nowUnix
		if perr := p.store.Put(group[i]); perr != nil {
			slog.Warn("缓存核对升级写入状态库失败", "path", group[i].Path, "error", perr)
			return nil, 0, false
		}
	}
	return nil, promoted, true
}

// groupEntriesLocked 返回同一文件级键下的全部条目副本。
func (p *Pool) groupEntriesLocked(key affinityKey) []Entry {
	var out []Entry
	for _, e := range p.store.Snapshot() {
		if e.Owner == key.owner && e.Volume == key.volume && e.Path == key.path {
			out = append(out, e)
		}
	}
	return out
}

// dropStaleGroup 在远端明确不存在时成组删条目。
func (p *Pool) dropStaleGroup(c verifyTarget, reason string) verifyResult {
	key := affinityKey{owner: c.entry.Owner, volume: c.entry.Volume, path: c.entry.Path}
	now := time.Now()
	p.mu.Lock()
	if p.closed || p.rebuilding.Load() || p.pinnedLocked(key, now) {
		p.mu.Unlock()
		return verifyResult{checked: 1}
	}
	group := p.groupEntriesLocked(key)
	p.mu.Unlock()
	for _, e := range group {
		if e.State != StateClean && e.State != StateUnverified {
			return verifyResult{checked: 1} // 组内有受保护成员：整组不动
		}
	}
	if len(group) == 0 {
		return verifyResult{checked: 1}
	}
	return p.removeStaleEntries(group, reason)
}

// removeStaleEntries 摘除一组陈旧条目：锁内删记录 + 回填记账（与 EvictTo 同一路径），
// 锁外删除物理文件（先复核大小/mtime，尽力避免误删并发写入刚转正的新文件），最后落盘快照。
func (p *Pool) removeStaleEntries(entries []Entry, reason string) verifyResult {
	p.mu.Lock()
	doomed := make([]Entry, 0, len(entries))
	touched := make(map[int]struct{}, len(entries))
	for _, e := range entries {
		cur, ok := p.store.Get(e.ref())
		if !ok || cur.State != e.State || cur.Size != e.Size || cur.Storage != e.Storage {
			continue // 已被并发改写/移除：跳过（下一轮重新判定）
		}
		if cur.State == StateLocalOnly {
			continue // 纵深防御：受保护条目永不因核对删除
		}
		p.store.Delete(cur.ref())
		if _, known := p.roots[cur.Storage]; known {
			p.accounted[cur.Storage] -= nonNegative(cur.Size)
			touched[cur.Storage] = struct{}{}
		}
		doomed = append(doomed, cur)
	}
	for idx := range touched {
		p.syncUsageLocked(idx)
	}
	p.mu.Unlock()

	if len(doomed) == 0 {
		return verifyResult{checked: 1}
	}
	files := make([]evictedFile, 0, len(doomed))
	for _, e := range doomed {
		files = append(files, evictedFile{
			path:  filepath.Join(p.roots[e.Storage], filepath.FromSlash(e.ref().LocalName())),
			size:  nonNegative(e.Size),
			mtime: e.MTime,
		})
	}
	// 物理删除在池锁外执行（复用淘汰的删除前复核，语义一致）。
	if derr := removeEvictedFiles(files); derr != nil {
		slog.Warn("缓存核对删除物理文件失败", "reason", reason, "error", derr)
	}
	if ferr := p.store.Flush(); ferr != nil {
		slog.Warn("缓存核对落盘状态库失败", "error", ferr)
	}
	slog.Info("缓存核对清出条目", "reason", reason, "entries", len(doomed))
	return verifyResult{checked: 1, removed: len(doomed)}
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

// mtimeIsNewer 报告远端 mtime 是否构成「内容在上次核对之后被修改」的证据。
//
// 远端不报 mtime（<=0）或该条目从未核对过（lastVerifyAt<=0）时没有证据，返回 false。
// 记录侧 MTime 是**本地副本落盘时刻**，与远端对象 mtime 不同源，故这里刻意不与它比对
// （按等值比对会在第一次核对时删掉全部读缓存条目）。
func mtimeIsNewer(remoteMTime, lastVerifyAt int64) bool {
	if remoteMTime <= 0 || lastVerifyAt <= 0 {
		return false
	}
	if lastVerifyAt > math.MaxInt64/int64(time.Second) {
		return false // 快照被注入异常值：不作证据（避免乘法溢出反转判断）
	}
	return remoteMTime > lastVerifyAt*int64(time.Second)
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
	base := int64(verifyAutoBaseline / interval)
	if base < 1 {
		base = 1
	}
	budget := (int64(entries) + base - 1) / base
	if budget < 1 {
		budget = 1
	}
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
	defer p.mu.Unlock()
	n := 0
	for _, e := range p.store.Snapshot() {
		if e.State != StateClean && e.State != StateUnverified {
			continue
		}
		if _, known := p.roots[e.Storage]; !known {
			continue
		}
		n++
	}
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
// 重复 StartVerify 为空操作；已停止后可再次 StartVerify。
func (p *Pool) StartVerify(ctx context.Context, interval time.Duration, budget int, stat StatFunc) {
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
	running := p.verify != nil && p.verify.isRunning()
	if !running {
		p.verify = &VerifyWorker{pool: p, interval: interval, budget: budget, stat: stat}
	}
	w := p.verify
	p.mu.Unlock()
	if !running {
		w.Start(ctx)
	}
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

// isRunning 报告 worker 是否在运行。
func (w *VerifyWorker) isRunning() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running
}

// Start 启动后台核对循环（非阻塞）：先立即执行一轮，之后按周期巡检，ctx 取消或 Stop
// 时退出。重复 Start 为空操作。
func (w *VerifyWorker) Start(ctx context.Context) {
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	w.running, w.cancel, w.done = true, cancel, done
	w.mu.Unlock()
	go w.loop(runCtx, done)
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
	stats, err := w.pool.VerifyOnce(ctx, budget, w.stat)
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.Warn("缓存核对失败", "error", err)
		return
	}
	if stats.Checked > 0 {
		slog.Info("缓存核对完成", "checked", stats.Checked, "promoted", stats.Promoted,
			"removed", stats.Removed, "failed", stats.Failed)
	}
}
