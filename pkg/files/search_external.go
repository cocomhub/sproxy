// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// search_external.go 实现**外部卷的搜索**（设计 docs/archive/2026-10-30-derived-state-projection.md D4 定案）：
// 用户裁定「基于缓存能力提供全卷缓存实现搜索，支持对有权限访问的所有卷搜索并聚合结果」。
//
// 数据源与缓存：
//   - 本地卷：`searchIndex`（内存增量索引，O(条目数) 内存遍历）；
//   - 外部卷：`VolumeViewLister.ListDirView` —— 装配层的**唯一目录列举入口**，其视图链含
//     `volumestate.CacheFS`（TTL=0 永不过期 + 写穿/显式 refresh）⇒ 首次遍历付出远端成本，
//     之后命中内存缓存；`volume refresh` 可强制感知进程外改动。
//
// 上限（必须，避免远端大桶拖死请求/内存爆）：
//   - 深度 `searchExternalMaxDepth`；
//   - 单请求总条目预算 `searchExternalMaxEntries`（跨全部外部卷共享）；
//   - 超时 `searchExternalTimeout`（ctx 派生；客户端断开亦取消）。
//
// 失败隔离：单卷/单目录列举失败 ⇒ Warn + 跳过（不使整体搜索失败）；本地卷结果不受影响。
// 权限：只遍历 `volume.AllowedVolumes`（ACL 视图）∩ 可选 `?volume=` 过滤。

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume"
)

const (
	searchExternalMaxDepth   = 16
	searchExternalMaxEntries = 50000
	searchExternalTimeout    = 10 * time.Second
	// searchExternalVolumeTimeout 是**单卷**遍历上限：全卷搜索并行遍历时，慢卷不应
	// 独占全局 10s（真机 mydisk 远端遍历触顶使 ALL 搜索恒 10s；--volume baidu 已 21ms）。
	// 超限仅标 truncated 并保留其它卷结果；需要完整慢卷结果时用 --volume 指定该卷。
	searchExternalVolumeTimeout = 3 * time.Second
	// searchExternalVolumeTimeoutMax 是显式 volume_timeout 的上限，防单请求无界等待。
	searchExternalVolumeTimeoutMax = 30 * time.Second
)

// searchWalkWorkers 是**单卷内**目录遍历的并发上限：远端 ListDir 是主要延迟，
// 4 路足以把串行 DFS 的下探延迟压下来，又不易触发网盘限流。
const searchWalkWorkers = 4

// volumeAllLister 是搜索的**索引直读**可选能力（装配层 filesVolumeSet 实现）：
// 支持时直接返回卷用户视图内全部条目，免逐目录远端列举；unsupported ⇒ 回落目录遍历。
type volumeAllLister interface {
	ListAllView(ctx context.Context, volName, owner string) ([]ExternalEntry, bool, error)
}

// searchExternalVolumes 遍历 owner 可见的**外部卷**（`HasLocalRoot=false`），按 base name
// 子串匹配（不区分大小写）返回聚合结果；目录条目只记一次（Volume 空）。
//
// `seenDirs` 由调用方预填**本地卷**的目录命中项 ⇒ 跨本地/外部卷的目录去重与 List 语义一致。
// 返回 (hits, truncated)：truncated=true 表示**遍历预算/超时**导致结果被截断（调用方必须
// 把它透出给客户端——否则用户以为「就这些结果」）。
func (s *Service) searchExternalVolumes(ctx context.Context, lister VolumeViewLister,
	owner, volFilter, qLower string, seenDirs map[string]bool, volumeTimeout time.Duration,
) ([]FileInfo, bool) {
	vs := s.rt.volSet()
	if vs == nil || lister == nil {
		return nil, false
	}
	candidates := s.externalVolumeCandidates(vs, owner, volFilter)
	if len(candidates) == 0 {
		return nil, false
	}
	if volumeTimeout <= 0 {
		volumeTimeout = searchExternalVolumeTimeout
	} else if volumeTimeout > searchExternalVolumeTimeoutMax {
		volumeTimeout = searchExternalVolumeTimeoutMax
	}
	ctx, cancel := context.WithTimeout(ctx, externalSearchTotalTimeout(volumeTimeout))
	defer cancel()
	hits := s.collectExternalHits(ctx, lister, owner, qLower, candidates, seenDirs, volumeTimeout)
	if hits.truncated {
		s.rt.logger().Warn("外部卷搜索达到上限，结果被截断",
			"owner", normalizeOwner(owner), "entries", hits.used, "max_entries", searchExternalMaxEntries)
	}
	return hits.files, hits.truncated
}

