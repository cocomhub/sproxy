// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cache_api.go 是「远程卷本地缓存池」的**运维面 HTTP API**（设计 §15）：
//
//	GET  /api/cache/pools          池状态：各盘已用/容量、条目数、awaiting_upload 积压
//	GET  /api/cache/volumes/{name} 单卷状态：按状态分桶的条目/字节 + awaiting_upload 原因分解
//	POST /api/cache/purge          按卷（可选路径前缀）清空缓存，默认拒绝丢弃待补传数据
//
// 三条路由在 `routes_files.go` 的路由表里声明（R38 唯一事实源；分类 reader/user 由装配层
// 决定包装器），响应统一经 `sendJSONResponse` → `internal/httpjson`（R54）。
//
// **`awaiting_upload` 的处置语义**（任务 14 审查 Ruling）：`awaiting_upload` 是「已落本地、尚未上传远端」
// 的唯一副本，默认清空（`force=false`）在存在时返回 **409 + 待补传条数**；只有
// `force=true` 才连同它一起丢弃。这条出口之所以必须存在：写穿收口时 `RemoteExisted` 保守
// 记 true、且多数远端后端不提供 checksum 能力 ⇒ 部分 `awaiting_upload` 永不收敛也不可淘汰，
// 运维需要一个「确认远端已有正确内容后显式放弃本地副本」的通道。
package volumecache

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/storage"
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
func (s *Service) PoolHandles() []cachePoolHandle {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	out := make([]cachePoolHandle, 0, len(s.pools))
	for name, pool := range s.pools {
		out = append(out, cachePoolHandle{name: name, pool: pool})
	}
	s.mu.Unlock()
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
	Name           string `json:"name"`
	Used           int64  `json:"used"`
	Capacity       int64  `json:"capacity"`
	Entries        int    `json:"entries"`
	AwaitingUpload int    `json:"awaiting_upload"`
	// Hits/Misses 是该池累计命中/未命中（与 /metrics 的 sproxy_remote_cache_* 同源）。
	// 暴露给 UI 直接渲染命中率（此前 HTTP 面未提供，UI 只能显示"—"，2026-12-01）。
	Hits   int64 `json:"hits"`
	Misses int64 `json:"misses"`
	// UIOwned 报告该池是否由 Web UI 创建（只有它允许经 DELETE /api/cache/pools/{name} 删除；
	// YAML 声明的池必须改配置文件）。
	UIOwned  bool               `json:"ui_owned"`
	Storages []cacheStorageView `json:"storages"`
	// Volumes 是引用该池的卷名（声明集合 ∪ 已装饰卷，与删除守卫 `poolUsers` 同源）。
	//
	// 为什么必须回显：删池会因「仍被卷引用」409，但**删除之前**看不到「谁在用」⇒ 运维只能
	// 试错或从 409 文案反推。列出来之后「能不能删 / 删了影响谁」一眼可见。
	Volumes []string `json:"volumes"`
	// Config 是该池的**声明配置回显**（UI 用它回答「这个池的规则是什么、重启后还在不在」）。
	Config cachePoolConfigView `json:"config"`
	// Ops 是状态库/淘汰/核对的性能观测（Flush 次数与耗时、Snapshot 调用与耗时、
	// 淘汰每轮耗时与条数、核对单轮时长），便于定位「命中读抖动 / 纯读重写整库」回归。
	Ops cachePoolOpsView `json:"ops"`
}

// cachePoolConfigView 是池的声明配置投影（只读回显，不由 UI 修改）。
//
// `Persisted` 是最关键的一个字段：`ui` = 由 Web UI 创建、写在
// `<storage_root>/meta/cache-pools.ui.yaml`，**重启后自动恢复**；`yaml` = 配置文件声明，
// 只能改配置文件（API 删除返回 403）。没有它，运维无法判断「重启会不会丢」。
type cachePoolConfigView struct {
	DefaultAction string   `json:"default_action"`
	Watermark     float64  `json:"watermark"`
	ReserveMin    int64    `json:"reserve_min"`
	MaxEntryBytes int64    `json:"max_entry_bytes"`
	MaxBytes      int64    `json:"max_bytes"`
	TTLVerifySec  int64    `json:"ttl_verify_seconds"`
	VerifyBudget  int      `json:"verify_budget"`
	PolicyRules   int      `json:"policy_rules"`
	PolicyMatch   []string `json:"policy_match,omitempty"`
	Persisted     string   `json:"persisted"`
}

