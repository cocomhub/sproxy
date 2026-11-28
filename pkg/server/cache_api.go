// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache_api.go 是「远程卷本地缓存池」的**运维面 HTTP API**（设计 §15）：
//
//	GET  /api/cache/pools          池状态：各盘已用/容量、条目数、local_only 积压
//	GET  /api/cache/volumes/{name} 单卷状态：按状态分桶的条目/字节 + local_only 原因分解
//	POST /api/cache/purge          按卷（可选路径前缀）清空缓存，默认拒绝丢弃待补传数据
//
// 三条路由在 `routes_files.go` 的路由表里声明（R38 唯一事实源；分类 reader/user 由装配层
// 决定包装器），响应统一经 `sendJSONResponse` → `internal/httpjson`（R54）。
//
// **`local_only` 的处置语义**（任务 14 审查 Ruling）：`local_only` 是「已落本地、尚未上传远端」
// 的唯一副本，默认清空（`force=false`）在存在时返回 **409 + 待补传条数**；只有
// `force=true` 才连同它一起丢弃。这条出口之所以必须存在：写穿收口时 `RemoteExisted` 保守
// 记 true、且多数远端后端不提供 checksum 能力 ⇒ 部分 `local_only` 永不收敛也不可淘汰，
// 运维需要一个「确认远端已有正确内容后显式放弃本地副本」的通道。
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// auditActionCachePurge 是缓存清空端点的业务审计动作（R35-b 登记：action=cache_purge）。
const auditActionCachePurge = "cache_purge"

// maxCachePurgeBodyBytes 是清空请求体的上限（结构极小，1 KiB 足够）。
const maxCachePurgeBodyBytes = 1 << 10

// cachePoolHandle 是「池名 + 池实例」快照（避免 API 迭代时持有 wiring 的锁）。
type cachePoolHandle struct {
	name string
	pool *cache.Pool
}

// poolHandles 返回已装配且未关闭的池（按池名排序，结果确定）。
func (w *cacheWiring) poolHandles() []cachePoolHandle {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	out := make([]cachePoolHandle, 0, len(w.pools))
	for name, pool := range w.pools {
		out = append(out, cachePoolHandle{name: name, pool: pool})
	}
	w.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// ---- 响应类型（docs/api.md 的 JSON 示例与本结构体一一对应，R58 守字段真实性）----

type cacheStorageView struct {
	Index          int    `json:"index"`
	Root           string `json:"root"`
	Used           int64  `json:"used"`
	MaxBytes       int64  `json:"max_bytes"`
	Available      int64  `json:"available"`
	AvailableKnown bool   `json:"available_known"`
	Unavailable    bool   `json:"unavailable"`
}

type cachePoolView struct {
	Name      string             `json:"name"`
	Used      int64              `json:"used"`
	Capacity  int64              `json:"capacity"`
	Entries   int                `json:"entries"`
	LocalOnly int                `json:"local_only"`
	Storages  []cacheStorageView `json:"storages"`
}

type cachePoolsResponse struct {
	Pools []cachePoolView `json:"pools"`
}

type cacheStateView struct {
	Entries int   `json:"entries"`
	Bytes   int64 `json:"bytes"`
}

type cacheLocalOnlyView struct {
	Count   int            `json:"count"`
	Bytes   int64          `json:"bytes"`
	Reasons map[string]int `json:"reasons"`
}

type cacheVolumeView struct {
	Volume    string                    `json:"volume"`
	Pool      string                    `json:"pool"`
	Entries   int                       `json:"entries"`
	Bytes     int64                     `json:"bytes"`
	States    map[string]cacheStateView `json:"states"`
	LocalOnly cacheLocalOnlyView        `json:"local_only"`
}

// cachePurgeRequest 是清空请求体。Path 为空表示整卷；Force 才允许丢弃 local_only。
type cachePurgeRequest struct {
	Volume string `json:"volume"`
	Path   string `json:"path"`
	Force  bool   `json:"force"`
}

// cachePurgeResponse 是清空结果；409 时 Success=false 且 Pending>0。
type cachePurgeResponse struct {
	Success bool   `json:"success"`
	Removed int    `json:"removed"`
	Bytes   int64  `json:"bytes"`
	Pending int    `json:"pending"`
	Message string `json:"message,omitempty"`
}

// cachePoolsHandler 处理 GET /api/cache/pools（只读运维面）。
func (h *Handlers) cachePoolsHandler(w http.ResponseWriter, _ *http.Request) {
	resp := cachePoolsResponse{Pools: []cachePoolView{}}
	for _, hp := range h.cacheWiring.poolHandles() {
		resp.Pools = append(resp.Pools, h.cachePoolView(hp))
	}
	sendJSONResponse(w, resp, http.StatusOK)
}

// cachePoolView 汇总单个池的用量与条目数。
func (h *Handlers) cachePoolView(hp cachePoolHandle) cachePoolView {
	v := cachePoolView{Name: hp.name, Storages: []cacheStorageView{}}
	for _, st := range hp.pool.StorageUsage() {
		v.Used += st.Used
		if st.MaxBytes > 0 {
			v.Capacity += st.MaxBytes
		}
		v.Storages = append(v.Storages, cacheStorageView{
			Index:          st.Index,
			Root:           st.Root,
			Used:           st.Used,
			MaxBytes:       st.MaxBytes,
			Available:      st.Available,
			AvailableKnown: st.AvailableKnown,
			Unavailable:    st.Unavailable,
		})
	}
	for _, vs := range hp.pool.VolumeStats() {
		v.Entries += vs.Entries
		v.LocalOnly += vs.LocalOnly
	}
	return v
}

// cacheVolumeHandler 处理 GET /api/cache/volumes/{name}（只读运维面）。
//
// 只对**实际被缓存装饰**的卷返回 200：未声明 extra.cache、池未就绪或被禁用的卷在此 404，
// 避免运维误以为该卷正在缓存。
func (h *Handlers) cacheVolumeHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	poolName, pool := h.cachePoolForVolume(name)
	if pool == nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": "该卷未启用缓存"}, http.StatusNotFound)
		return
	}
	sendJSONResponse(w, composeCacheVolumeView(name, poolName, pool), http.StatusOK)
}