// externalSearchTotalTimeout 计算全请求超时：显式单卷 timeout 大于默认全局 10s 时，
// 全局上限必须同步放宽，否则 `--timeout=30s` 仍会在 10s 被截断（P2 实测逻辑缺陷）。
func externalSearchTotalTimeout(volumeTimeout time.Duration) time.Duration {
	if volumeTimeout > searchExternalTimeout {
		return volumeTimeout
	}
	return searchExternalTimeout
}

// externalVolumeCandidates 返回本次搜索要遍历的**外部卷**（ACL 视图 ∩ 可选 ?volume= 过滤，
// 并排除本地卷——本地卷由 searchIndex 覆盖）。
func (s *Service) externalVolumeCandidates(vs VolumeSet, owner, volFilter string) []volume.Volume {
	vols := volume.AllowedVolumes(vs.All(), owner)
	if volFilter != "" {
		v, ok := s.volByName(owner, volFilter)
		if !ok || !v.Authorize(owner) {
			return nil
		}
		vols = []volume.Volume{v}
	}
	out := make([]volume.Volume, 0, len(vols))
	for _, v := range vols {
		if s.volHasLocalRoot(v.Owner, v.Name) {
			continue // 本地卷由 searchIndex 覆盖
		}
		out = append(out, v)
	}
	return out
}

// volumeHits 是单卷遍历结果（并行任务的产出单元）。
type volumeHits struct {
	files     []FileInfo
	used      int
	truncated bool
}

// externalHits 是合并后的最终结果（files 已按全局预算截断）。
type externalHits struct {
	files     []FileInfo
	used      int
	truncated bool
}

// collectExternalHits **并行**遍历各外部卷并串行合并。
//
// 为什么可以并行：卷之间互相独立（各自的目录树与列举调用），这是唯一无共享递归状态的
// 并行点；每卷用自己的 `searchBudget` 与 `seenDirs` 副本，因此 `walkVolumeView` 的串行
// 语义完全不变（零行为差异）。并发上限复用 `listVolumeConcurrency`（与 list 路径 P0.2 同口径）。
func (s *Service) collectExternalHits(ctx context.Context, lister VolumeViewLister,
	owner, qLower string, vols []volume.Volume, seenDirs map[string]bool, volumeTimeout time.Duration,
) externalHits {
	results := make([]volumeHits, len(vols))
	var wg sync.WaitGroup
	sem := make(chan struct{}, listVolumeConcurrency)
	for i, v := range vols {
		wg.Go(func() {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return // 超时/取消：留空结果
			}
			defer func() { <-sem }()
			results[i] = s.walkOneVolume(ctx, lister, v.Name, owner, qLower, seenDirs, volumeTimeout)
		})
	}
	wg.Wait()
	return mergeVolumeHits(results, seenDirs)
}

// walkOneVolume 遍历单个外部卷（独立 seen 副本；固定 worker 并发下探）。
func (s *Service) walkOneVolume(ctx context.Context, lister VolumeViewLister,
	vol, owner, qLower string, seenDirs map[string]bool, volumeTimeout time.Duration,
) volumeHits {
	vctx, cancel := context.WithTimeout(ctx, volumeTimeout)
	defer cancel()
	seen := make(map[string]bool, len(seenDirs))
	for k := range seenDirs {
		seen[k] = true
	}
	w := &volumeWalk{
		svc: s, lister: lister, vol: vol, owner: owner, qLower: qLower, seen: seen,
	}
	if all, ok := lister.(volumeAllLister); ok {
		entries, supported, aerr := all.ListAllView(vctx, vol, owner)
		if supported && aerr == nil {
			return w.allEntriesHits(entries)
		}
		if supported && aerr != nil {
			s.logVolumeViewError(vol, "", aerr)
		}
	}
	q := newWalkQueue()
	// 必须先投递根任务再启动 worker：否则 worker 可能在 push 之前看到 outstanding==0
	// 直接退出，根任务无人消费 ⇒ 只能等超时（并发调度竞态，真机 10s 上限掩盖）。
	q.push(walkTask{dir: "", depth: 0})
	var wg sync.WaitGroup
	for range searchWalkWorkers {
		wg.Go(func() {
			w.worker(vctx, q)
		})
	}
	completed := false
	select {
	case <-q.done:
		completed = true
	case <-vctx.Done():
	}
	wg.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	// 只有「队列未跑完就超时」才算截断；跑完后 worker 的退出延迟不算（否则完整结果被误标
	// truncated，客户端会以为"还有更多"）。
	if !completed && errors.Is(vctx.Err(), context.DeadlineExceeded) {
		w.truncated = true
	}
	return volumeHits{files: w.out, used: w.used, truncated: w.truncated}
}