// cachePoolOpsView 是池的性能观测投影（与 /metrics 的 sproxy_remote_cache_* 同源）。
type cachePoolOpsView struct {
	Flushes          uint64 `json:"flushes"`
	AccessFlushes    uint64 `json:"access_flushes"`
	FlushNanosTotal  int64  `json:"flush_nanos_total"`
	FlushNanosMax    int64  `json:"flush_nanos_max"`
	SnapshotCalls    uint64 `json:"snapshot_calls"`
	SnapshotNanosMax int64  `json:"snapshot_nanos_max"`
	EvictRounds      int64  `json:"evict_rounds"`
	EvictEntries     int64  `json:"evict_entries"`
	EvictNanosMax    int64  `json:"evict_nanos_max"`
	VerifyRounds     int64  `json:"verify_rounds"`
	// EmptyDirsPruned 是**删除后自动清理的空目录累计数**（证明「删除即检查」真的在发生）。
	EmptyDirsPruned int64 `json:"empty_dirs_pruned"`
	VerifyNanosMax  int64 `json:"verify_nanos_max"`
}

type cachePoolsResponse struct {
	Pools []cachePoolView `json:"pools"`
	// CanManage 报告当前请求者是否**能管理缓存池**（admin）：只有 admin 允许
	// `POST|DELETE /api/cache/pools` 与条目删除。
	//
	// 为什么由服务端给出（2026-12-04）：前端没有「当前角色」的来源，此前管理按钮对所有登录
	// 用户可见 ⇒ 非 admin 完整填完表单后才被 403。能力位随列表一起下发，UI 直接据此隐藏入口。
	CanManage bool `json:"can_manage"`
	// Disabled 是「配置了但装配失败被禁用」的池（含原因）。这些池**不在 pools[] 里**
	// （没有运行时实例），但必须可见：否则运维改了 cache_pools 只看到「池不存在」。
	Disabled []cacheDisabledPoolView `json:"disabled"`
}

// cacheDisabledPoolView 是被禁用池的投影（池名 + 原因）。
type cacheDisabledPoolView struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type cacheStateView struct {
	Entries int   `json:"entries"`
	Bytes   int64 `json:"bytes"`
}

type cacheAwaitingUploadView struct {
	Count   int            `json:"count"`
	Bytes   int64          `json:"bytes"`
	Reasons map[string]int `json:"reasons"`
}

type cacheVolumeView struct {
	Volume         string                    `json:"volume"`
	Pool           string                    `json:"pool"`
	Entries        int                       `json:"entries"`
	Bytes          int64                     `json:"bytes"`
	States         map[string]cacheStateView `json:"states"`
	AwaitingUpload cacheAwaitingUploadView   `json:"awaiting_upload"`
}

// cachePurgeRequest 是清空请求体。Path 为空表示整卷；Force 才允许丢弃 awaiting_upload。
type cachePurgeRequest struct {
	Volume string `json:"volume"`
	Path   string `json:"path"`
	Force  bool   `json:"force"`
}

type cachePurgeResponse = cache.CachePurgeResponse

// cachePurgeResidualWarning 是「已摘除但物理残留」的固定告警类别（不携带原始错误文本：
// 错误链可能含绝对路径/后端细节）。
const cachePurgeResidualWarning = "entries_detached_residual_files"

// cachePoolsHandler 处理 GET /api/cache/pools（只读运维面）。
//
// 盘根绝对路径属于服务端拓扑信息：只对 admin 回显（`storages[].root`），其他角色
// 一律脱敏为空串（字段仍存在，形状稳定）。路由分类是 reader，不做角色门 → 脱敏在 handler 内。
func (s *Service) CachePoolsHandler(w http.ResponseWriter, r *http.Request) {
	showRoots := s.requestRole(r) == string(accesskey.RoleAdmin)
	resp := cachePoolsResponse{
		Pools: []cachePoolView{}, CanManage: showRoots,
		Disabled: s.DisabledPoolList(),
	}
	for _, hp := range s.PoolHandles() {
		resp.Pools = append(resp.Pools, s.cachePoolView(hp, showRoots))
	}
	sendJSONResponse(w, resp, http.StatusOK)
}