// cachePoolForVolume 解析卷当前生效的缓存池（未启用/池不可用 ⇒ nil）。
func (h *Handlers) cachePoolForVolume(name string) (string, *cache.Pool) {
	if h.cacheWiring == nil || name == "" {
		return "", nil
	}
	ex, ok := h.cacheWiring.cacheBaseline(name)
	if !ok {
		return "", nil
	}
	pool := h.cacheWiring.pool(ex.Pool)
	if pool == nil {
		return "", nil
	}
	return ex.Pool, pool
}

// composeCacheVolumeView 把池内某卷的条目统计投影为响应。
func composeCacheVolumeView(name, poolName string, pool *cache.Pool) cacheVolumeView {
	vs, _ := pool.VolumeStatsOf(name)
	v := cacheVolumeView{
		Volume:  name,
		Pool:    poolName,
		Entries: vs.Entries,
		Bytes:   vs.Bytes,
		States: map[string]cacheStateView{
			string(cache.StateClean):      {Entries: vs.Clean, Bytes: vs.CleanBytes},
			string(cache.StateLocalOnly):  {Entries: vs.LocalOnly, Bytes: vs.LocalOnlyBytes},
			string(cache.StateUnverified): {Entries: vs.Unverified, Bytes: vs.UnverifiedBytes},
		},
		LocalOnly: cacheLocalOnlyView{
			Count:   vs.LocalOnly,
			Bytes:   vs.LocalOnlyBytes,
			Reasons: make(map[string]int, len(vs.LocalOnlyByReason)),
		},
	}
	for reason, n := range vs.LocalOnlyByReason {
		v.LocalOnly.Reasons[string(reason)] = n
	}
	return v
}

