// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

// 缓存池运维面（Web UI）：
//
//	POST   /api/cache/pools                创建缓存池（持久化到 <storage_root>/meta/state/cache-pools.ui.yaml）
//	DELETE /api/cache/pools/{name}         删除 UI 创建的池（拒绝被引用/含 awaiting_upload 未 force）
//	GET    /api/cache/pools/{name}/entries 列出条目（volume/state/prefix 过滤 + 分页）
//	GET    /api/cache/pools/{name}/entry   查看单条目内容片段（hex + ASCII，任意 range）
//	DELETE /api/cache/pools/{name}/entry   删除单条目（awaiting_upload 需 force）
//
// 全部 **admin 专属**：条目路径暴露跨租户远端路径，内容片段暴露缓存字节（密文卷为密文），
// 创建/删除池是服务端全局拓扑变更。路由分类只能是 ClassUser（routeWrapper 未注册
// ClassAdmin），角色门在 handler 内显式判定。

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/units/sizex"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

const (
	auditActionCachePoolCreate  = "cache_pool_create"
	auditActionCachePoolDelete  = "cache_pool_delete"
	auditActionCacheEntryDelete = "cache_entry_delete"

	maxCachePoolBodyBytes = 64 << 10
	// maxCacheEntryReadBytes 是单次内容片段读取上限（hex+ASCII 双视图 ⇒ 响应 ~4 倍）。
	maxCacheEntryReadBytes = 64 << 10
	// defaultCacheEntryReadBytes 是未指定 length 时的默认片段长度。
	defaultCacheEntryReadBytes = 4 << 10
	// cacheEntriesPageLimit 是条目列举的分页上限。
	cacheEntriesPageLimit = 200
)

// cachePoolCreateRequest 是创建池的请求体（字段与 YAML 声明一一对应，便于运维对照）。
type cachePoolCreateRequest struct {
	Name          string                `json:"name"`
	Storages      []cacheStorageRequest `json:"storages"`
	DefaultAction string                `json:"default_action"`
	Policy        []cachePolicyRequest  `json:"policy"`
	Watermark     float64               `json:"watermark"`
	ReserveMin    sizex.ByteSize        `json:"reserve_min"`
	MaxEntryBytes sizex.ByteSize        `json:"max_entry_bytes"`
	TTLVerifySec  int64                 `json:"ttl_verify_seconds"`
	VerifyBudget  int                   `json:"verify_budget"`
	MaxBytes      sizex.ByteSize        `json:"max_bytes"`
}

type cacheStorageRequest struct {
	Path     string         `json:"path"`
	MaxBytes sizex.ByteSize `json:"max_bytes"`
}

type cachePolicyRequest struct {
	Match    string         `json:"match"`
	MinBytes sizex.ByteSize `json:"min_bytes"`
	MaxBytes sizex.ByteSize `json:"max_bytes"`
	Action   string         `json:"action"`
	Part     string         `json:"part"`
	Priority int            `json:"priority"`
	TTLSec   int64          `json:"ttl_seconds"`
}

type cachePoolCreateResponse = cache.CachePoolCreateResponse

type cacheEntryView = cache.CacheEntryView

type cacheEntriesResponse struct {
	Pool    string           `json:"pool"`
	Total   int              `json:"total"`
	Offset  int              `json:"offset"`
	Limit   int              `json:"limit"`
	Entries []cacheEntryView `json:"entries"`
}

// cacheEntryContentResponse 是内容片段（hex + ASCII 双视图）。
type cacheEntryContentResponse struct {
	Volume string `json:"volume"`
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Offset int64  `json:"offset"`
	Length int    `json:"length"`
	Hex    string `json:"hex"`
	ASCII  string `json:"ascii"`
	Note   string `json:"note,omitempty"`
}

// cacheEntryDeleteResponse 是单条删除结果。
type cacheEntryDeleteResponse struct {
	Success bool   `json:"success"`
	Volume  string `json:"volume"`
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	State   string `json:"state"`
}

// requireCacheAdmin 返回 false 时已写出 403（统一文案，不区分「未认证」与「非 admin」）。
func (s *Service) requireCacheAdmin(w http.ResponseWriter, r *http.Request, action string) bool {
	if s.requestRole(r) == string(accesskey.RoleAdmin) {
		return true
	}
	s.recordAudit(r.Context(), Event{
		Action: action, ObjectType: "cache_pool", Object: "",
		Result: auditResultDenied, Detail: "forbidden: not admin",
	})
	sendJSONResponse(w, map[string]any{"success": false, "message": "需要管理员权限"}, http.StatusForbidden)
	return false
}