// cachePoolUsage 是单个池的用量聚合（一次快照，供 HTTP 响应与 `/metrics` 共用）。
type cachePoolUsage struct {
	storages  []cache.StorageUsage
	volumes   []cache.VolumeStats
	used      int64
	capacity  int64
	entries   int
	localOnly int
}

// aggregatePoolUsage 取**一次**盘/卷快照并聚合（避免多份手写累加 + 重复调 StorageUsage）。
func aggregatePoolUsage(pool *cache.Pool) cachePoolUsage {
	u := cachePoolUsage{storages: pool.StorageUsage(), volumes: pool.VolumeStats()}
	for _, st := range u.storages {
		u.used += st.Used
		if st.MaxBytes > 0 {
			u.capacity += st.MaxBytes
		}
	}
	for _, vs := range u.volumes {
		u.entries += vs.Entries
		u.localOnly += vs.AwaitingUpload
	}
	return u
}

// cachePoolView 把聚合结果投影为 JSON 视图。
func (s *Service) cachePoolView(hp cachePoolHandle, showRoots bool) cachePoolView {
	u := aggregatePoolUsage(hp.pool)
	st := hp.pool.Stats()
	v := cachePoolView{
		Name: hp.name, Used: u.used, Capacity: u.capacity,
		Entries: u.entries, AwaitingUpload: u.localOnly,
		Hits: st.Hits, Misses: st.Misses, UIOwned: s != nil && s.Cfg().UICachePool(hp.name),
		Volumes:  s.cachePoolVolumes(hp.name),
		Config:   s.CachePoolConfigView(hp.name),
		Storages: make([]cacheStorageView, 0, len(u.storages)),
		Ops: cachePoolOpsView{
			Flushes:          st.Flushes,
			AccessFlushes:    st.AccessFlushes,
			FlushNanosTotal:  st.FlushNanos,
			FlushNanosMax:    st.FlushMaxNanos,
			SnapshotCalls:    st.SnapshotCalls,
			SnapshotNanosMax: st.SnapshotMaxNanos,
			EvictRounds:      st.EvictRounds,
			EvictEntries:     st.EvictEntries,
			EvictNanosMax:    st.EvictMaxNanos,
			VerifyRounds:     st.VerifyRounds,
			EmptyDirsPruned:  st.EmptyDirsPruned,
			VerifyNanosMax:   st.VerifyMaxNanos,
		},
	}
	for _, st := range u.storages {
		root := st.Root
		if !showRoots {
			root = ""
		}
		v.Storages = append(v.Storages, cacheStorageView{
			Index:          st.Index,
			Root:           root,
			Used:           st.Used,
			MaxBytes:       st.MaxBytes,
			Available:      st.Available,
			AvailableKnown: st.AvailableKnown,
			Unavailable:    st.Unavailable,
		})
	}
	return v
}

// cacheVolumeHandler 处理 GET /api/cache/volumes/{name}（只读运维面）。
//
// 只对**实际被缓存装饰**的卷返回 200：未声明 extra.cache、池未就绪或被禁用的卷在此 404，
// 避免运维误以为该卷正在缓存。
func (s *Service) CacheVolumeHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	owner := storage.NormalizeOwner(s.requestOwner(r))
	key := s.resolveKeyFor(owner, name)
	poolName, pool := s.cachePoolForVolume(key)
	if pool == nil {
		// 未启用/池不可用：404 且不伪造空统计（形状与 purge 的错误统一为 success=false + message）。
		sendJSONResponse(w, cachePurgeResponse{Success: false, Message: "该卷未启用缓存"}, http.StatusNotFound)
		return
	}
	// 卷 ACL：路由 ClassReader 只保证已认证，不代表可看他人私有卷的缓存统计/原因分解
	// （与 purge 的授权门同口径；池已启用才判定，未知/未启用池仍 404 不泄存在性）。
	if s.requestRole(r) != string(accesskey.RoleAdmin) && !s.volumeAllowed(owner, name) {
		sendJSONResponse(w, cachePurgeResponse{Success: false, Message: "无权查看该卷的缓存"}, http.StatusForbidden)
		return
	}
	sendJSONResponse(w, s.composeCacheVolumeView(name, key, poolName, pool), http.StatusOK)
}