// cachePurgeHandler 处理 POST /api/cache/purge（变更型：登记业务审计 R35-b）。
func (h *Handlers) cachePurgeHandler(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeCachePurgeRequest(w, r)
	if !ok {
		return
	}
	req.Volume = strings.TrimSpace(req.Volume)
	if req.Volume == "" {
		h.auditCachePurgeDenied(r, "", "missing volume")
		sendJSONResponse(w, cachePurgeResponse{Success: false, Message: "必须指定 volume"}, http.StatusBadRequest)
		return
	}
	poolName, pool := h.cachePoolForVolume(req.Volume)
	if pool == nil {
		h.auditCachePurgeDenied(r, req.Volume, "cache not enabled for volume")
		sendJSONResponse(w, cachePurgeResponse{Success: false, Message: "该卷未启用缓存"}, http.StatusNotFound)
		return
	}
	prefix := strings.Trim(strings.TrimSpace(req.Path), "/")
	targets := cachePurgeTargetEntries(pool, req.Volume, prefix)
	if targets.localOnly > 0 && !req.Force {
		h.auditCachePurgeDenied(r, req.Volume, "local_only pending="+strconv.Itoa(targets.localOnly))
		sendJSONResponse(w, cachePurgeResponse{
			Success: false,
			Pending: targets.localOnly,
			Message: "存在尚未补传远端的 local_only 条目；确认远端内容正确后使用 force=true 丢弃",
		}, http.StatusConflict)
		return
	}
	if err := pool.InvalidatePrefix(req.Volume, prefix); err != nil {
		h.auditCachePurgeDenied(r, req.Volume, err.Error())
		status := http.StatusInternalServerError
		if errors.Is(err, cache.ErrRebuilding) || errors.Is(err, cache.ErrPoolClosed) {
			status = http.StatusConflict
		}
		sendJSONResponse(w, cachePurgeResponse{Success: false, Message: "清空缓存失败"}, status)
		return
	}
	h.RecordAudit(r.Context(), AuditEvent{
		Action: auditActionCachePurge, ObjectType: "volume", Object: req.Volume,
		Volume: req.Volume, Result: AuditResultSuccess,
		Detail: "pool=" + poolName + " forced=" + strconv.FormatBool(req.Force) +
			" removed=" + strconv.Itoa(targets.entries) + " bytes=" + strconv.FormatInt(targets.bytes, 10),
	})
	sendJSONResponse(w, cachePurgeResponse{
		Success: true,
		Removed: targets.entries,
		Bytes:   targets.bytes,
		Pending: targets.localOnly,
	}, http.StatusOK)
}

// decodeCachePurgeRequest 解析并限额读取请求体；失败时已写出 400。
func decodeCachePurgeRequest(w http.ResponseWriter, r *http.Request) (cachePurgeRequest, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxCachePurgeBodyBytes)
	var req cachePurgeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		sendJSONResponse(w, cachePurgeResponse{Success: false, Message: msgInvalidRequestBody}, http.StatusBadRequest)
		return cachePurgeRequest{}, false
	}
	return req, true
}

// purgeTargets 是「将被清空」的条目**快照**统计（local_only 单列，供默认拒绝分支使用）。
//
// entries/bytes 取失效前快照：Pool.InvalidatePrefix 只返回 error（不暴露移除计数），
// 并发写入会让实际移除量与该快照略有差异——运维口径以池用量的回落为准（文档已说明）。
type purgeTargets struct {
	entries   int
	bytes     int64
	localOnly int
}

// cachePurgeTargetEntries 统计 volume+prefix 命中的条目：总条数/字节与 local_only 条数。
//
// 直接用 `Pool.Entries()` 快照做诊断（该 API 正是为此而生：只读、不拼物理路径）；
// 前缀匹配与 `Pool.InvalidatePrefix` 的路径段边界语义一致（`a` 与 `a/b` 是不同对象）。
func cachePurgeTargetEntries(pool *cache.Pool, volume, prefix string) purgeTargets {
	var t purgeTargets
	for _, e := range pool.Entries() {
		if e.Volume != volume || !cachePathHasPrefix(e.Path, prefix) {
			continue
		}
		size := max(e.Size, 0)
		t.entries++
		t.bytes += size
		if e.State == cache.StateLocalOnly {
			t.localOnly++
		}
	}
	return t
}