// cachePoolsCreateHandler 处理 POST /api/cache/pools。
func (s *Service) CachePoolsCreateHandler(w http.ResponseWriter, r *http.Request) {
	if !s.requireCacheAdmin(w, r, auditActionCachePoolCreate) {
		return
	}
	req, ok := decodeCachePoolCreateRequest(w, r)
	if !ok {
		return
	}
	if s == nil {
		sendJSONResponse(w, cachePoolCreateResponse{Message: "缓存能力未装配"}, http.StatusServiceUnavailable)
		return
	}
	decl, err := req.toDecl()
	if err != nil {
		s.auditCachePoolDenied(r, req.Name, auditActionCachePoolCreate, err)
		sendJSONResponse(w, cachePoolCreateResponse{Message: err.Error()}, http.StatusBadRequest)
		return
	}
	cfg := s.Cfg()
	if _, exists := cfg.CachePoolByName(decl.Name); exists {
		s.auditCachePoolDenied(r, decl.Name, auditActionCachePoolCreate, ErrCachePoolExists)
		sendJSONResponse(w, cachePoolCreateResponse{Message: "同名缓存池已存在（含配置文件声明）"}, http.StatusConflict)
		return
	}
	// 只校验「新增池」相关规则（与 YAML 声明同一 fail-closed 实现）；不重跑全量 Validate，
	// 避免历史卷声明（如 webdav 的 extra.url）在运行期被二次拒绝。
	if verr := cfg.ValidateNewCachePool(decl); verr != nil {
		s.auditCachePoolDenied(r, decl.Name, auditActionCachePoolCreate, verr)
		sendJSONResponse(w, cachePoolCreateResponse{Message: "缓存池配置非法: " + verr.Error()}, http.StatusBadRequest)
		return
	}
	cfg.CachePools = append(cfg.CachePools, decl)
	cfg.MarkUICachePool(decl.Name, true)
	overlayPath := config.CachePoolsOverlayPath(cfg.StorageRoot)
	if perr := config.SaveCachePoolsOverlay(overlayPath, cfg.UICachePools()); perr != nil {
		cfg.RemoveCachePool(decl.Name)
		s.auditCachePoolDenied(r, decl.Name, auditActionCachePoolCreate, perr)
		sendJSONResponse(w, cachePoolCreateResponse{Message: "持久化缓存池失败"}, http.StatusInternalServerError)
		return
	}
	if rerr := s.CreatePoolRuntime(r.Context(), decl.Name); rerr != nil {
		// 回滚内存与覆盖文件（池未建成 ⇒ 不能留下「重启才失败」的声明）。
		cfg.RemoveCachePool(decl.Name)
		_ = config.SaveCachePoolsOverlay(overlayPath, cfg.UICachePools())
		// **根因必须落到日志**（2026-12-14 空配置实测）：此前只写审计类别（error=failed）且
		// 不记日志 ⇒ 部署实测只能看到「缓存池打开失败（已回滚）」，运维/用户都无法定位
		// （真实原因是 storeDir 未初始化）。审计仍保留脱敏类别，原始错误只进日志与
		// admin-only 响应体。
		s.Log().Warn("缓存池创建失败（已回滚）", "pool", decl.Name, "error", rerr)
		s.auditCachePoolDenied(r, decl.Name, auditActionCachePoolCreate, rerr)
		sendJSONResponse(w, cachePoolCreateResponse{Message: "缓存池打开失败（已回滚）：" + rerr.Error()}, http.StatusInternalServerError)
		return
	}
	s.recordAudit(r.Context(), Event{
		Action: auditActionCachePoolCreate, ObjectType: "cache_pool", Object: decl.Name,
		Result: auditResultSuccess,
		Detail: fmt.Sprintf("storages=%d default_action=%s policy=%d overlay=%s",
			len(decl.Storages), decl.DefaultAction, len(decl.Policy), config.CachePoolsOverlayRelPath),
	})
	sendJSONResponse(w, cachePoolCreateResponse{
		Success: true, Name: decl.Name, Overlay: config.CachePoolsOverlayRelPath,
	}, http.StatusOK)
}