// cachePoolForVolume 解析卷当前生效的缓存池（未启用/池不可用 ⇒ nil）。
func (s *Service) cachePoolForVolume(name string) (string, *cache.Pool) {
	if s == nil || name == "" {
		return "", nil
	}
	ex, ok := s.CacheBaseline(name)
	if !ok {
		return "", nil
	}
	pool := s.PoolByName(ex.Pool)
	if pool == nil {
		return "", nil
	}
	return ex.Pool, pool
}

// composeCacheVolumeView 把池内某卷的条目统计投影为响应。
func (s *Service) composeCacheVolumeView(name, key, poolName string, pool *cache.Pool) cacheVolumeView {
	vs, _ := pool.VolumeStatsOf(s.cacheSegment(key))
	v := cacheVolumeView{
		Volume:  name,
		Pool:    poolName,
		Entries: vs.Entries,
		Bytes:   vs.Bytes,
		States: map[string]cacheStateView{
			string(cache.StateClean):          {Entries: vs.Clean, Bytes: vs.CleanBytes},
			string(cache.StateAwaitingUpload): {Entries: vs.AwaitingUpload, Bytes: vs.AwaitingUploadBytes},
			string(cache.StateUnverified):     {Entries: vs.Unverified, Bytes: vs.UnverifiedBytes},
		},
		AwaitingUpload: cacheAwaitingUploadView{
			Count:   vs.AwaitingUpload,
			Bytes:   vs.AwaitingUploadBytes,
			Reasons: make(map[string]int, len(vs.AwaitingUploadByReason)),
		},
	}
	for reason, n := range vs.AwaitingUploadByReason {
		v.AwaitingUpload.Reasons[string(reason)] = n
	}
	return v
}

// cachePurgeHandler 处理 POST /api/cache/purge（变更型：登记业务审计 R35-b）。
func (s *Service) CachePurgeHandler(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeCachePurgeRequest(w, r)
	if !ok {
		return
	}
	req.Volume = strings.TrimSpace(req.Volume)
	if req.Volume == "" {
		s.auditCachePurgeDenied(r, "", "missing volume")
		sendJSONResponse(w, cachePurgeResponse{Success: false, Message: "必须指定 volume"}, http.StatusBadRequest)
		return
	}
	owner := storage.NormalizeOwner(s.requestOwner(r))
	key := s.resolveKeyFor(owner, req.Volume)
	poolName, pool := s.cachePoolForVolume(key)
	if pool == nil {
		s.auditCachePurgeDenied(r, req.Volume, "cache not enabled for volume")
		sendJSONResponse(w, cachePurgeResponse{Success: false, Message: "该卷未启用缓存"}, http.StatusNotFound)
		return
	}
	// **授权**（安全 C1）：`awaiting_upload` 是尚未上传远端的唯一副本，`force=true` 删除即永久丢数据。
	// 路由分类 `ClassUser` 只保证「已认证且非 reader」，不足以保证「这是调用者自己的卷」——
	// 必须再按 **卷 ACL 归属**（`volumeAllowedFor`）或 admin 放行。池未装配/卷未启用缓存时
	// 已在上面返回 404（不进入授权判定）；池可用但调用者非归属者且非 admin ⇒ 403（同一文案，
	// 不区分「卷存在但无权」与其它拒绝原因）。**不**把路由分类改成 ClassAdmin：
	// `routeWrapper` 未注册 ClassAdmin/ClassNode 的包装策略（会 panic）。
	if s.requestRole(r) != string(accesskey.RoleAdmin) && !s.volumeAllowed(owner, req.Volume) {
		s.auditCachePurgeDenied(r, req.Volume, "forbidden: not owner or admin")
		sendJSONResponse(w, cachePurgeResponse{Success: false, Message: "无权清空该卷的缓存"}, http.StatusForbidden)
		return
	}
	prefix := strings.Trim(strings.TrimSpace(req.Path), "/")
	// **单个临界区**完成「统计 + awaiting_upload 守卫 + 摘除」：避免检查与失效之间的并发写穿
	// 提交新的 awaiting_upload（预检看不到却会被删）。removed/bytes/pending 来自同一快照。
	removed, bytes, pending, err := pool.PurgePrefix(s.cacheSegment(key), prefix, req.Force)
	warn := ""
	if err != nil {
		// **未执行**（请求被前置拒绝，状态未改变）：409/500 + 审计记 denied。
		if status, ok := cachePurgeRejectedStatus(err); ok {
			s.auditCachePurgeDenied(r, req.Volume, "error="+cachePurgeErrorCategory(err))
			if errors.Is(err, cache.ErrAwaitingUploadPending) {
				sendJSONResponse(w, cachePurgeResponse{
					Success: false,
					Pending: pending,
					Message: "存在尚未补传远端的 awaiting_upload 条目；确认远端内容正确后使用 force=true 丢弃",
				}, status)
				return
			}
			sendJSONResponse(w, cachePurgeResponse{Success: false, Message: "清空缓存失败"}, status)
			return
		}
		// **已执行、物理残留**（P3-4）：PurgePrefix 的条目摘除（状态库 + 记账）在锁内原子完成，
		// 其余错误只可能来自物理删除或状态快照落盘。此时逻辑清空已生效（条目不会再被命中/
		// 统计），请求目标已达成 ⇒ 200 + 固定类别 warning（残留由下次启动重建收敛），
		// 审计记 **success**（状态确实改变了，记 denied 会误导排障）。
		warn = cachePurgeResidualWarning
		s.logCachePurgeError(req.Volume, err)
	}
	s.recordAudit(r.Context(), Event{
		Action: auditActionCachePurge, ObjectType: "volume", Object: req.Volume,
		Volume: req.Volume, Result: auditResultSuccess,
		Detail: "pool=" + poolName + " forced=" + strconv.FormatBool(req.Force) +
			" removed=" + strconv.Itoa(removed) + " bytes=" + strconv.FormatInt(bytes, 10) +
			cachePurgeWarnDetail(warn),
	})
	sendJSONResponse(w, cachePurgeResponse{
		Success: true,
		Removed: removed,
		Bytes:   bytes,
		Pending: pending,
		Warning: warn,
	}, http.StatusOK)
}