// cachePathHasPrefix 判定 path 是否命中路径段边界前缀（prefix 为空表示全部命中）。
//
// 与 `pkg/volume/cache` 内部谓词同语义：对象存储里 `a` 与 `a/b` 是两个不同对象，
// 字符串前缀匹配会把后者误当成前者。
func cachePathHasPrefix(path, prefix string) bool {
	if prefix == "" {
		return true
	}
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// auditCachePurgeDenied 记录一次清空被拒绝（主体/原因可追溯）。
func (h *Handlers) auditCachePurgeDenied(r *http.Request, volume, detail string) {
	h.RecordAudit(r.Context(), AuditEvent{
		Action: auditActionCachePurge, ObjectType: "volume", Object: volume,
		Volume: volume, Result: AuditResultDenied, Detail: detail,
	})
}

// ---- /metrics 渲染（`sproxy_remote_cache_*`）----
//
// 前缀与既有 `sproxy_volume_cache_*`（卷状态**内存**缓存：list 数据源）刻意区分：
// 两者都以 "cache" 为名但属不同子系统，同名/近名会让面板把语义混在一起。文档
// `docs/api.md` 同步说明这一区分。
//
// 未装配任何池 ⇒ 整段不输出（不伪造 0，与其它「未装配即不输出」的指标组一致）。
// 带标签序列一律先收集成样本再一次性渲染（`WriteLabeledCounter` /
// `WriteGaugeSamples` 各输出一次 HELP/TYPE，逐序列调用会产出重复头）。

// renderRemoteCacheMetrics 输出缓存池的累计计数、逐池用量与 local_only 积压。
func (h *Handlers) renderRemoteCacheMetrics(b *strings.Builder) {
	handles := h.cacheWiring.poolHandles()
	if len(handles) == 0 {
		return
	}
	var hits, misses, evictedEntries, evictedBytes int64
	var verifyChecked, verifyMismatch, teeFail, degraded int64
	var totalUsed, totalCapacity, entries, localOnly, latencyCount int64
	var latencyBuckets []int64
	var latencySum int64
	var poolUsed, storageUsed, storageCap []metrics.LabeledSample
	var entrySamples, byteSamples, localOnlySamples []metrics.LabeledSample
	for _, hp := range handles {
		st := hp.pool.Stats()
		hits += st.Hits
		misses += st.Misses
		evictedEntries += st.EvictedEntries
		evictedBytes += st.EvictedBytes
		verifyChecked += st.VerifyChecked
		verifyMismatch += st.VerifyMismatch
		teeFail += st.TeeFail
		degraded += st.Degraded
		latencyCount += st.HitLatencyCount
		latencyBuckets, latencySum = mergeHitLatency(latencyBuckets, latencySum, st)

		var used, capacity int64
		for _, u := range hp.pool.StorageUsage() {
			used += u.Used
			if u.MaxBytes > 0 {
				capacity += u.MaxBytes
				storageCap = append(storageCap, metrics.LabeledSample{
					Labels: fmt.Sprintf(`pool="%s",storage="%d"`, metrics.EscapeLabel(hp.name), u.Index),
					Value:  u.MaxBytes,
				})
			}
			storageUsed = append(storageUsed, metrics.LabeledSample{
				Labels: fmt.Sprintf(`pool="%s",storage="%d"`, metrics.EscapeLabel(hp.name), u.Index),
				Value:  u.Used,
			})
		}
		totalUsed += used
		totalCapacity += capacity
		poolUsed = append(poolUsed, metrics.LabeledSample{
			Labels: fmt.Sprintf(`pool="%s"`, metrics.EscapeLabel(hp.name)), Value: used,
		})
		for _, vs := range hp.pool.VolumeStats() {
			entries += int64(vs.Entries)
			localOnly += int64(vs.LocalOnly)
			appendVolumeStateSamples(&entrySamples, &byteSamples, hp.name, vs)
			for reason, n := range vs.LocalOnlyByReason {
				localOnlySamples = append(localOnlySamples, metrics.LabeledSample{
					Labels: fmt.Sprintf(`pool="%s",volume="%s",reason="%s"`,
						metrics.EscapeLabel(hp.name), metrics.EscapeLabel(vs.Volume), metrics.EscapeLabel(string(reason))),
					Value: int64(n),
				})
			}
		}
	}
	metrics.WriteMetric(b, "sproxy_remote_cache_hits_total", "counter",
		"Remote-volume local cache hits (read served from local store)", hits)
	metrics.WriteMetric(b, "sproxy_remote_cache_misses_total", "counter",
		"Remote-volume local cache misses (read fell back to the remote volume)", misses)
	metrics.WriteMetric(b, "sproxy_remote_cache_evicted_entries_total", "counter",
		"Cache entries evicted by the background LRU worker", evictedEntries)
	metrics.WriteMetric(b, "sproxy_remote_cache_evicted_bytes_total", "counter",
		"Cache bytes released by eviction", evictedBytes)
	metrics.WriteMetric(b, "sproxy_remote_cache_verify_checked_total", "counter",
		"Cache entries verified against the remote volume", verifyChecked)
	metrics.WriteMetric(b, "sproxy_remote_cache_verify_mismatch_total", "counter",
		"Verified cache entries found stale/missing remotely and removed", verifyMismatch)
	metrics.WriteMetric(b, "sproxy_remote_cache_tee_fail_total", "counter",
		"Write-through local copies dropped due to local store failures (remote write unaffected)", teeFail)
	metrics.WriteMetric(b, "sproxy_remote_cache_degraded_total", "counter",
		"Cacheable requests served straight from the remote because the cache was unavailable", degraded)
	metrics.WriteHistogram(b, "sproxy_remote_cache_hit_latency_seconds",
		"Latency of serving a cache hit (local open + read) across all pools",
		cache.HitLatencyNanosThresholds, latencyBuckets, latencySum, latencyCount)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_used_bytes",
		"Bytes accounted to the remote-volume local cache per pool", poolUsed)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_capacity_bytes",
		"Configured capacity per cache pool (sum of fixed-size storages)", poolCapacities(handles))
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_storage_used_bytes",
		"Cache bytes accounted per storage directory", storageUsed)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_storage_capacity_bytes",
		"Configured byte limit per fixed-size storage directory", storageCap)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_entries",
		"Cache entries recorded per volume and state", entrySamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_bytes",
		"Cache bytes recorded per volume and state", byteSamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_local_only_entries",
		"local_only entries per volume and identifiable blocking reason", localOnlySamples)
	metrics.WriteMetric(b, "sproxy_remote_cache_total_entries", "gauge",
		"Cache entries currently recorded across all pools", entries)
	metrics.WriteMetric(b, "sproxy_remote_cache_total_local_only", "gauge",
		"local_only entries awaiting upload across all pools (not evictable)", localOnly)
	metrics.WriteMetric(b, "sproxy_remote_cache_total_used_bytes", "gauge",
		"Bytes accounted to the remote-volume local cache across all pools", totalUsed)
	metrics.WriteMetric(b, "sproxy_remote_cache_total_capacity_bytes", "gauge",
		"Configured cache capacity across all fixed-size storages", totalCapacity)
}