// cachePoolsDeleteHandler 处理 DELETE /api/cache/pools/{name}。
func (s *Service) CachePoolsDeleteHandler(w http.ResponseWriter, r *http.Request) {
	if !s.requireCacheAdmin(w, r, auditActionCachePoolDelete) {
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	force := parseCacheForce(r)
	if name == "" {
		sendJSONResponse(w, map[string]any{"success": false, "message": "缺少池名"}, http.StatusBadRequest)
		return
	}
	if s == nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": "缓存能力未装配"}, http.StatusServiceUnavailable)
		return
	}
	if err := s.DeletePoolRuntime(name, force); err != nil {
		s.auditCachePoolDenied(r, name, auditActionCachePoolDelete, err)
		sendJSONResponse(w, map[string]any{"success": false, "message": cachePoolErrorText(err)}, cachePoolErrorStatus(err))
		return
	}
	overlayPath := config.CachePoolsOverlayPath(s.Cfg().StorageRoot)
	if perr := config.SaveCachePoolsOverlay(overlayPath, s.Cfg().UICachePools()); perr != nil {
		// 池已关闭并移除：持久化失败只影响「重启后是否复活该池」，如实告警。
		s.Log().Warn("缓存池已删除但覆盖文件写入失败（重启后可能复活）", "pool", name, "error", perr)
	}
	s.recordAudit(r.Context(), Event{
		Action: auditActionCachePoolDelete, ObjectType: "cache_pool", Object: name,
		Result: auditResultSuccess, Detail: "forced=" + strconv.FormatBool(force),
	})
	sendJSONResponse(w, map[string]any{"success": true, "name": name}, http.StatusOK)
}

// cachePoolEntriesHandler 处理 GET /api/cache/pools/{name}/entries。
func (s *Service) CachePoolEntriesHandler(w http.ResponseWriter, r *http.Request) {
	if !s.requireCacheAdmin(w, r, "cache_entry_list") {
		return
	}
	pool, ok := s.cachePoolByName(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	state := strings.TrimSpace(q.Get("state"))
	// state 是**闭集**：非法值必须显式拒绝。
	//
	// 为什么不能静默返回 0 条（2026-12-04 生产实测）：`--state bogus` 与「确实没有该状态的条目」
	// 响应**完全同形**（`total=0`），运维会把参数拼错误判成「缓存是空的」。合法值由
	// `cache.State` 常量集合给出，响应回显该集合便于直接修正。
	if !cache.ValidState(state) {
		sendJSONResponse(w, map[string]any{
			"success": false,
			"message": "未知的 state 过滤值（合法值：" + cache.ValidStateList() + "）",
		}, http.StatusBadRequest)
		return
	}
	limit, offset, perr := parseCachePage(q)
	if perr != nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": perr.Error()}, http.StatusBadRequest)
		return
	}
	total, page := filterCacheEntriesPage(pool, cacheEntryFilter{
		volume: strings.TrimSpace(q.Get("volume")),
		state:  state,
		prefix: strings.Trim(strings.TrimSpace(q.Get("prefix")), "/"),
	}, limit, offset, strings.TrimSpace(q.Get("sort")))
	if offset > total {
		offset = total
	}
	sendJSONResponse(w, cacheEntriesResponse{
		Pool: r.PathValue("name"), Total: total, Offset: offset, Limit: limit,
		Entries: page,
	}, http.StatusOK)
}

// cacheEntryFilter 是条目列举的过滤条件（空值 = 不过滤）。
type cacheEntryFilter struct {
	volume string
	state  string
	prefix string
}

