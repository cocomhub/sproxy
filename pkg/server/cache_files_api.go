// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// 缓存「按原始文件聚合 + 分块进度网格」（设计
// docs/designs/2026-12-01-cache-original-file-progress-grid.md）。
//
//	GET /api/cache/pools/{name}/files?volume=&prefix=&limit=&offset=
//	GET /api/cache/pools/{name}/file?volume=&path=&basis=
//
// 语义：secretdata 卷（wrapper）的缓存条目是**密文 blob**；本视图经
// `registry.BlobResolverBinding`（装配层按物理卷登记）把条目映射回**原始明文文件**与其
// 逻辑区间（纯算术，不解密），再投影成 `progressgrid.Grid`（块状态 + 物理落点）。
// 非 secretdata 卷（无解析器）按条目路径自身聚合（logical_volume == 物理卷）。
//
// 权限：admin（跨租户路径；只回显路径/偏移/状态，不回显内容）。

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/cocomhub/sproxy/pkg/progressgrid"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// cacheGridBasis 是默认网格粒度（4 MiB，与缓存窗口对齐；设计 §10 决策 1）。
const cacheGridBasis = int64(4 << 20)

// cacheFileView 是按原始文件聚合的一行。
type cacheFileView struct {
	Volume        string `json:"volume"`
	LogicalVolume string `json:"logical_volume"`
	Path          string `json:"path"`
	Size          int64  `json:"size"`
	CachedBytes   int64  `json:"cached_bytes"`
	CoverageBP    int    `json:"coverage_bp"`
	Entries       int    `json:"entries"`
	Unresolved    int    `json:"unresolved"`
	// UnresolvedReasons 是未解析条目的**分类原因分布**（`not_found`/`meta_missing`/
	// `too_many_candidates`/`ambiguous`）。
	//
	// 为什么必须给（2026-12-04 生产实测：145 条目里 43 条未解析）：只给数字时运维无法判断是
	// 「文件已在远端删除（缓存残留，可清）」还是「meta 读不到（查卷/权限）」还是「候选超限（加前缀）」。
	UnresolvedReasons map[string]int `json:"unresolved_reasons,omitempty"`
	// SizeLowerBound 表示 size 只是**下界**：无解析器的卷上，只有窗口部分条目时文件真实
	// 长度未知（满窗只能证明「文件至少到窗口末端」）。此时 coverage_bp 是**高估**，
	// 调用方应按「≥」解读，不要据此判断缓存是否完整。
	SizeLowerBound bool `json:"size_lower_bound,omitempty"`
}

type cacheFilesResponse struct {
	Pool   string          `json:"pool"`
	Total  int             `json:"total"`
	Offset int             `json:"offset"`
	Limit  int             `json:"limit"`
	Files  []cacheFileView `json:"files"`
}

// cacheFileGridResponse 是单文件网格响应。
type cacheFileGridResponse struct {
	Volume        string                 `json:"volume"`
	LogicalVolume string                 `json:"logical_volume"`
	Path          string                 `json:"path"`
	Size          int64                  `json:"size"`
	Basis         int64                  `json:"basis"`
	Grid          progressgrid.Grid      `json:"grid"`
	Unresolved    []cacheUnresolvedEntry `json:"unresolved,omitempty"`
}

// cacheUnresolvedEntry 是未能映射到原始文件的物理条目（显式可见，不静默隐藏）。
type cacheUnresolvedEntry struct {
	Physical string `json:"physical"`
	Reason   string `json:"reason"`
}

// cachePiece 是「原始文件的一段已缓存区间」及其物理落点。
type cachePiece struct {
	logicalOffset int64
	length        int64
	ref           progressgrid.Ref
}

// cacheFileAgg 是聚合中间态。
type cacheFileAgg struct {
	volume        string
	logicalVolume string
	path          string
	size          int64
	pieces        []cachePiece
	entries       int
	unresolved    []cacheUnresolvedEntry
	// sizeLowerBound 见 cacheFileView.SizeLowerBound。
	sizeLowerBound bool
}