// cachePurgeRejectedStatus 返回「请求未执行」的错误对应的状态码（ok=false = 已执行但有残留）。
//
// PurgePrefix 的**前置**拒绝面只有这三个哨兵（池已关闭 / 重建中 / awaiting_upload 守卫，都在摘除
// 之前返回）；其余错误均来自摘除之后的物理删除或状态快照落盘。
func cachePurgeRejectedStatus(err error) (int, bool) {
	if errors.Is(err, cache.ErrAwaitingUploadPending) || errors.Is(err, cache.ErrRebuilding) ||
		errors.Is(err, cache.ErrPoolClosed) {
		return http.StatusConflict, true
	}
	return 0, false
}

// cachePurgeWarnDetail 把部分失败类别并入审计 Detail（空 = 无残留）。
func cachePurgeWarnDetail(warn string) string {
	if warn == "" {
		return ""
	}
	return " warn=" + warn
}

// cachePurgeErrorCategory 把清空失败映射为**固定类别**（审计 Detail 不写原始错误文本：
// 错误链可能内嵌绝对路径/后端细节，审计面不应携带）。
func cachePurgeErrorCategory(err error) string {
	switch {
	case errors.Is(err, cache.ErrAwaitingUploadPending):
		return "awaiting_upload_pending"
	case errors.Is(err, cache.ErrRebuilding):
		return "rebuilding"
	case errors.Is(err, cache.ErrPoolClosed):
		return "pool_closed"
	default:
		return "purge_failed"
	}
}

// logCachePurgeError 把清空的完整错误写入服务日志（审计只留固定类别）。
func (s *Service) logCachePurgeError(volume string, err error) {
	log := s.log
	if log == nil {
		log = slog.Default()
	}
	log.Warn("缓存清空失败", "volume", volume, "error", err)
}

// decodeCachePurgeRequest 解析并限额读取请求体；失败时已写出 400。
func decodeCachePurgeRequest(w http.ResponseWriter, r *http.Request) (cachePurgeRequest, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxCachePurgeBodyBytes)
	var req cachePurgeRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // 未知字段不得静默忽略（拼写错误会悄悄改变清空范围）
	if err := dec.Decode(&req); err != nil {
		sendJSONResponse(w, cachePurgeResponse{Success: false, Message: msgInvalidRequestBody}, http.StatusBadRequest)
		return cachePurgeRequest{}, false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		sendJSONResponse(w, cachePurgeResponse{Success: false, Message: msgInvalidRequestBody}, http.StatusBadRequest)
		return cachePurgeRequest{}, false
	}
	// 读至 EOF 触发 SproxySig bodyValidator 哈希比对（Decode 不保证读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		sendJSONResponse(w, cachePurgeResponse{Success: false, Message: msgInvalidRequestBody}, http.StatusBadRequest)
		return cachePurgeRequest{}, false
	}
	return req, true
}