// filterCacheEntriesPage 一次遍历完成「按过滤条件计数 + 只投影当前页」。
//
// 为什么要分页化（2026-12-03）：旧实现把**全部匹配条目**都投影成 `cacheEntryView` 再切片分页
// ——几十万条目的池上，翻到第 1 页也要分配全部 view（每条约 10 个字段 + 字符串引用）。
// 这里只在排序后对 `[offset,end)` 投影，`total` 仍精确（分页需要），内存只与页大小相关，
// 与池规模无关。
//
// 排序仍按 `(volume, path)` 保证分页稳定；排序作用于 `cache.Entry` 本身（`Range` 已给出
// 独立副本），不再为中转切片构造第二份结构。limit<=0 表示不分页（全部返回，供兼容调用）。
func filterCacheEntriesPage(pool *cache.Pool, f cacheEntryFilter, limit, offset int, sortKey ...string) (int, []cacheEntryView) {
	matched := make([]cache.Entry, 0, 64)
	pool.RangeEntries(func(e cache.Entry) bool {
		if f.volume != "" && e.Volume != f.volume {
			return true
		}
		if f.state != "" && string(e.State) != f.state {
			return true
		}
		if f.prefix != "" && !strings.HasPrefix(e.Path, f.prefix) {
			return true
		}
		matched = append(matched, e)
		return true
	})
	sortCacheEntries(matched, firstOrEmpty(sortKey))
	total := len(matched)
	start, end := 0, total
	if limit > 0 {
		start, end = paginateCacheEntries(total, limit, offset)
	}
	page := make([]cacheEntryView, 0, max(end-start, 0))
	for _, e := range matched[start:end] {
		page = append(page, cacheEntryView{
			Volume: e.Volume, Path: e.Path, Owner: e.Owner, Size: e.Size,
			State: string(e.State), Storage: e.Storage, AccessAt: e.AccessAt,
			RemoteMTime: e.RemoteMTime, LocalHash: e.LocalHash, WindowPart: e.Part != nil,
			Window: e.Part.WindowIndex(), PartOff: e.Part.StartOffset(), PartEnd: e.Part.StopOffset(),
		})
	}
	return total, page
}