// cacheFilesHandler 处理 GET /api/cache/pools/{name}/files。
func (h *Handlers) cacheFilesHandler(w http.ResponseWriter, r *http.Request) {
	if !h.requireCacheAdmin(w, r, "cache_file_list") {
		return
	}
	pool, ok := h.cachePoolByName(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	volume := strings.TrimSpace(q.Get("volume"))
	prefix := strings.Trim(strings.TrimSpace(q.Get("prefix")), "/")
	limit, offset := parseCachePage(q)
	aggs, unresolved := h.aggregateCacheFiles(r.Context(), pool, volume, prefix)
	files := make([]cacheFileView, 0, len(aggs))
	for _, a := range aggs {
		view := cacheFileView{
			Volume: a.volume, LogicalVolume: a.logicalVolume, Path: a.path, Size: a.size,
			Entries: a.entries, Unresolved: len(a.unresolved),
			UnresolvedReasons: countUnresolvedReasons(a.unresolved),
			SizeLowerBound:    a.sizeLowerBound,
		}
		// **并集口径**（与单文件网格一致）：piece 之间可能重叠（整文件条目 + 后续窗口回填），
		// 直接长度相加会虚高（生产实测列表 337411861 B vs 网格 337408781 B；极端可超文件大小，
		// 旧实现靠 `min(covered,size)` 掩盖）。复用 progressgrid 的合并逻辑，保证两种视图同源。
		covered := unionBytes(a.pieces, a.size)
		view.CachedBytes = covered
		if a.size > 0 {
			view.CoverageBP = min(int(covered*10000/a.size), 10000)
		}
		files = append(files, view)
	}
	_ = unresolved
	sortCacheFileViews(files, q.Get("sort"))
	total := len(files)
	offset, end := paginateCacheEntries(total, limit, offset)
	sendJSONResponse(w, cacheFilesResponse{
		Pool: r.PathValue("name"), Total: total, Offset: offset, Limit: limit,
		Files: files[offset:end],
	}, http.StatusOK)
}

// sortCacheFileViews 按 `sort` 参数排序聚合行（空/未知 ⇒ 历史默认：卷 + 路径升序）。
//
// 为什么需要（2026-12-03）：UI 固定按路径序取前 200 行，几百个文件的池里「只缓存了一点的
// 大文件」「有未解析条目的文件」都排不到前面，运维要翻页才能找到真正要关心的行。
//   - `coverage`：覆盖率**升序**（最缺的在前，且把 size=0 的退化行排最后）；
//   - `size`：文件大小**降序**（大文件优先排查）；
//   - `unresolved`：未解析条目数**降序**（解析器/装配问题先暴露）；
//
// 排序键相同时回落到「卷 + 路径」保证**结果稳定**（翻页不会抖动）。
func sortCacheFileViews(files []cacheFileView, key string) {
	byPath := func(i, j int) bool {
		if files[i].LogicalVolume != files[j].LogicalVolume {
			return files[i].LogicalVolume < files[j].LogicalVolume
		}
		return files[i].Path < files[j].Path
	}
	var less func(i, j int) bool
	switch key {
	case "coverage":
		less = func(i, j int) bool {
			// size<=0 的行覆盖率无意义（服务端给 0）⇒ 一律排最后，不参与"最缺"排序。
			zi, zj := files[i].Size <= 0, files[j].Size <= 0
			if zi != zj {
				return zj // 非零 size 在前
			}
			if files[i].CoverageBP != files[j].CoverageBP {
				return files[i].CoverageBP < files[j].CoverageBP
			}
			return byPath(i, j)
		}
	case "size":
		less = func(i, j int) bool {
			if files[i].Size != files[j].Size {
				return files[i].Size > files[j].Size
			}
			return byPath(i, j)
		}
	case "unresolved":
		less = func(i, j int) bool {
			if files[i].Unresolved != files[j].Unresolved {
				return files[i].Unresolved > files[j].Unresolved
			}
			return byPath(i, j)
		}
	default:
		less = byPath
	}
	sort.Slice(files, less)
}

// cacheFileGridHandler 处理 GET /api/cache/pools/{name}/file。
func (h *Handlers) cacheFileGridHandler(w http.ResponseWriter, r *http.Request) {
	if !h.requireCacheAdmin(w, r, "cache_file_grid") {
		return
	}
	pool, ok := h.cachePoolByName(w, r)
	if !ok {
		return
	}
	req, perr := parseCacheFileGridQuery(r)
	if perr != nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": perr.Error()}, http.StatusBadRequest)
		return
	}
	aggs, _ := h.aggregateCacheFiles(r.Context(), pool, req.volume, "")
	target := findCacheFileAgg(aggs, req.volume, req.path, req.logicalVolume)
	if target == nil {
		sendJSONResponse(w, map[string]any{"success": false, "message": "该文件在缓存中没有条目"}, http.StatusNotFound)
		return
	}
	b := progressgrid.New(target.size, req.basis)
	for _, p := range target.pieces {
		ref := p.ref
		b.SetRange(p.logicalOffset, p.length, "", &ref)
	}
	sendJSONResponse(w, cacheFileGridResponse{
		Volume: target.volume, LogicalVolume: target.logicalVolume, Path: target.path,
		Size: target.size, Basis: b.Basis(), Grid: b.Finish(), Unresolved: target.unresolved,
	}, http.StatusOK)
}