// mergeHitLatency 把单池的命中延迟直方图累加进聚合桶（同一阈值的累计桶可直接相加）。
func mergeHitLatency(buckets []int64, sum int64, st cache.StatsSnapshot) ([]int64, int64) {
	if len(buckets) != len(st.HitLatencyBuckets) {
		buckets = make([]int64, len(st.HitLatencyBuckets))
	}
	for i, v := range st.HitLatencyBuckets {
		buckets[i] += v
	}
	return buckets, sum + st.HitLatencySumNanos
}

// poolCapacities 返回各池固定盘容量合计样本（动态盘无上限，不参与合计）。
func poolCapacities(handles []cachePoolHandle) []metrics.LabeledSample {
	out := make([]metrics.LabeledSample, 0, len(handles))
	for _, hp := range handles {
		var capacity int64
		for _, u := range hp.pool.StorageUsage() {
			if u.MaxBytes > 0 {
				capacity += u.MaxBytes
			}
		}
		out = append(out, metrics.LabeledSample{
			Labels: fmt.Sprintf(`pool="%s"`, metrics.EscapeLabel(hp.name)), Value: capacity,
		})
	}
	return out
}

// appendVolumeStateSamples 追加某卷三种状态的条目数与字节样本（只输出非零序列，
// 未出现的状态不伪造 0）。
func appendVolumeStateSamples(entries, bytes *[]metrics.LabeledSample, pool string, vs cache.VolumeStats) {
	appendState := func(state string, n int, b int64) {
		labels := fmt.Sprintf(`pool="%s",volume="%s",state="%s"`,
			metrics.EscapeLabel(pool), metrics.EscapeLabel(vs.Volume), state)
		if n > 0 {
			*entries = append(*entries, metrics.LabeledSample{Labels: labels, Value: int64(n)})
		}
		if b > 0 {
			*bytes = append(*bytes, metrics.LabeledSample{Labels: labels, Value: b})
		}
	}
	appendState(string(cache.StateClean), vs.Clean, vs.CleanBytes)
	appendState(string(cache.StateLocalOnly), vs.LocalOnly, vs.LocalOnlyBytes)
	appendState(string(cache.StateUnverified), vs.Unverified, vs.UnverifiedBytes)
}
