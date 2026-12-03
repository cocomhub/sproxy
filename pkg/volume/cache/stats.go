// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// stats.go 是缓存池的**进程内累计指标**（设计 §15）：命中/未命中、命中延迟、
// 淘汰量、核对结果、写穿本地失败与 fail-open 降级次数。
//
// 为什么计数放在能力包而不是服务端：命中与未命中只能由读写路径（CachedFS）判定，
// 淘汰/核对只能由 Pool 判定；把它们留在发生地点、以原子计数暴露快照，装配层只做渲染
// （`/metrics` 的 HTTP 面留在 pkg/server，R6 作用域约束）。
//
// 指标是**进程内累计**：重启归零（与仓库其它 metrics 语义一致）。池被禁用/未装配时
// 快照全零，渲染层据此跳过该池（不伪造 0，见 docs/api.md）。
package cache

import (
	"maps"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// HitLatencyNanosThresholds 是命中延迟直方图的桶上界（纳秒）。
//
// 值域覆盖「本地文件打开 + 元数据探测」的常见耗时：亚毫秒到秒级。与
// `pkg/server/metrics.WriteHistogram` 的 `le` 口径一致（累计桶，`+Inf` 兜底）。
var HitLatencyNanosThresholds = []time.Duration{
	100 * time.Microsecond,
	500 * time.Microsecond,
	time.Millisecond,
	5 * time.Millisecond,
	10 * time.Millisecond,
	50 * time.Millisecond,
	100 * time.Millisecond,
	500 * time.Millisecond,
	time.Second,
}

// latencyHistogram 是手写无锁桶直方图（与 pkg/server/metrics 的同名实现同构，
// 刻意不互相 import：能力包不得反向依赖服务端作用域，R6）。
type latencyHistogram struct {
	buckets []atomic.Int64
	sum     atomic.Int64
	count   atomic.Int64
}

// newLatencyHistogram 构造一个与 HitLatencyNanosThresholds 对齐的直方图。
func newLatencyHistogram() latencyHistogram {
	return latencyHistogram{buckets: make([]atomic.Int64, len(HitLatencyNanosThresholds)+1)}
}

// observe 记录一次观测：Prometheus 语义的 `le` 桶为累计计数。
func (h *latencyHistogram) observe(d time.Duration) {
	if h == nil || len(h.buckets) == 0 {
		return
	}
	n := int64(d)
	i := sort.Search(len(HitLatencyNanosThresholds), func(i int) bool { return n <= int64(HitLatencyNanosThresholds[i]) })
	for j := i; j < len(h.buckets); j++ {
		h.buckets[j].Add(1)
	}
	h.sum.Add(n)
	h.count.Add(1)
}

// snapshot 复制桶计数并返回累计和与样本数。
func (h *latencyHistogram) snapshot() ([]int64, int64, int64) {
	if h == nil || len(h.buckets) == 0 {
		return nil, 0, 0
	}
	out := make([]int64, len(h.buckets))
	for i := range h.buckets {
		out[i] = h.buckets[i].Load()
	}
	return out, h.sum.Load(), h.count.Load()
}

// cacheStats 是 Pool 内部的全部原子计数（值字段；Pool 恒以指针使用，不会被复制）。
type cacheStats struct {
	hits   atomic.Int64
	misses atomic.Int64
	// hitLatency 只统计**命中**时的本地打开耗时；未命中不计入（远端 RTT 会淹没信号）。
	hitLatency latencyHistogram

	evictedEntries atomic.Int64
	evictedBytes   atomic.Int64

	verifyChecked  atomic.Int64
	verifyMismatch atomic.Int64

	teeFail  atomic.Int64
	degraded atomic.Int64
	// panicRecovered 是缓存侧 panic 被 recover 并 fail-open 的次数（P2-3）。
	// 与 degraded 分开：degraded 表达「盘满/无盘」这类**容量/健康**降级，panic 表达
	// **代码缺陷**，运维处置完全不同（前者扩盘，后者修 bug）。
	panicRecovered atomic.Int64

	// emptyDirsPruned 是**删除后自动清理的空目录数**（prune.go）。它让「删除即检查」这个
	// 自动行为可观测：运维删完缓存跑一次 `cache doctor` / 看 pool stats，就能确认自动清理
	// 真的发生了（而不是只相信「代码里有调用」）。
	emptyDirsPruned atomic.Int64

	// 落盘/淘汰/核对的**耗时与轮次**观测（可观测性要求：Flush 耗时、evictTo 每轮时长、
	// VerifyOnce 单轮时长）。状态库自身的快照/落盘计数经 Store.Metrics 读取。
	evictRounds    atomic.Int64
	evictNanos     atomic.Int64
	evictMaxNanos  atomic.Int64
	evictRoundEnts atomic.Int64
	verifyRounds   atomic.Int64
	verifyNanos    atomic.Int64
	verifyMaxNanos atomic.Int64

	// renderMu 串行化 VolumeStats 的**全量快照构建**（`/metrics` 读面）：
	// 两者都要求「同一次快照内的各计数互相一致」，且都不希望在百万条目的池上反复重建 map。
	// 锁粒度只覆盖一次完整快照的拷贝（不覆盖其后的渲染/JSON 编码）。
	renderMu sync.Mutex
	// volumeCache 是上一次构建的「池维度的按卷统计」（与 volumeGen 同代才有效）。
	volumeCache []VolumeStats
	volumeGen   uint64
}

// StatsSnapshot 是缓存池指标的一次性快照（供 `/metrics` 渲染）。
type StatsSnapshot struct {
	Hits   int64
	Misses int64
	// HitLatencyBuckets 与 HitLatencyNanosThresholds 对齐（长度为 len(阈值)+1，末桶 = +Inf）。
	HitLatencyBuckets  []int64
	HitLatencySumNanos int64
	HitLatencyCount    int64

	EvictedEntries int64
	EvictedBytes   int64

	VerifyChecked  int64
	VerifyMismatch int64

	// TeeFail 是写穿容错 tee 的本地落盘失败次数（只放弃本地副本，远端照常成功）。
	TeeFail int64
	// Degraded 是「本可缓存却因池不可用/无空间而 fail-open 直连」的次数。
	Degraded int64
	// PanicRecovered 是缓存层 panic 被 recover 并 fail-open 继续服务的次数（代码缺陷信号）。
	PanicRecovered int64
	// EmptyDirsPruned 是**删除后自动清理的空目录累计数**（`prune.go`，含重建期回收）。
	// 用途：确认「删了缓存 ⇒ 目录跟着清」这个自动行为真的在发生（运维删完跑 doctor 即可对照）。
	EmptyDirsPruned int64

	// 淘汰轮次与耗时（纳秒）：EvictRounds 是执行的轮次数，EvictEntries 是累计摘除条目数，
	// EvictNanos/EvictMaxNanos 是累计与单轮峰值耗时。
	EvictRounds   int64
	EvictEntries  int64
	EvictNanos    int64
	EvictMaxNanos int64
	// 核对轮次与耗时（纳秒）。
	VerifyRounds   int64
	VerifyNanos    int64
	VerifyMaxNanos int64
	// 状态库快照/落盘观测（主快照与 access 侧文件分开计数）。
	Flushes          uint64
	AccessFlushes    uint64
	FlushNanos       int64
	FlushMaxNanos    int64
	SnapshotCalls    uint64
	SnapshotNanos    int64
	SnapshotMaxNanos int64
}

// snapshot 取当前累计值。
func (s *cacheStats) snapshot() StatsSnapshot {
	buckets, sum, count := s.hitLatency.snapshot()
	return StatsSnapshot{
		Hits:               s.hits.Load(),
		Misses:             s.misses.Load(),
		HitLatencyBuckets:  buckets,
		HitLatencySumNanos: sum,
		HitLatencyCount:    count,
		EvictedEntries:     s.evictedEntries.Load(),
		EvictedBytes:       s.evictedBytes.Load(),
		VerifyChecked:      s.verifyChecked.Load(),
		VerifyMismatch:     s.verifyMismatch.Load(),
		TeeFail:            s.teeFail.Load(),
		Degraded:           s.degraded.Load(),
		PanicRecovered:     s.panicRecovered.Load(),
		EmptyDirsPruned:    s.emptyDirsPruned.Load(),
		EvictRounds:        s.evictRounds.Load(),
		EvictEntries:       s.evictRoundEnts.Load(),
		EvictNanos:         s.evictNanos.Load(),
		EvictMaxNanos:      s.evictMaxNanos.Load(),
		VerifyRounds:       s.verifyRounds.Load(),
		VerifyNanos:        s.verifyNanos.Load(),
		VerifyMaxNanos:     s.verifyMaxNanos.Load(),
	}
}

// Stats 返回本池累计指标的当前快照（nil 接收者安全：返回全零）。
//
// 状态库的落盘/快照观测（Flushes/AccessFlushes/FlushNanos/...）从 Store 合并进来：
// 它们是「纯读是否仍在重写整库」「锁内快照是否仍被热路径调用」的直接证据。
func (p *Pool) Stats() StatsSnapshot {
	if p == nil {
		return StatsSnapshot{}
	}
	snap := p.stats.snapshot()
	if p.store != nil {
		m := p.store.Metrics()
		snap.Flushes = m.Flushes
		snap.AccessFlushes = m.AccessFlushes
		snap.FlushNanos = m.FlushNanos
		snap.FlushMaxNanos = m.FlushMaxNanos
		snap.SnapshotCalls = m.SnapshotCalls
		snap.SnapshotNanos = m.SnapshotNanos
		snap.SnapshotMaxNanos = m.SnapshotMaxNanos
	}
	return snap
}

// AwaitingUploadReason 是 `awaiting_upload` 条目「为何尚未收敛为 clean」的**本地可判定**分类。
//
// 它不能回答「远端后端是否提供 checksum 能力」（需远端调用），但能把本地证据可区分的
// 几类阻塞原因暴露给运维——补传日志里的原因往往只出现一次，积压时要靠这里回答
// 「这些条目为什么一直占着容量」（任务 14 审查 Ruling：运维出口必须暴露条数与原因）。
//
// 处置通道统一是 `POST /api/cache/purge` 的 `force=true`：带外确认远端已有正确内容后
// 丢弃本地副本（`awaiting_upload` 的唯一删除途径）。
type AwaitingUploadReason string

const (
	// AwaitingUploadReasonPendingUpload 表示没有任何阻塞证据：下次补传会尝试上传。
	AwaitingUploadReasonPendingUpload AwaitingUploadReason = "pending_upload"
	// AwaitingUploadReasonRemoteExisted 表示写穿收口时远端已存在该对象——补传在远端缺失时
	// 不会回写（避免复活已被带外删除的数据）；远端仍存在时需内容 hash 一致才能收敛，
	// 而后端普遍不提供 checksum 能力，故这类条目可能长期驻留。
	AwaitingUploadReasonRemoteExisted AwaitingUploadReason = "remote_existed"
	// AwaitingUploadReasonRebuilt 表示条目来自启动重建（来源不可信），同样受幽灵保护约束。
	AwaitingUploadReasonRebuilt AwaitingUploadReason = "rebuilt"
	// AwaitingUploadReasonMissingHash 表示本地内容 hash 尚未记录（旧快照条目）：
	// 下次补传会补算，但在此之前无法做内容一致性判定。
	AwaitingUploadReasonMissingHash AwaitingUploadReason = "missing_local_hash"
)

// BlockingReason 返回该条目作为 `awaiting_upload` 时尚未收敛的原因（按优先级取首个阻塞项）。
//
// 优先级：remote_existed > rebuilt > missing_local_hash > pending_upload。前两者是
// 补传的幽灵保护条件（远端缺失时**不会**回写），后两者只是「尚未完成」。
//
// 命名刻意避开类型 `AwaitingUploadReason`（方法同名类型会让 `e.AwaitingUploadReason()` 与包级
// `cache.AwaitingUploadReason` 在不同作用域下语义混淆）。
func (e Entry) BlockingReason() AwaitingUploadReason {
	switch {
	case e.RemoteExisted:
		return AwaitingUploadReasonRemoteExisted
	case e.Rebuilt:
		return AwaitingUploadReasonRebuilt
	case e.LocalHash == "":
		return AwaitingUploadReasonMissingHash
	default:
		return AwaitingUploadReasonPendingUpload
	}
}

// ---- CachedFS 侧计数（写入发生地点，避免在公共入口重复计数）----

// recordHit 记一次本地命中并观测打开耗时。
func (c *CachedFS) recordHit(d time.Duration) {
	if c == nil || c.pool == nil {
		return
	}
	c.pool.stats.hits.Add(1)
	c.pool.stats.hitLatency.observe(d)
}

// recordMiss 记一次缓存未命中（回源）。
func (c *CachedFS) recordMiss() {
	if c == nil || c.pool == nil {
		return
	}
	c.pool.stats.misses.Add(1)
}

// recordDegraded 记一次「本可缓存却 fail-open 直连」（池不可用/无空间/单条目超限）。
func (c *CachedFS) recordDegraded() {
	if c == nil || c.pool == nil {
		return
	}
	c.pool.stats.degraded.Add(1)
}

// recordPanicRecovered 记一次缓存层 panic 被 recover（独立于 degraded，见 cacheStats）。
func (c *CachedFS) recordPanicRecovered() {
	if c == nil || c.pool == nil {
		return
	}
	c.pool.stats.panicRecovered.Add(1)
}

// recordTeeFail 记一次写穿本地落盘失败（远端不受影响）。
func (c *CachedFS) recordTeeFail() {
	if c == nil || c.pool == nil {
		return
	}
	c.pool.stats.teeFail.Add(1)
}

// ---- 池状态快照（运维 API 用，只读且不加写锁）----

// StorageUsage 是一块缓存盘的用量快照。
type StorageUsage struct {
	Index int
	// Root 是盘的本地根目录（启动时不可打开的盘为空串）。
	Root string
	// Used 是本池对它记账的字节数（含在途预留）。
	Used int64
	// MaxBytes 是配置的盘上限（0 = 动态盘，按物理可用量选盘）。
	MaxBytes int64
	// Available 是最近一次探测到的物理可用字节；AvailableKnown=false 时无意义。
	Available      int64
	AvailableKnown bool
	// Unavailable 表示该盘启动时根目录不可打开（整盘禁用，其记录原样保留）。
	Unavailable bool
}

// StorageUsage 返回各盘用量快照（按配置声明顺序，含被禁用盘）。
//
// 只读：先复制记账（p.mu），再取选盘器快照（Selector.mu）——与
// 「mu → Selector.mu」的既有锁序一致，不构成反向加锁。
func (p *Pool) StorageUsage() []StorageUsage {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	used := make(map[int]int64, len(p.accounted))
	for idx, v := range p.accounted {
		used[idx] = nonNegative(v)
	}
	roots := make(map[int]string, len(p.roots))
	for idx, r := range p.roots {
		roots[idx] = r.path
	}
	p.mu.Unlock()

	storages := p.sel.Snapshot()
	out := make([]StorageUsage, 0, len(storages))
	for _, st := range storages {
		out = append(out, StorageUsage{
			Index:          st.Index,
			Root:           roots[st.Index],
			Used:           used[st.Index],
			MaxBytes:       st.MaxBytes,
			Available:      st.Available,
			AvailableKnown: st.AvailableKnown,
			Unavailable:    st.Unavailable,
		})
	}
	return out
}

// VolumeStats 是某卷在池内的条目统计（按状态分桶）。
type VolumeStats struct {
	Volume string
	// Entries 是该卷全部条目数（完整条目 + 窗口部分条目）。
	Entries int
	// Bytes 是该卷全部条目占用的本地字节数。
	Bytes int64
	// 按状态分桶（三者之和 = Entries；字节同理合计 = Bytes）。
	Clean               int
	CleanBytes          int64
	AwaitingUpload      int
	AwaitingUploadBytes int64
	Unverified          int
	UnverifiedBytes     int64
	// AwaitingUploadByReason 是 awaiting_upload 按**可判定原因**分桶（见 AwaitingUploadReason）：
	// 回答「这些条目为什么一直占着容量」（任务 14 审查 Ruling 的运维出口）。
	AwaitingUploadByReason map[AwaitingUploadReason]int
}

// VolumeStats 返回池内各卷的条目统计（按卷名排序；无条目返回空切片）。
//
// 口径（供 `/metrics` 与运维 API 共用）：**条目数/字节/分桶都来自状态库的入口快照**
// （完整条目 + 区间窗口部分条目），与池记账（`StorageUsage` 的在途预留）不是同一口径。
// 百万级池上该调用是 O(条目数)：结果按状态库 generation 缓存，条目集未变时直接复用
// （`/metrics` 默认 15s 抓取不会重复建 map）；写路径的 Put/Delete 递增 generation ⇒
// 下一次读自动重建。
func (p *Pool) VolumeStats() []VolumeStats {
	if p == nil {
		return nil
	}
	p.stats.renderMu.Lock()
	defer p.stats.renderMu.Unlock()
	gen := p.store.Generation()
	if p.stats.volumeCache != nil && p.stats.volumeGen == gen {
		return cloneVolumeStats(p.stats.volumeCache)
	}
	entries := p.store.Snapshot()
	byVolume := make(map[string]*VolumeStats)
	for _, e := range entries {
		vs := byVolume[e.Volume]
		if vs == nil {
			vs = &VolumeStats{Volume: e.Volume, AwaitingUploadByReason: map[AwaitingUploadReason]int{}}
			byVolume[e.Volume] = vs
		}
		size := nonNegative(e.Size)
		vs.Entries++
		vs.Bytes += size
		switch e.State {
		case StateClean:
			vs.Clean++
			vs.CleanBytes += size
		case StateAwaitingUpload:
			vs.AwaitingUpload++
			vs.AwaitingUploadBytes += size
			vs.AwaitingUploadByReason[e.BlockingReason()]++
		case StateUnverified:
			vs.Unverified++
			vs.UnverifiedBytes += size
		}
	}
	out := make([]VolumeStats, 0, len(byVolume))
	for _, vs := range byVolume {
		out = append(out, *vs)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Volume < out[j].Volume })
	p.stats.volumeCache = out
	p.stats.volumeGen = gen
	return cloneVolumeStats(out)
}