// auditCachePurgeDenied 记录一次清空被拒绝（主体/原因可追溯）。
func (s *Service) auditCachePurgeDenied(r *http.Request, volume, detail string) {
	s.recordAudit(r.Context(), Event{
		Action: auditActionCachePurge, ObjectType: "volume", Object: volume,
		Volume: volume, Result: auditResultDenied, Detail: detail,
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

// renderRemoteCacheMetrics 输出缓存池的累计计数、逐池用量与 awaiting_upload 积压。
func (s *Service) RenderRemoteCacheMetrics(b *strings.Builder) {
	handles := s.PoolHandles()
	if len(handles) == 0 {
		return
	}
	var hits, misses, evictedEntries, evictedBytes int64
	var verifyChecked, verifyMismatch, teeFail, degraded, panicRecovered int64
	var totalUsed, totalCapacity, entries, localOnly, latencyCount int64
	var latencyBuckets []int64
	var latencySum int64
	var poolUsed, poolCap, storageUsed, storageCap []metrics.LabeledSample
	var entrySamples, byteSamples, localOnlySamples []metrics.LabeledSample
	var flushSamples, accessFlushSamples, flushMaxSamples []metrics.LabeledSample
	var snapCallSamples, snapMaxSamples, evictRoundSamples, evictMaxSamples []metrics.LabeledSample
	var verifyRoundSamples, verifyMaxSamples []metrics.LabeledSample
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
		panicRecovered += st.PanicRecovered
		latencyCount += st.HitLatencyCount
		latencyBuckets, latencySum = mergeHitLatency(latencyBuckets, latencySum, st)

		usage := aggregatePoolUsage(hp.pool)
		for _, u := range usage.storages {
			if u.MaxBytes > 0 {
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
		totalUsed += usage.used
		totalCapacity += usage.capacity
		poolUsed = append(poolUsed, metrics.LabeledSample{
			Labels: fmt.Sprintf(`pool="%s"`, metrics.EscapeLabel(hp.name)), Value: usage.used,
		})
		poolCap = append(poolCap, metrics.LabeledSample{
			Labels: fmt.Sprintf(`pool="%s"`, metrics.EscapeLabel(hp.name)), Value: usage.capacity,
		})
		labels := fmt.Sprintf(`pool="%s"`, metrics.EscapeLabel(hp.name))
		flushSamples = append(flushSamples, metrics.LabeledSample{Labels: labels, Value: int64(st.Flushes)})
		accessFlushSamples = append(accessFlushSamples, metrics.LabeledSample{Labels: labels, Value: int64(st.AccessFlushes)})
		flushMaxSamples = append(flushMaxSamples, metrics.LabeledSample{Labels: labels, Value: st.FlushMaxNanos})
		snapCallSamples = append(snapCallSamples, metrics.LabeledSample{Labels: labels, Value: int64(st.SnapshotCalls)})
		snapMaxSamples = append(snapMaxSamples, metrics.LabeledSample{Labels: labels, Value: st.SnapshotMaxNanos})
		evictRoundSamples = append(evictRoundSamples, metrics.LabeledSample{Labels: labels, Value: st.EvictRounds})
		evictMaxSamples = append(evictMaxSamples, metrics.LabeledSample{Labels: labels, Value: st.EvictMaxNanos})
		verifyRoundSamples = append(verifyRoundSamples, metrics.LabeledSample{Labels: labels, Value: st.VerifyRounds})
		verifyMaxSamples = append(verifyMaxSamples, metrics.LabeledSample{Labels: labels, Value: st.VerifyMaxNanos})
		for _, vs := range usage.volumes {
			entries += int64(vs.Entries)
			localOnly += int64(vs.AwaitingUpload)
			appendVolumeStateSamples(&entrySamples, &byteSamples, hp.name, vs)
			for reason, n := range vs.AwaitingUploadByReason {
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
	metrics.WriteMetric(b, "sproxy_remote_cache_panic_recovered_total", "counter",
		"Cache-layer panics recovered and served fail-open (code defect signal, not capacity)", panicRecovered)
	metrics.WriteHistogram(b, "sproxy_remote_cache_hit_latency_seconds",
		"Latency of serving a cache hit (local open + read) across all pools",
		cache.HitLatencyNanosThresholds, latencyBuckets, latencySum, latencyCount)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_used_bytes",
		"Bytes accounted to the remote-volume local cache per pool", poolUsed)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_capacity_bytes",
		"Configured capacity per cache pool (sum of fixed-size storages)", poolCap)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_storage_used_bytes",
		"Cache bytes accounted per storage directory", storageUsed)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_storage_capacity_bytes",
		"Configured byte limit per fixed-size storage directory", storageCap)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_entries",
		"Cache entries recorded per volume and state", entrySamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_bytes",
		"Cache bytes recorded per volume and state", byteSamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_awaiting_upload_entries",
		"awaiting_upload entries per volume and identifiable blocking reason", localOnlySamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_flushes_total",
		"Main state-snapshot writes per pool (merged flush)", flushSamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_access_flushes_total",
		"accessAt side-file writes per pool (pure-read LRU updates; never rewrites the main snapshot)", accessFlushSamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_flush_max_nanos",
		"Max duration of a single state flush per pool (snapshot construction happens under a read lock)", flushMaxSamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_snapshot_calls_total",
		"Full-store Snapshot() calls per pool (diagnostics/aggregation only; flush and eviction candidate scans do not use it)", snapCallSamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_snapshot_max_nanos",
		"Max duration of a single full-store Snapshot() per pool", snapMaxSamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_evict_rounds_total",
		"Eviction rounds per pool", evictRoundSamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_evict_max_nanos",
		"Max duration of a single eviction round per pool", evictMaxSamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_verify_rounds_total",
		"Freshness verify rounds per pool", verifyRoundSamples)
	metrics.WriteGaugeSamples(b, "sproxy_remote_cache_verify_max_nanos",
		"Max duration of a single verify round per pool", verifyMaxSamples)
	metrics.WriteMetric(b, "sproxy_remote_cache_total_entries", "gauge",
		"Cache entries currently recorded across all pools", entries)
	metrics.WriteMetric(b, "sproxy_remote_cache_total_awaiting_upload", "gauge",
		"awaiting_upload entries awaiting upload across all pools (not evictable)", localOnly)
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
	appendState(string(cache.StateAwaitingUpload), vs.AwaitingUpload, vs.AwaitingUploadBytes)
	appendState(string(cache.StateUnverified), vs.Unverified, vs.UnverifiedBytes)
}

// cachePoolConfigView 回显池的声明配置（未找到声明 ⇒ 零值 + persisted="unknown"）。
//
// 只读：配置的权威来源始终是 YAML/覆盖文件，本投影仅供 UI 展示与运维判断「重启后是否还在」。
func (s *Service) CachePoolConfigView(name string) cachePoolConfigView {
	if s == nil || s.Cfg() == nil {
		return cachePoolConfigView{Persisted: "unknown"}
	}
	decl, ok := s.Cfg().CachePoolByName(name)
	if !ok {
		return cachePoolConfigView{Persisted: "unknown"}
	}
	persisted := "yaml"
	if s.Cfg().UICachePool(name) {
		persisted = "ui"
	}
	matches := make([]string, 0, len(decl.Policy))
	for _, rule := range decl.Policy {
		matches = append(matches, rule.Match)
	}
	return cachePoolConfigView{
		DefaultAction: decl.DefaultAction,
		Watermark:     decl.Watermark,
		ReserveMin:    int64(decl.ReserveMin),
		MaxEntryBytes: int64(decl.MaxEntryBytes),
		MaxBytes:      int64(decl.MaxBytes),
		TTLVerifySec:  int64(decl.TTLVerify / time.Second),
		VerifyBudget:  decl.VerifyBudget,
		PolicyRules:   len(decl.Policy),
		PolicyMatch:   matches,
		Persisted:     persisted,
	}
}

// cachePoolVolumes 返回引用该池的卷（排序稳定，与删除守卫同一实现 `poolUsers`）。
func (s *Service) cachePoolVolumes(name string) []string {
	if s == nil {
		return nil
	}
	users := s.PoolUsers(name)
	sort.Strings(users)
	if users == nil {
		return []string{}
	}
	return users
}