// firstOrEmpty 取变参首项（空变参返回空串）——让 `filterCacheEntriesPage` 的
// 既有调用方（无 sort 参数）零改动。
func firstOrEmpty(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

// sortCacheEntries 按 `sort` 参数排序条目（空/未知 ⇒ 历史默认：卷 + 路径升序）。
//
// 与 files 列表同因（2026-12-03）：只按路径序时，「最久未访问（LRU 尾部，最先被淘汰）」、
// 「最大的」、「待补传的」都排不到前面，运维要翻页才能找到该处置的条目。
//   - `access`：访问时间**升序**（最久没碰过的在前）；未记录访问时间（0）排最前；
//   - `size`：字节**降序**；
//   - `state`：按处置优先级 awaiting_upload > unverified > clean，同级再按路径。
//
// 排序键相同时一律回落「卷 + 路径」⇒ 翻页稳定。
func sortCacheEntries(entries []cache.Entry, key string) {
	byPath := func(i, j int) bool {
		if entries[i].Volume != entries[j].Volume {
			return entries[i].Volume < entries[j].Volume
		}
		return entries[i].Path < entries[j].Path
	}
	var less func(i, j int) bool
	switch key {
	case "access":
		less = func(i, j int) bool {
			if entries[i].AccessAt != entries[j].AccessAt {
				return entries[i].AccessAt < entries[j].AccessAt
			}
			return byPath(i, j)
		}
	case "size":
		less = func(i, j int) bool {
			if entries[i].Size != entries[j].Size {
				return entries[i].Size > entries[j].Size
			}
			return byPath(i, j)
		}
	case "state":
		less = func(i, j int) bool {
			ri, rj := cacheStateRank(entries[i].State), cacheStateRank(entries[j].State)
			if ri != rj {
				return ri < rj
			}
			return byPath(i, j)
		}
	default:
		less = byPath
	}
	sort.Slice(entries, less)
}

// cacheStateRank 返回状态的「处置优先级」（越小越靠前）：待补传 > 待核对 > 已一致。
//
// 为什么这个顺序：`awaiting_upload` 是唯一本地副本（需要补传或人工确认），`unverified` 待核对，
// `clean` 无需动作 —— 运维打开条目列表最常找的就是前两类。
func cacheStateRank(st cache.State) int {
	switch st {
	case cache.StateAwaitingUpload:
		return 0
	case cache.StateUnverified:
		return 1
	default:
		return 2
	}
}

// paginateCacheEntries 把 (total, limit, offset) 夹到合法区间，返回 [offset,end)。
func paginateCacheEntries(total, limit, offset int) (int, int) {
	if offset > total {
		offset = total
	}
	if offset < 0 {
		offset = 0
	}
	end := min(offset+limit, total)
	return offset, end
}

// cachePoolEntryContentHandler 处理 GET /api/cache/pools/{name}/entry（内容片段）。
func (s *Service) CachePoolEntryContentHandler(w http.ResponseWriter, r *http.Request) {
	if !s.requireCacheAdmin(w, r, "cache_entry_read") {
		return
	}
	pool, ok := s.cachePoolByName(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	volume := strings.TrimSpace(q.Get("volume"))
	path := strings.Trim(strings.TrimSpace(q.Get("path")), "/")
	if volume == "" || path == "" {
		sendJSONResponse(w, map[string]any{"success": false, "message": "必须指定 volume 与 path"}, http.StatusBadRequest)
		return
	}
	offset, length, perr := parseCacheRange(q)
	if perr != nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": perr.Error()}, http.StatusBadRequest)
		return
	}
	ref, found := lookupCacheEntryRef(pool, volume, path)
	if !found {
		sendJSONResponse(w, map[string]any{"success": false, "message": "缓存条目不存在"}, http.StatusNotFound)
		return
	}
	data, size, err := pool.ReadEntryRange(ref, offset, length)
	if err != nil && !errors.Is(err, io.EOF) {
		sendJSONResponse(w, map[string]any{"success": false, "message": "读取缓存内容失败"}, cachePoolErrorStatus(err))
		return
	}
	sendJSONResponse(w, cacheEntryContentResponse{
		Volume: volume, Path: path, Size: size, Offset: offset, Length: len(data),
		Hex: hex.EncodeToString(data), ASCII: cacheASCIIView(data),
		Note: "内容为本地缓存副本的原始字节；密文卷（secretdata）此处即密文，不可直接阅读。",
	}, http.StatusOK)
}

// cachePoolEntryDeleteHandler 处理 DELETE /api/cache/pools/{name}/entry。
func (s *Service) CachePoolEntryDeleteHandler(w http.ResponseWriter, r *http.Request) {
	if !s.requireCacheAdmin(w, r, auditActionCacheEntryDelete) {
		return
	}
	pool, ok := s.cachePoolByName(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	volume := strings.TrimSpace(q.Get("volume"))
	path := strings.Trim(strings.TrimSpace(q.Get("path")), "/")
	if volume == "" || path == "" {
		sendJSONResponse(w, map[string]any{"success": false, "message": "必须指定 volume 与 path"}, http.StatusBadRequest)
		return
	}
	deleted, err := pool.DeleteEntry(volume, path, parseCacheForce(r))
	if err != nil {
		s.auditCachePoolDenied(r, path, auditActionCacheEntryDelete, err)
		sendJSONResponse(w, map[string]any{"success": false, "message": cacheEntryDeleteErrorText(err)}, cachePoolErrorStatus(err))
		return
	}
	s.recordAudit(r.Context(), Event{
		Action: auditActionCacheEntryDelete, ObjectType: "cache_entry", Object: path,
		Volume: volume, Result: auditResultSuccess,
		Detail: fmt.Sprintf("pool=%s state=%s size=%d", r.PathValue("name"), deleted.State, deleted.Size),
	})
	sendJSONResponse(w, cacheEntryDeleteResponse{
		Success: true, Volume: volume, Path: path, Size: deleted.Size, State: string(deleted.State),
	}, http.StatusOK)
}

// cacheEntryDeleteErrorText 返回单条删除的固定中文文案。
func cacheEntryDeleteErrorText(err error) string {
	switch {
	case errors.Is(err, cache.ErrAwaitingUploadPending):
		return "该条目是尚未补传远端的唯一副本；确认远端内容正确后使用 force=true 丢弃"
	case errors.Is(err, cache.ErrEntryNotFound):
		return "缓存条目不存在"
	default:
		return "删除缓存条目失败"
	}
}

// cachePoolByName 解析路径里的池名；未装配/不存在 ⇒ 404（不伪造空结果）。
func (s *Service) cachePoolByName(w http.ResponseWriter, r *http.Request) (*cache.Pool, bool) {
	name := strings.TrimSpace(r.PathValue("name"))
	pool := s.CachePool(name)
	if pool == nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": "缓存池不存在或未装配"}, http.StatusNotFound)
		return nil, false
	}
	return pool, true
}

// lookupCacheEntryRef 按 (volume, path) 定位条目身份（owner 从状态库回填）。
func lookupCacheEntryRef(pool *cache.Pool, volume, path string) (cache.EntryRef, bool) {
	var found cache.EntryRef
	var ok bool
	// 同上：定位只需遍历，不要全表快照（回调在读锁内 ⇒ 只读，不触发池写入口）。
	pool.RangeEntries(func(e cache.Entry) bool {
		if e.Volume == volume && e.Path == path {
			found, ok = e.Ref(), true
			return false // 命中即停
		}
		return true
	})
	return found, ok
}

// cacheASCIIView 把字节渲染为「可打印 ASCII + '.' 占位」的等长视图（与 hex 逐字节对齐）。
func cacheASCIIView(data []byte) string {
	out := make([]byte, len(data))
	for i, b := range data {
		if b >= 0x20 && b < 0x7f {
			out[i] = b
			continue
		}
		out[i] = '.'
	}
	return string(out)
}

// cachePoolErrorStatus 把缓存池/条目错误映射为 HTTP 状态码（只按哨兵判定）。
func cachePoolErrorStatus(err error) int {
	switch {
	case errors.Is(err, cache.ErrEntryNotFound), errors.Is(err, ErrCachePoolNotFound):
		return http.StatusNotFound
	case errors.Is(err, cache.ErrAwaitingUploadPending), errors.Is(err, cache.ErrRebuilding),
		errors.Is(err, ErrCachePoolExists), errors.Is(err, ErrCachePoolInUse):
		return http.StatusConflict
	case errors.Is(err, ErrCachePoolNotOwned):
		return http.StatusForbidden
	case errors.Is(err, cache.ErrPoolClosed):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// cachePoolErrorText 把错误映射为固定中文文案（不把原始错误文本回给客户端）。
func cachePoolErrorText(err error) string {
	switch {
	case errors.Is(err, cache.ErrAwaitingUploadPending):
		return "池内存在尚未补传远端的 awaiting_upload 条目；确认远端内容正确后使用 force=true 删除"
	case errors.Is(err, ErrCachePoolInUse):
		return "缓存池仍被卷引用，需先修改卷的 extra.cache.pool 或删除卷"
	case errors.Is(err, ErrCachePoolNotOwned):
		return ErrCachePoolNotOwned.Error()
	case errors.Is(err, ErrCachePoolNotFound):
		return "缓存池不存在"
	case errors.Is(err, cache.ErrRebuilding), errors.Is(err, cache.ErrPoolClosed):
		return "缓存池正在重建或已关闭，请稍后重试"
	default:
		return "操作失败"
	}
}

// auditCachePoolDenied 记录被拒的池/条目变更（固定类别，不带原始错误文本）。
func (s *Service) auditCachePoolDenied(r *http.Request, object, action string, err error) {
	s.recordAudit(r.Context(), Event{
		Action: action, ObjectType: "cache_pool", Object: object,
		Result: auditResultDenied, Detail: "error=" + cachePoolErrorCategory(err),
	})
}

// cachePoolErrorCategory 把错误归类为固定类别（审计不携带原始错误文本/绝对路径）。
func cachePoolErrorCategory(err error) string {
	switch {
	case errors.Is(err, ErrCachePoolExists):
		return "exists"
	case errors.Is(err, ErrCachePoolInUse):
		return "in_use"
	case errors.Is(err, ErrCachePoolNotOwned):
		return "not_ui_owned"
	case errors.Is(err, cache.ErrAwaitingUploadPending):
		return "awaiting_upload_pending"
	case errors.Is(err, cache.ErrEntryNotFound):
		return "entry_not_found"
	case errors.Is(err, cache.ErrRebuilding), errors.Is(err, cache.ErrPoolClosed):
		return "pool_unavailable"
	default:
		return "failed"
	}
}

// decodeCachePoolCreateRequest 解析创建请求（限长）。
func decodeCachePoolCreateRequest(w http.ResponseWriter, r *http.Request) (cachePoolCreateRequest, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxCachePoolBodyBytes)
	var req cachePoolCreateRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // 未知字段不得静默忽略（拼写错误会悄悄改变池配置）
	if err := dec.Decode(&req); err != nil {
		sendJSONResponse(w, cachePoolCreateResponse{Message: "请求体解析失败"}, http.StatusBadRequest)
		return req, false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		sendJSONResponse(w, cachePoolCreateResponse{Message: "请求体含多余内容"}, http.StatusBadRequest)
		return req, false
	}
	// 读到 EOF 触发 SproxySig bodyValidator 的哈希校验（Decode 自身不保证读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		sendJSONResponse(w, cachePoolCreateResponse{Message: "请求体校验失败"}, http.StatusBadRequest)
		return req, false
	}
	return req, true
}

// toDecl 把请求体转换为配置声明（只做形状校验；路径/重叠等语义由 cfg.Validate 兜底）。
func (req cachePoolCreateRequest) toDecl() (config.CachePoolConfig, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return config.CachePoolConfig{}, errors.New("必须指定池名")
	}
	if len(req.Storages) == 0 {
		return config.CachePoolConfig{}, errors.New("至少需要一块存储目录")
	}
	decl := config.CachePoolConfig{
		Name:          name,
		DefaultAction: strings.TrimSpace(req.DefaultAction),
		Watermark:     req.Watermark,
		ReserveMin:    req.ReserveMin,
		MaxEntryBytes: req.MaxEntryBytes,
		VerifyBudget:  req.VerifyBudget,
		MaxBytes:      req.MaxBytes,
	}
	if req.TTLVerifySec < 0 {
		return config.CachePoolConfig{}, errors.New("ttl_verify_seconds 不能为负数")
	}
	if req.TTLVerifySec > 0 {
		decl.TTLVerify = time.Duration(req.TTLVerifySec) * time.Second
	}
	for _, s := range req.Storages {
		p := strings.TrimSpace(s.Path)
		if p == "" {
			return config.CachePoolConfig{}, errors.New("存储目录路径不能为空")
		}
		decl.Storages = append(decl.Storages, config.CacheStorageConfig{Path: p, MaxBytes: s.MaxBytes})
	}
	for _, p := range req.Policy {
		rule := config.CachePolicyConfig{
			Match: strings.TrimSpace(p.Match), MinBytes: p.MinBytes, MaxBytes: p.MaxBytes,
			Action: strings.TrimSpace(p.Action), Part: strings.TrimSpace(p.Part), Priority: p.Priority,
		}
		if p.TTLSec < 0 {
			return config.CachePoolConfig{}, errors.New("policy.ttl_seconds 不能为负数")
		}
		if p.TTLSec > 0 {
			rule.TTL = time.Duration(p.TTLSec) * time.Second
		}
		decl.Policy = append(decl.Policy, rule)
	}
	return decl, nil
}