// cloneVolumeStats 深拷贝卷统计（含 AwaitingUploadByReason map），避免调用方改动缓存。
func cloneVolumeStats(in []VolumeStats) []VolumeStats {
	if in == nil {
		return nil
	}
	out := make([]VolumeStats, len(in))
	for i := range in {
		out[i] = in[i]
		if in[i].AwaitingUploadByReason != nil {
			reasons := make(map[AwaitingUploadReason]int, len(in[i].AwaitingUploadByReason))
			maps.Copy(reasons, in[i].AwaitingUploadByReason)
			out[i].AwaitingUploadByReason = reasons
		}
	}
	return out
}

// VolumeStatsOf 返回指定卷的条目统计（不存在 ⇒ 零值 + false）。
func (p *Pool) VolumeStatsOf(volume string) (VolumeStats, bool) {
	for _, vs := range p.VolumeStats() {
		if vs.Volume == volume {
			return vs, true
		}
	}
	return VolumeStats{}, false
}

// observeEvict 记录一轮淘汰的轮次与耗时（res 为空也记账：轮次本身是观测对象）。
func (p *Pool) observeEvict(res EvictionResult, d time.Duration) {
	p.stats.evictRounds.Add(1)
	p.stats.evictRoundEnts.Add(int64(res.Entries))
	p.stats.evictNanos.Add(d.Nanoseconds())
	atomicMax(&p.stats.evictMaxNanos, d.Nanoseconds())
}

// observeVerify 记录一轮核对的轮次与耗时。
func (p *Pool) observeVerify(d time.Duration) {
	p.stats.verifyRounds.Add(1)
	p.stats.verifyNanos.Add(d.Nanoseconds())
	atomicMax(&p.stats.verifyMaxNanos, d.Nanoseconds())
}