// cacheFileGridQuery 是单文件网格的已解析参数。
type cacheFileGridQuery struct {
	volume        string
	logicalVolume string
	path          string
	basis         int64
}

// parseCacheFileGridQuery 解析并校验查询参数（缺 volume/path ⇒ 错误）。
func parseCacheFileGridQuery(r *http.Request) (cacheFileGridQuery, error) {
	q := r.URL.Query()
	req := cacheFileGridQuery{
		volume:        strings.TrimSpace(q.Get("volume")),
		logicalVolume: strings.TrimSpace(q.Get("logical_volume")),
		path:          strings.Trim(strings.TrimSpace(q.Get("path")), "/"),
		basis:         cacheGridBasis,
	}
	if req.volume == "" || req.path == "" {
		return req, errors.New("必须指定 volume 与 path")
	}
	if v := strings.TrimSpace(q.Get("basis")); v != "" {
		if n, err := parseInt64(v); err == nil && n > 0 {
			req.basis = n
		}
	}
	return req, nil
}

// findCacheFileAgg 按 (path, logicalVolume) 在聚合结果中定位文件。
func findCacheFileAgg(aggs []*cacheFileAgg, volume, path, logicalVolume string) *cacheFileAgg {
	for _, a := range aggs {
		if a.path != path || (volume != "" && a.volume != volume) {
			continue
		}
		if logicalVolume != "" && a.logicalVolume != logicalVolume {
			continue
		}
		return a
	}
	return nil
}

// aggregateCacheFiles 把池内条目聚合到原始文件（按 volume/prefix 过滤）。
//
// 返回：按 (logicalVolume, path) 聚合的文件列表 + 全局未解析条目。
func (h *Handlers) aggregateCacheFiles(ctx context.Context, pool *cache.Pool, volume, prefix string) ([]*cacheFileAgg, []cacheUnresolvedEntry) {
	byKey := map[string]*cacheFileAgg{}
	var unresolved []cacheUnresolvedEntry
	// **不用 `pool.Entries()`**：它是 `Store.Snapshot`（读锁内构造全部键 + 排序，O(n log n)）；
	// 聚合结果本来就要按 (logicalVolume, path) 重排，那份排序纯属浪费，且大池上一次列表请求
	// 会长时间占住状态库读锁（写入/读命中都被拖住）。`RangeEntries` 未排序、不构造键。
	// 注意：回调在读锁内执行 ⇒ 只做投影，绝不回调池的写入口（见其注释）。
	pool.RangeEntries(func(e cache.Entry) bool {
		if volume != "" && e.Volume != volume {
			return true
		}
		if prefix != "" && !strings.HasPrefix(e.Path, prefix) {
			return true
		}
		binding, hasResolver := h.blobResolverFor(e.Volume)
		if hasResolver {
			agg, uerr := h.aggregateSecretdataEntry(ctx, binding, e)
			if uerr != nil {
				unresolved = append(unresolved, *uerr)
				// 未解析条目仍归入「物理路径自身」的伪文件，避免从列表消失。
				agg = plainAgg(e)
				agg.unresolved = append(agg.unresolved, *uerr)
			}
			mergeCacheFileAgg(byKey, agg)
			return true
		}
		mergeCacheFileAgg(byKey, plainAgg(e))
		return true
	})
	out := make([]*cacheFileAgg, 0, len(byKey))
	for _, a := range byKey {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].logicalVolume != out[j].logicalVolume {
			return out[i].logicalVolume < out[j].logicalVolume
		}
		return out[i].path < out[j].path
	})
	return out, unresolved
}