type walkTask struct {
	dir   string
	depth int
}

// volumeWalk 是单卷遍历的共享状态（pending 队列 + 固定 worker；out/seen/预算由 mu 保护）。
type volumeWalk struct {
	svc    *Service
	lister VolumeViewLister
	vol    string
	owner  string
	qLower string

	mu        sync.Mutex
	seen      map[string]bool
	out       []FileInfo
	used      int
	truncated bool
}

func (w *volumeWalk) worker(ctx context.Context, q *walkQueue) {
	for {
		t, ok := q.pop(ctx)
		if !ok {
			return
		}
		w.process(ctx, t, q)
		q.finish()
	}
}

func (w *volumeWalk) process(ctx context.Context, t walkTask, q *walkQueue) {
	if ctx.Err() != nil {
		return
	}
	if t.depth > searchExternalMaxDepth {
		w.markTruncated()
		return
	}
	entries, supported, err := w.lister.ListDirView(ctx, w.vol, w.owner, t.dir)
	if !supported {
		return
	}
	if err != nil {
		w.svc.logVolumeViewError(w.vol, t.dir, err)
		return
	}
	for _, e := range entries {
		if !w.take() {
			return
		}
		w.mu.Lock()
		isDir := w.svc.collectViewHit(w.vol, t.dir, w.qLower, e, w.seen, &w.out)
		w.mu.Unlock()
		if !isDir {
			continue
		}
		if t.depth >= searchExternalMaxDepth {
			w.markTruncated()
			continue
		}
		q.push(walkTask{dir: joinViewRel(t.dir, e.Name), depth: t.depth + 1})
	}
}

// allEntriesHits 把索引直读的全部条目转换为搜索命中（复用同一预算与深度语义）。
func (w *volumeWalk) allEntriesHits(entries []ExternalEntry) volumeHits {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range entries {
		if !w.takeLocked() {
			break
		}
		w.addAllEntryLocked(e)
	}
	return volumeHits{files: w.out, used: w.used, truncated: w.truncated}
}

// addAllEntryLocked 处理一条索引直读条目（调用方持 w.mu）。
func (w *volumeWalk) addAllEntryLocked(e ExternalEntry) {
	rel := e.Path
	if rel == "" {
		rel = e.Name
	}
	if rel == "" {
		return
	}
	if strings.Count(rel, "/") > searchExternalMaxDepth {
		w.truncated = true
		return
	}
	if !strings.Contains(strings.ToLower(e.Name), w.qLower) {
		return
	}
	if e.IsDir {
		if !w.seen[rel] {
			w.seen[rel] = true
			w.out = append(w.out, FileInfo{Name: rel, IsDir: true})
		}
		return
	}
	w.out = append(w.out, FileInfo{Name: rel, Size: e.Size, ModTime: e.MTime, Volume: w.vol, Checksum: e.Checksum})
}

// walkQueue 是单卷遍历的任务队列（固定 worker 消费；无 sync.Cond）。
type walkQueue struct {
	mu          sync.Mutex
	items       []walkTask
	outstanding int
	closed      bool
	done        chan struct{}
	wake        chan struct{}
}

func newWalkQueue() *walkQueue {
	return &walkQueue{done: make(chan struct{}), wake: make(chan struct{}, 1)}
}

func (q *walkQueue) push(t walkTask) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.items = append(q.items, t)
	q.outstanding++
	q.mu.Unlock()
	q.signal()
}