// parseCachePage 解析分页参数（limit 默认 50、上限 200；显式非法值报错，不静默回落默认）。
func parseCachePage(q map[string][]string) (limit, offset int, err error) {
	limit = 50
	if v := firstQuery(q, "limit"); v != "" {
		n, perr := strconv.Atoi(v)
		if perr != nil || n <= 0 {
			return 0, 0, fmt.Errorf("limit 必须为正整数（收到 %q）", v)
		}
		if n > cacheEntriesPageLimit {
			n = cacheEntriesPageLimit
		}
		limit = n
	}
	if v := firstQuery(q, "offset"); v != "" {
		n, perr := strconv.Atoi(v)
		if perr != nil || n < 0 {
			return 0, 0, fmt.Errorf("offset 必须为非负整数（收到 %q）", v)
		}
		offset = n
	}
	return limit, offset, nil
}

// parseCacheRange 解析 offset/length（offset ≥ 0；length 默认 4 KiB、上限 64 KiB）。
func parseCacheRange(q map[string][]string) (offset, length int64, err error) {
	if v := firstQuery(q, "offset"); v != "" {
		n, perr := strconv.ParseInt(v, 10, 64)
		if perr != nil || n < 0 {
			return 0, 0, errors.New("offset 必须是非负整数")
		}
		offset = n
	}
	length = defaultCacheEntryReadBytes
	if v := firstQuery(q, "length"); v != "" {
		n, perr := strconv.ParseInt(v, 10, 64)
		if perr != nil || n <= 0 {
			return 0, 0, errors.New("length 必须是正整数")
		}
		length = n
	}
	if length > maxCacheEntryReadBytes {
		length = maxCacheEntryReadBytes
	}
	return offset, length, nil
}

// parseCacheForce 解析 force（1/true/yes）。
func parseCacheForce(r *http.Request) bool {
	v := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("force")))
	return v == "1" || v == "true" || v == "yes"
}

// firstQuery 取首个查询参数（去空白）。
func firstQuery(q map[string][]string, key string) string {
	if vs := q[key]; len(vs) > 0 {
		return strings.TrimSpace(vs[0])
	}
	return ""
}