// mergeCacheFileAgg 把同键聚合合并（pieces/entries/unresolved 累加，size 取最大）。
// unionBytes 返回各 piece 覆盖的**并集**字节数（与网格同口径，重叠只算一次）。
//
// 与网格实现共用 `progressgrid.Builder`（同一份合并/裁剪逻辑），避免两处口径漂移：
// 列表与网格是同一份缓存的两种视图，数字必须相等。
func unionBytes(pieces []cachePiece, size int64) int64 {
	if len(pieces) == 0 {
		return 0
	}
	b := progressgrid.New(size, max(size, 1))
	for _, p := range pieces {
		b.SetRange(p.logicalOffset, p.length, "", nil)
	}
	return b.Finish().Covered
}

func mergeCacheFileAgg(byKey map[string]*cacheFileAgg, a *cacheFileAgg) {
	key := a.logicalVolume + "\x00" + a.path
	cur, ok := byKey[key]
	if !ok {
		byKey[key] = a
		return
	}
	cur.entries += a.entries
	cur.pieces = append(cur.pieces, a.pieces...)
	cur.unresolved = append(cur.unresolved, a.unresolved...)
	if a.size > cur.size {
		cur.size = a.size
		cur.sizeLowerBound = a.sizeLowerBound
	} else if a.size == cur.size {
		// 同一大小：有任一来源是精确值 ⇒ 整体精确（下界只在全部来源都是下界时成立）。
		cur.sizeLowerBound = cur.sizeLowerBound && a.sizeLowerBound
	}
}

// plainAgg 是无解析器（或解析失败）时的聚合：条目路径自身即「原始文件」。
func plainAgg(e cache.Entry) *cacheFileAgg {
	size := e.Size
	start := int64(0)
	length := size
	lowerBound := false
	if e.Part != nil {
		// **窗口部分条目的 `Size` 是该窗口的字节数（≤4 MiB），不是文件大小**。
		// 文件大小只能由窗口位点推出**下界**：
		//   - 满窗（Size == 窗口跨度）⇒ 文件至少到 Part.End（无法证明更长）；
		//   - 末端窗口（Size < 跨度）⇒ 文件末端就是 Part.Off + Size。
		// 直接拿 `e.Size` 当文件大小会让 W1+ 的窗口被钳成 `length = size-start < 0 ⇒ 0`
		// （窗口完全不计数），列表与网格的文件大小/覆盖率全错（2026-12-03 实测）。
		span := e.Part.End - e.Part.Off
		if e.Size < span {
			// 末端窗口：Size 是「Part.Off 到文件末端」的字节数 ⇒ 文件末端**精确**可知。
			size = e.Part.Off + max(e.Size, 0)
		} else {
			// 满窗：只能证明文件至少到 Part.End（真实长度未知）⇒ size 是下界。
			size = e.Part.End
			lowerBound = true
		}
		start = e.Part.Off
		length = min(span, size-start)
	}
	if length < 0 {
		length = 0
	}
	return &cacheFileAgg{
		volume: e.Volume, logicalVolume: e.Volume, path: e.Path, size: size, entries: 1,
		sizeLowerBound: lowerBound,
		pieces: []cachePiece{{
			logicalOffset: start, length: length,
			ref: progressgrid.Ref{
				Volume: e.Volume, Path: e.Path, Offset: start, Length: length,
				State: progressgrid.State(e.State), Kind: cacheEntryKind(e),
			},
		}},
	}
}