func (q *walkQueue) pop(ctx context.Context) (walkTask, bool) {
	for {
		q.mu.Lock()
		if n := len(q.items); n > 0 {
			t := q.items[n-1]
			q.items = q.items[:n-1]
			q.mu.Unlock()
			return t, true
		}
		if q.outstanding == 0 {
			q.mu.Unlock()
			return walkTask{}, false
		}
		q.mu.Unlock()
		select {
		case <-q.wake:
		case <-q.done:
			// 队列已结束（outstanding 归零）：**立即退出**。
			// 缺这一路会让空转的 worker 一直等到 ctx 超时（见 walkOneVolume 注释）⇒ 每次搜索
			// 固定 3s、且把"已读完整卷"误标成 truncated（真机/CI 实测回归）。
			return walkTask{}, false
		case <-ctx.Done():
			return walkTask{}, false
		}
	}
}

func (q *walkQueue) finish() {
	q.mu.Lock()
	q.outstanding--
	if q.outstanding == 0 && !q.closed {
		q.closed = true
		close(q.done)
	}
	q.mu.Unlock()
	q.signal()
}

func (q *walkQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (w *volumeWalk) take() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.takeLocked()
}

// takeLocked 是 take 的无锁版本（调用方持 w.mu）。
func (w *volumeWalk) takeLocked() bool {
	if w.used >= searchExternalMaxEntries {
		w.truncated = true
		return false
	}
	w.used++
	return true
}

func (w *volumeWalk) markTruncated() {
	w.mu.Lock()
	w.truncated = true
	w.mu.Unlock()
}

// mergeVolumeHits 按卷顺序**串行**合并（确定性：目录去重先到先得），并对条目做**全局**
// 预算截断（各卷预算独立，合并后才真正受 searchExternalMaxEntries 约束）。
func mergeVolumeHits(results []volumeHits, seenDirs map[string]bool) externalHits {
	var out externalHits
	for _, r := range results {
		// 即使前一卷截断（含单卷 3s 超时）也要继续合并其它卷：慢卷不得吞掉快卷结果。
		// 全局条目预算仍由 mergeOneVolumeHits 的 out.used 检查兜住。
		mergeOneVolumeHits(&out, r, seenDirs)
		if r.truncated {
			out.truncated = true
		}
	}
	return out
}

// mergeOneVolumeHits 把单卷结果并入 out（目录按全路径去重；触达全局预算即置 truncated）。
func mergeOneVolumeHits(out *externalHits, r volumeHits, seenDirs map[string]bool) {
	for _, f := range r.files {
		if out.used >= searchExternalMaxEntries {
			out.truncated = true
			return
		}
		if f.IsDir {
			if seenDirs[f.Name] {
				continue
			}
			seenDirs[f.Name] = true
		}
		out.used++
		out.files = append(out.files, f)
	}
}

// collectViewHit 处理单个视图条目：命中则入结果；返回「是否是可下探的目录」。
// 目录**无论是否命中**都要下探（子项可能命中）；在途临时文件不参与（也不下探）。
func (s *Service) collectViewHit(vol, dir, qLower string, e ExternalEntry,
	seenDirs map[string]bool, out *[]FileInfo,
) bool {
	if IsInflightTempName(e.Name) {
		return false
	}
	rel := joinViewRel(dir, e.Name)
	if strings.Contains(strings.ToLower(e.Name), qLower) {
		if e.IsDir {
			if !seenDirs[rel] {
				seenDirs[rel] = true
				*out = append(*out, FileInfo{Name: rel, IsDir: true})
			}
		} else {
			*out = append(*out, FileInfo{Name: rel, Size: e.Size, ModTime: e.MTime, Volume: vol, Checksum: e.Checksum})
		}
	}
	return e.IsDir
}

// joinViewRel 拼接视图相对路径（dir 空 ⇒ 条目自身名）。
func joinViewRel(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// logVolumeViewError 记录目录列举失败（不存在/取消/超时属正常，不告警）。
func (s *Service) logVolumeViewError(vol, dir string, err error) {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	s.rt.logger().Warn("外部卷搜索列举失败（跳过该目录）", "volume", vol, "dir", dir, "error", err)
}

// sortSearchResults 统一搜索结果的排序（目录在前 → name asc → volume asc），与
// `searchIndex.search` 的既有排序口径一致（合并外部卷结果后需重排）。
func sortSearchResults(results []FileInfo) {
	sort.Slice(results, func(i, j int) bool {
		a, b := results[i], results[j]
		if a.IsDir != b.IsDir {
			return a.IsDir
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Volume < b.Volume
	})
}