// aggregateSecretdataEntry 把一条密文条目映射到原始文件与逻辑区间。
func (h *Handlers) aggregateSecretdataEntry(ctx context.Context, binding registry.BlobResolverBinding, e cache.Entry) (*cacheFileAgg, *cacheUnresolvedEntry) {
	rel := stripBlobPrefix(e.Path, binding.Prefix)
	mapping, err := binding.Resolver.ResolveBlob(ctx, rel)
	if err != nil {
		return nil, &cacheUnresolvedEntry{Physical: e.Path, Reason: blobResolveReason(err)}
	}
	encStart, encEnd := entryCipherRange(e)
	agg := &cacheFileAgg{
		volume: e.Volume, logicalVolume: mapping.LogicalVolume, path: mapping.LogicalPath,
		size: mapping.FileSize, entries: 1,
	}
	for _, r := range mapping.Ranges {
		s, t := overlap(encStart, encEnd, r.EncOffset, r.EncOffset+r.EncSize)
		if t <= s {
			continue
		}
		agg.pieces = append(agg.pieces, cachePiece{
			logicalOffset: r.OrigOffset + (s - r.EncOffset),
			length:        t - s,
			ref: progressgrid.Ref{
				Volume: e.Volume, Path: e.Path, Offset: s, Length: t - s,
				State: progressgrid.State(e.State), Kind: cacheEntryKind(e),
			},
		})
	}
	return agg, nil
}

// entryCipherRange 返回条目在物理 blob 内的密文区间（整块或窗口 Part）。
func entryCipherRange(e cache.Entry) (start, end int64) {
	if e.Part != nil {
		return e.Part.Off, e.Part.End
	}
	return 0, e.Size
}

// stripBlobPrefix 剥掉目标卷内的路径前缀（`mydisk/s/...` 的 `s`）。
func stripBlobPrefix(p, prefix string) string {
	p = strings.Trim(strings.TrimPrefix(p, "/"), "/")
	prefix = strings.Trim(prefix, "/")
	if prefix == "" {
		return p
	}
	if strings.HasPrefix(p, prefix+"/") {
		return p[len(prefix)+1:]
	}
	return p
}

// overlap 返回两区间交集 [s,t)。
func overlap(aStart, aEnd, bStart, bEnd int64) (int64, int64) {
	s := max(aStart, bStart)
	t := max(min(aEnd, bEnd), s)
	return s, t
}

// cacheEntryKind 把条目形态映射为落点类型（window/whole）。
func cacheEntryKind(e cache.Entry) string {
	if e.Part != nil {
		return "window"
	}
	return "whole"
}

// blobResolveReason 提取固定类别原因（未知错误归类 unresolved）。
func blobResolveReason(err error) string {
	var rerr *syncpkg.BlobResolveError
	if errors.As(err, &rerr) && rerr.Reason != "" {
		return rerr.Reason
	}
	if errors.Is(err, syncpkg.ErrBlobUnresolved) {
		return "not_found"
	}
	return "unresolved"
}

// blobResolverFor 返回物理卷的解析器绑定（未装配卷集/未登记 ⇒ false）。
func (h *Handlers) blobResolverFor(volume string) (registry.BlobResolverBinding, bool) {
	set := h.volSet
	if set == nil {
		return registry.BlobResolverBinding{}, false
	}
	return set.BlobResolver(volume)
}

// parseInt64 解析十进制 int64（空/非法 ⇒ 错误）。
func parseInt64(s string) (int64, error) {
	var n int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errors.New("not a number")
		}
		n = n*10 + int64(c-'0')
		if n < 0 {
			return 0, errors.New("overflow")
		}
	}
	if s == "" {
		return 0, errors.New("empty")
	}
	return n, nil
}

// cacheFSStatResponse 是缓存盘物理事实统计响应。
type cacheFSStatResponse struct {
	Pool  string         `json:"pool"`
	Disks []cache.FSStat `json:"disks"`
	// Summary 是全池汇总（多盘相加；Entries 与 Files 的差即「盘上多余的普通文件」）。
	Summary cacheFSStatSummary `json:"summary"`
}

// cacheFSStatSummary 是全池汇总。
type cacheFSStatSummary struct {
	Entries         int `json:"entries"`
	Files           int `json:"files"`
	Dirs            int `json:"dirs"`
	EmptyDirs       int `json:"empty_dirs"`
	AnchorEmptyDirs int `json:"anchor_empty_dirs"`
	// MissingFiles 是「账本有条目但盘上没有文件」的数量（缓存文件被外部删除/盘部分损坏）。
	MissingFiles int `json:"missing_files"`
	// Bytes 是盘上普通文件总字节（含 staging），可与池的记账 `used` 对比发现记账漂移。
	Bytes int64 `json:"bytes"`
	// PrunedDirs 是本进程**累计**自动清理的空目录数（删除即检查的观测证据）。
	PrunedDirs   int64 `json:"pruned_dirs"`
	StagingFiles int   `json:"staging_files"`
	OrphanFiles  int   `json:"orphan_files"`
}

// cacheFSStatHandler 处理 GET /api/cache/pools/{name}/fs-stat（**只读自检**）。
//
// 用途：回答「删了缓存之后，盘上是否真的干净」——盘上文件数 vs 状态库条目数、
// 空目录数（收敛后应只剩结构锚点）、staging 残留。
//
// 语义边界：
//   - **只读**：不删、不修、不登记；结论仅供人工判断（`orphan_files` 可能是历史遗留，
//     不要据此自动删除）；
//   - O(盘上文件数)：只应被运维显式调用，**不要**接进周期巡检；
//   - 重建进行中 ⇒ 409（盘正在被改写，统计无意义）；池不存在 ⇒ 404。
func (h *Handlers) cacheFSStatHandler(w http.ResponseWriter, r *http.Request) {
	if !h.requireCacheAdmin(w, r, "cache_fs_stat") {
		return
	}
	// 池名存在但装配失败（禁用）时，404「不存在」会与 `cache pools` 的 `disabled[]` 矛盾 ——
	// 会让人以为「配置没生效是因为池名写错了」。先查禁用，再退回通用 404。
	name := strings.TrimSpace(r.PathValue("name"))
	pool := h.CachePool(name)
	if pool == nil {
		if reason, disabled := h.cacheWiring.DisabledReason(name); disabled {
			sendJSONResponse(w, map[string]any{
				"success": false, "disabled": true, "reason": reason,
				"message": "缓存池已禁用（配置存在但装配失败）：" + reason,
			}, http.StatusConflict)
			return
		}
		sendJSONResponse(w, map[string]any{"success": false, "message": "缓存池不存在或未装配"}, http.StatusNotFound)
		return
	}
	disks, err := pool.FSStat(r.Context())
	if err != nil {
		if errors.Is(err, cache.ErrRebuilding) {
			sendJSONResponse(w, map[string]any{"success": false,
				"message": "缓存池正在启动重建，请稍后重试"}, http.StatusConflict)
			return
		}
		sendJSONResponse(w, map[string]any{"success": false,
			"message": err.Error()}, cachePoolErrorStatus(err))
		return
	}
	resp := cacheFSStatResponse{Pool: r.PathValue("name"), Disks: disks}
	resp.Summary.PrunedDirs = pool.Stats().EmptyDirsPruned
	for _, d := range disks {
		resp.Summary.Entries += d.Entries
		resp.Summary.Files += d.Files
		resp.Summary.Dirs += d.Dirs
		resp.Summary.EmptyDirs += d.EmptyDirs
		resp.Summary.AnchorEmptyDirs += d.AnchorEmptyDirs
		resp.Summary.StagingFiles += d.StagingFiles
		resp.Summary.OrphanFiles += d.OrphanFiles
		resp.Summary.MissingFiles += d.MissingFiles
		resp.Summary.Bytes += d.Bytes
	}
	sendJSONResponse(w, resp, http.StatusOK)
}

// countUnresolvedReasons 统计未解析条目的原因分布（空原因归入 "unresolved"）。
func countUnresolvedReasons(items []cacheUnresolvedEntry) map[string]int {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]int, len(items))
	for _, it := range items {
		reason := it.Reason
		if reason == "" {
			reason = "unresolved"
		}
		out[reason]++
	}
	return out
}
