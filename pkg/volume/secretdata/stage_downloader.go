// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// stage_downloader.go —— **窗口级缓存下载器**（2026-10-25 v2：blocklet 聚合窗口 + 动态前瞻；
// 2026-11-27 迁移 v3：磁盘落盘改由 `pkg/volume/cache` 的 **Part 条目**承担）。
//
// 背景（真机实测）：百度网盘账号级限速 ~7.8MB/s。整块串行下载有两个不足：
//   - 下载粒度是「整块」，读 target 段前必须等水位从块头推进到该段（200MB 块 ⇒
//     首窗命中要等整块前面的窗口顺序下载完）；
//   - 无法跳读（seek 到块中部要等水位追上）。
//
// 设计（用户裁定 2026-10-25；2026-11-27 收敛到缓存池）：
//   - **下载前先按 blocklet 密文边界聚合窗口**（planCacheWindows，见 stage_window.go）：
//     目标 4MiB/窗，窗口边界恒落在 blocklet 上（GCM 段不可分割，不切分 blocklet）；
//   - **每个窗口独立 Range 下载 + 独立缓存条目**：条目身份 = (卷, blob 相对路径, 窗口位点)
//     的 `cache.Part`（`pkg/volume/cache` 的唯一落盘实现）；读某个 blocklet ⇒ 只下它所属
//     窗口（跳读 O(窗口数)，不依赖顺序水位）；
//   - **动态前瞻**：根据读进度维护「未下载窗口数 ≥ lookAhead」。
//
// 语义边界（安全，与 v2 一致）：
//   - 只缓存密文窗口（池里不落明文）；读路径 GCM 认证 + 写侧窗口 checksum，篡改 fail-closed；
//   - 同一窗口同时只有一个下载者（inflight 去重）；sem 满排队不丢弃；
//   - 写/删文件后按 blob 对象失效（同时推进代际号，丢弃在途下载的迟到回填）；
//   - 无 RangeReader 能力回退整块 OpenRead 路径（零回归），并把整块按窗口切片回填池。
//
// **为什么不再是「自己的磁盘缓存」**：span/stage 两套私有实现（索引 + 清理 + 预算）已被
// 缓存池的 Part 条目取代（设计 §13）——落盘/淘汰/恢复/失效只有一份实现；本文件只剩
// 「窗口规划 + 前瞻调度 + 进程内 L1」这些与加密布局强相关的逻辑。
//
// **与目标卷缓存（CachedFS）的粒度关系**：本层窗口边界落在 blocklet 上（起点 ≈ 块头后
// 168B，不保证 4MiB 对齐）；目标卷缓存以 4MiB 对齐窗口落盘。为**避免同一批密文按两套粒度
// 重复存储**，装配层在「目标卷已开缓存」时**不注入本层池**（见 cmd/sproxy 的
// legacyWindowPoolName），读加速由 CachedFS 承担。代价是该路径下跨 4MiB 边界的块需要多一次
// Range 往返（尾段窗口，字节不放大），已在 pkg/volume/cache 的
// TestCachedFS_Cross4MiBBoundaryOverfetch 中锁定（裁决：接受，换取单份落盘）。

import (
	"context"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// stageDL 是窗口级缓存下载器（每 SecretdataFS 一份）。
//
// 落盘由 `pool`（`pkg/volume/cache`）承担：每个窗口是一条 **Part 条目**
// （`cache.EntryRef{Owner: <blob 首段>, Volume: <卷名>, Path: <blob 相对路径>, Part: {窗口位点}}`）。
// 卷名必须由装配层给出（`Options.VolumeName`）：它是条目身份的一部分，布局 v1 物理名以卷名为首段。
type stageDL struct {
	pool   *cache.Pool
	volume string
	fs     *SecretdataFS

	mu sync.Mutex
	// inflight 正在下载的窗口 key（同窗只一个下载者）。
	inflight map[string]struct{}
	// plan cache：rel|chunkIndex → 该块窗口规划（惰性计算一次）。
	plans map[string][]cacheWindow
	// ahead 是动态前瞻跟踪器（每文件一个；按读进度维护未下载窗口数 ≥ lookAhead）。
	ahead *lookAheadTracker
	// blobCache 是窗口密文内存 LRU（进程内 L1）：窗口密文首次从池读入时校验 checksum
	// （fail-closed），之后同窗口的重复读全内存命中（零磁盘 IO、零 sha256）。nil = 关闭。
	blobCache *windowBlobCache
	// sem 限制**并发窗口下载数**：网盘账号级限速 ~8MB/s；16 并发可在带宽内更快补足
	// 前瞻窗口（实测 8 并发时客户端读等窗口 ~8s/波；16 并发减半）。
	sem chan struct{}

	// epochMu 保护失效代际：惰性失效/整卷失效会推进代际，在途下载在回填前比对代际，
	// 避免「失效后迟到的回填」把旧密文写回池（旧实现靠删除 inflight 文件的 key 兜底）。
	epochMu   sync.Mutex
	blobEpoch map[string]uint64
	allEpoch  uint64
}

// newStageDL 构造窗口级缓存下载器；pool 为 nil / 卷名为空 / fs 为 nil 返回 nil（关闭，零回归）。
func newStageDL(pool *cache.Pool, volume string, fs *SecretdataFS) *stageDL {
	if pool == nil || volume == "" || fs == nil {
		return nil
	}
	return &stageDL{
		pool: pool, volume: volume, fs: fs,
		inflight:  map[string]struct{}{},
		plans:     map[string][]cacheWindow{},
		ahead:     newLookAheadTracker(defaultLookAheadConfig()),
		blobCache: newWindowBlobCache(0),
		sem:       make(chan struct{}, 16),
		blobEpoch: map[string]uint64{},
	}
}

// blobRel 返回分块 blob 的卷内相对路径（窗口条目的 Path）。
//
// 同一个 blob 可能被多个逻辑条目引用（复制/去重）⇒ 以 blob 为键可共享窗口缓存。
func (d *stageDL) blobRel(e *metaEntry, ci shardseal.ChunkInfo) string {
	return path.Join(d.fs.dataSeg(e), ci.FileName)
}

// stageWinKey 是窗口的**进程内逻辑键**（inflight 去重 / 内存 L1 用）：
// blob 相对路径 + 窗口位点（位点入键：不同规划下同区间也各自独立）。
func (d *stageDL) stageWinKey(blobRel string, w *cacheWindow) string {
	return fmt.Sprintf("%s|W%d|%d-%d", blobRel, w.Index, w.EncStart, w.EncEnd)
}

// partRef 返回窗口在缓存池中的**条目身份**（Part = 窗口在 blob 内的密文位点）。
func (d *stageDL) partRef(blobRel string, w *cacheWindow) cache.EntryRef {
	win := cache.Part{Window: w.Index, Off: w.EncStart, End: w.EncEnd}
	return cache.EntryRef{Owner: ownerSegment(blobRel), Volume: d.volume, Path: blobRel, Part: &win}
}

// ownerSegment 返回路径首段（缓存条目身份的 owner 维度；与缓存池重建的归属规则同一口径）。
func ownerSegment(rel string) string {
	if before, _, ok := strings.Cut(rel, "/"); ok {
		return before
	}
	return rel
}

// planFor 返回块的窗口规划：**优先用写侧确定性窗口（ci.Windows）**（2026-10-25 用户设计：
// 首位相连 + salt 入首窗 + 每窗 checksum）；旧 meta 无 Windows ⇒ 动态规划兜底（零回归）。
func (d *stageDL) planFor(e *metaEntry, ci shardseal.ChunkInfo) []cacheWindow {
	if d == nil {
		return nil
	}
	planKey := e.dirSeg + "|" + e.metaName + "|" + fmt.Sprintf("%d", ci.Index)
	d.mu.Lock()
	if w, ok := d.plans[planKey]; ok {
		d.mu.Unlock()
		return w
	}
	var w []cacheWindow
	if len(ci.Windows) > 0 {
		w = cacheWindowsFromMeta(ci)
	} else {
		w = planCacheWindows(ci, stageWindowTargetBytes)
	}
	if w == nil {
		w = []cacheWindow{}
	}
	d.plans[planKey] = w
	d.mu.Unlock()
	return w
}

// winBlob 是一个就绪窗口的密文与其需解密的 blocklet 下标。
type winBlob struct {
	Win   *cacheWindow
	Data  []byte
	Blets []int
}

// epochSnapshot 是在途下载开始时的失效代际（回填前比对）。
type epochSnapshot struct {
	blob uint64
	all  uint64
}

// captureEpoch 记录 blob 当前的失效代际。
func (d *stageDL) captureEpoch(blobRel string) epochSnapshot {
	d.epochMu.Lock()
	defer d.epochMu.Unlock()
	return epochSnapshot{blob: d.blobEpoch[blobRel], all: d.allEpoch}
}

// staleEpoch 报告在途下载期间是否发生过失效（是 ⇒ 丢弃本次回填）。
func (d *stageDL) staleEpoch(blobRel string, snap epochSnapshot) bool {
	d.epochMu.Lock()
	defer d.epochMu.Unlock()
	return d.blobEpoch[blobRel] != snap.blob || d.allEpoch != snap.all
}

// maxBlobEpochEntries 是失效代际表的软上限：长驻进程大量删文件时避免无界增长。
// 超限即清空表并推进整卷代际（在途回填全部作废，只影响「这一次是否回填」）。
const maxBlobEpochEntries = 4096

// bumpBlobEpoch 推进（或建立）blob 的失效代际（需在失效发生时调用）。
func (d *stageDL) bumpBlobEpoch(blobRel string) {
	d.epochMu.Lock()
	if len(d.blobEpoch) >= maxBlobEpochEntries {
		d.blobEpoch = map[string]uint64{}
		d.allEpoch++
	}
	d.blobEpoch[blobRel]++
	d.epochMu.Unlock()
}

// windowReady 判定窗口条目齐备（存在且大小 == 窗口密文长）。
func (d *stageDL) windowReady(blobRel string, w *cacheWindow) bool {
	if d == nil {
		return false
	}
	e, ok := d.pool.Lookup(d.partRef(blobRel, w))
	if !ok {
		return false
	}
	return e.Size == w.EncEnd-w.EncStart
}

// readWindows 读取 [offset,end) 相交 blocklet 的**窗口并集**的密文（独立窗口缓存读取）。
// 返回 (就绪窗口列表, ok)：
//   - 全部窗口就绪 ⇒ ok=true；
//   - 任一窗口未就绪 ⇒ ok=false（调用方回源），并触发下载（含前瞻调度）。
func (d *stageDL) readWindows(ctx context.Context, o chunkRangeOpts, offset, end int64) ([]winBlob, bool) {
	if d == nil {
		return nil, false
	}
	wins := d.planFor(o.e, o.ci)
	if len(wins) == 0 {
		return nil, false
	}
	blobRel := d.blobRel(o.e, o.ci)
	need, blets := windowsForRange(wins, o.ci.Blocklets, offset, end)
	if len(need) == 0 {
		return nil, true
	}
	// 记录读进度（推进前瞻水位）——已读窗口 = 相交窗口的块内序号最大值。
	// 前瞻调度：读水位 + lookAhead 范围内的未下载窗口入队（维持缓冲）。
	d.advanceAhead(o, blobRel, need)
	// 触发未就绪窗下载（含前瞻调度）。
	for _, w := range need {
		if !d.windowReady(blobRel, w) {
			d.ensureWindowDownload(o.e, blobRel, o.ci, w)
		}
	}
	// 有界等待目标窗全部就绪（超时 ⇒ 回源）。
	if !d.waitWindowsReady(o.e, blobRel, o.ci, need) {
		return nil, false
	}
	out := make([]winBlob, 0, len(need))
	for i, w := range need {
		seg, ok := d.readWindowData(blobRel, w)
		if !ok {
			return nil, false
		}
		out = append(out, winBlob{Win: w, Data: seg, Blets: blets[i]})
	}
	return out, true
}

// readWindowData 读取窗口密文：优先内存 L1（命中零磁盘零 sha256），未命中读池条目
// + checksum 校验后回填内存（fail-closed：校验失败按对象失效并回源）。
func (d *stageDL) readWindowData(blobRel string, w *cacheWindow) ([]byte, bool) {
	key := d.stageWinKey(blobRel, w)
	if d.blobCache != nil {
		if seg, ok := d.blobCache.Get(key); ok {
			return seg, true
		}
	}
	rc, ok := d.pool.OpenEntry(d.partRef(blobRel, w))
	if !ok {
		return nil, false
	}
	seg, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil || int64(len(seg)) != w.EncEnd-w.EncStart {
		return nil, false
	}
	// 写侧 checksum 存在时校验（fail-closed：缓存被篡改 ⇒ 失效该对象回源重新拉取）。
	if w.Checksum != "" && shardseal.VerifyWindowChecksum(
		shardseal.WindowInfo{Index: w.Index, EncOffset: w.EncStart, EncSize: w.EncEnd - w.EncStart, Checksum: w.Checksum},
		seg) != nil {
		d.invalidateBlob(blobRel)
		return nil, false
	}
	if d.blobCache != nil {
		d.blobCache.Put(key, seg)
	}
	return seg, true
}

// readWindowsReadyOnly 读取 [offset,end) 相交 blocklet 的窗口密文——**只查已就绪缓存**
// （不触发下载、不等待；供整流路径热命中用）。全部窗口已就绪 ⇒ 返回；否则 false。
func (d *stageDL) readWindowsReadyOnly(o chunkRangeOpts, offset, end int64) ([]winBlob, bool) {
	if d == nil {
		return nil, false
	}
	wins := d.planFor(o.e, o.ci)
	if len(wins) == 0 {
		return nil, false
	}
	blobRel := d.blobRel(o.e, o.ci)
	need, blets := windowsForRange(wins, o.ci.Blocklets, offset, end)
	if len(need) == 0 {
		return nil, true
	}
	out := make([]winBlob, 0, len(need))
	for i, w := range need {
		// readWindowData 只读内存 L1 / 池条目（不触发下载）⇒ 这里就是「ready-only」语义，
		// 且内存命中不必再查池（进程内 L1 优先，零 Lookup/零磁盘）。
		seg, ok := d.readWindowData(blobRel, w)
		if !ok {
			return nil, false
		}
		out = append(out, winBlob{Win: w, Data: seg, Blets: blets[i]})
	}
	return out, true
}

// advanceAhead 记录读进度并触发前瞻入队（读水位 + lookAhead 范围内未下载窗口）。
func (d *stageDL) advanceAhead(o chunkRangeOpts, blobRel string, need []*cacheWindow) {
	if d.ahead == nil || len(need) == 0 {
		return
	}
	maxIdx := 0
	for _, w := range need {
		if w.Index > maxIdx {
			maxIdx = w.Index
		}
	}
	wins := d.planFor(o.e, o.ci)
	d.ahead.setTotalWindows(len(wins))
	for _, idx := range d.ahead.noteRead(maxIdx) {
		if idx < 0 || idx >= len(wins) {
			continue
		}
		w := &wins[idx]
		if !d.windowReady(blobRel, w) {
			d.ensureWindowDownload(o.e, blobRel, o.ci, w)
		}
	}
}

// waitWindowsReady 有界等待目标窗口全部就绪。
// **2026-10-25 修复**：等待窗口由 stageWinReadyWait(2s) 提高到下载一窗的实际耗时上界
// （网盘账号限速 ~8MB/s，4MiB 窗 ≈ 0.5s；8 并发摊薄最坏 ~4s；取 30s 保证窗口下载
// 完成后**不因短超时回源整流**——整流与窗口缓存双轨会重复拉 + 排队（实测 2min 卡死）。
// 读仍不无限阻塞：极端失败（下载失败/无带宽）超时后回源。
// syncFetchMissing 是等待超时后的补救：**同步下载**缺失窗口（不占 sem）。
//
// **2026-10-25 实测根因**：冷启动是读驱动的（lookAhead 16 窗），**末尾块**窗口可能未下载
// 完就结束读取 ⇒ 池里缺该块窗口。热路径首次读到它们时：后台 goroutine 已触发但在 sem(16)
// 队尾排队（冷启动刚结束仍在补下）⇒ 等满探测预算后回源**整流**（写 spanCache，不回填
// 窗口缓存）⇒ 下次再读仍缺。因此读路径超时后**直接同步下载**（不抢 sem：读路径优先级高于
// 后台预取，不能排在同一条队尾）。
func (d *stageDL) syncFetchMissing(e *metaEntry, blobRel string, ci shardseal.ChunkInfo, need []*cacheWindow) bool {
	done := false
	for _, w := range need {
		if d.windowReady(blobRel, w) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		err := d.downloadWindow(ctx, e, blobRel, ci, w)
		cancel()
		if err == nil {
			done = true
		}
	}
	return done
}

func (d *stageDL) waitWindowsReady(e *metaEntry, blobRel string, ci shardseal.ChunkInfo, need []*cacheWindow) bool {
	// **分场景等待策略（2026-10-25 实测收敛）**：
	//   - 窗口已在下载（inflight）⇒ 说明读驱动/预取已触发，只是带宽排队 ⇒ 耐心等；
	//   - 窗口无人下载（无 inflight）⇒ 后台 goroutine 可能停滞/卡死 ⇒ **同步补救**
	//     直接下载（绕过 sem 队尾，读路径优先），成功即用。
	deadline := time.Now().Add(10 * time.Second)
	for {
		allReady := true
		for _, w := range need {
			if !d.windowReady(blobRel, w) {
				allReady = false
				break
			}
		}
		if allReady {
			return true
		}
		// 无 inflight 下载的缺失窗口 ⇒ 同步补救（不等满预算，立即直下）。
		if !d.hasInflightFor(blobRel, need) {
			return d.syncFetchMissing(e, blobRel, ci, need)
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// hasInflightFor 报告 need 窗口是否仍有活跃后台下载（任一在 inflight 即 true）。
func (d *stageDL) hasInflightFor(blobRel string, need []*cacheWindow) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, w := range need {
		if _, ok := d.inflight[d.stageWinKey(blobRel, w)]; ok {
			return true
		}
	}
	return false
}

// ensureWindowDownload 触发窗口下载（未 inflight 才起；已就绪忽略）。
//
// **2026-10-25 实测回归修正**：一度试过「首次触达整文件全部窗口入队」，实测更慢
// （2 分钟只 18 chunk、35s/chunk）：512 个窗口全入队 ⇒ 队尾的「当前读窗口」要等
// 前面几百窗排完。正确做法是**读驱动滑窗**：当前读窗口立即下 + 前瞻只补 lookAhead 个。
func (d *stageDL) ensureWindowDownload(e *metaEntry, blobRel string, ci shardseal.ChunkInfo, w *cacheWindow) {
	d.startWindowDownload(e, blobRel, ci, w)
}

// startWindowDownload 触发单窗口下载（未 inflight 才起；已就绪忽略）。
func (d *stageDL) startWindowDownload(e *metaEntry, blobRel string, ci shardseal.ChunkInfo, w *cacheWindow) {
	key := d.stageWinKey(blobRel, w)
	d.mu.Lock()
	if _, running := d.inflight[key]; running {
		d.mu.Unlock()
		return
	}
	if d.windowReady(blobRel, w) {
		d.mu.Unlock()
		return
	}
	d.inflight[key] = struct{}{}
	d.mu.Unlock()
	go d.runWindowDownload(e, blobRel, ci, w, key)
}

// runWindowDownload 窗口下载执行体：sem 排队（阻塞不丢弃）→ 单窗 Range 下载。
func (d *stageDL) runWindowDownload(e *metaEntry, blobRel string, ci shardseal.ChunkInfo, w *cacheWindow, key string) {
	defer func() {
		d.mu.Lock()
		delete(d.inflight, key)
		d.mu.Unlock()
	}()
	select {
	case d.sem <- struct{}{}:
		defer func() { <-d.sem }()
	case <-time.After(5 * time.Minute):
		return
	}
	// **ctx 超时（2026-10-25 性能修复）**：旧 context.Background() 无超时 ⇒ GetRange
	// 遇 dlink 失效/网络静默阻塞时永不返回 ⇒ inflight 永不清 ⇒ 后续读到该窗口一直等
	// waitWindowsReady 硬超时（实测热路径 2 个 31-32s outlier，占总耗时 74%）。
	// 加 60s 上界：卡死自愈（inflight 释放），配合 waitWindowsReady 快速回源。
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_ = d.downloadWindow(ctx, e, blobRel, ci, w)
}

// downloadWindow 单窗独立下载：底层 OpenRangeRead 拉 [EncStart, EncEnd) 密文 → 写入池 Part 条目。
func (d *stageDL) downloadWindow(ctx context.Context, e *metaEntry, blobRel string, ci shardseal.ChunkInfo, w *cacheWindow) error {
	snap := d.captureEpoch(blobRel)
	rr := syncpkg.AssertRangeReader(d.fs.inner)
	if rr == nil {
		// 底层无 RangeReader：回退旧整块 OpenRead（本地/无直链场景零回归），并按窗口切片回填。
		return d.downloadWholeFallback(ctx, e, blobRel, ci, snap)
	}
	seg, ok, rerr := syncpkg.RangeReadAll(rr, ctx, blobRel, w.EncStart, w.EncEnd-w.EncStart)
	if rerr != nil {
		return rerr
	}
	if !ok {
		return syncpkg.ErrUnsupported
	}
	if int64(len(seg)) != w.EncEnd-w.EncStart {
		return fmt.Errorf("secretdata: 窗口 %s 长度 %d 与规划 %d 不符", d.stageWinKey(blobRel, w), len(seg), w.EncEnd-w.EncStart)
	}
	d.writeWindow(blobRel, w, snap, seg)
	return nil
}

// downloadWholeFallback 底层无 RangeReader 时的整块回退（旧行为，零回归）：整块读入后
// 按规划窗口切片分别写入池（与逐窗下载的落盘形态一致，后续读仍能命中）。
func (d *stageDL) downloadWholeFallback(ctx context.Context, e *metaEntry, blobRel string, ci shardseal.ChunkInfo, snap epochSnapshot) error {
	rc, err := d.fs.inner.OpenRead(ctx, blobRel)
	if err != nil {
		return err
	}
	defer rc.Close()
	blob, rerr := io.ReadAll(rc)
	if rerr != nil {
		return rerr
	}
	for _, w := range d.planFor(e, ci) {
		if w.EncEnd > int64(len(blob)) || w.EncStart < 0 || w.EncEnd <= w.EncStart {
			continue
		}
		d.writeWindow(blobRel, &w, snap, blob[w.EncStart:w.EncEnd])
	}
	return nil
}

// writeWindow 把窗口密文写入池（Part 条目，commit clean）。任何失败都 fail-open：
// 缓存是加速层，本次只是「没有回填」，读路径已经拿到数据。在途期间发生过失效则丢弃。
func (d *stageDL) writeWindow(blobRel string, w *cacheWindow, snap epochSnapshot, data []byte) {
	if d.staleEpoch(blobRel, snap) {
		return
	}
	ref := d.partRef(blobRel, w)
	h, err := d.pool.BeginWrite(ref, int64(len(data)))
	if err != nil {
		return
	}
	if _, werr := h.Write(data); werr != nil {
		h.Abort()
		return
	}
	// Commit 失败时数据可能已转正（启动重建以 unverified 兜底），Abort 幂等。
	_ = h.Commit(int64(len(data)), cache.StateClean)
	// 回填期间发生失效（写/删/RefreshIndex）⇒ 立即再失效一次，避免「失效后迟到的回填」
	// 把旧密文留在池里（代际检查与 Commit 之间的窄窗口由此收窄）。
	if d.staleEpoch(blobRel, snap) {
		d.invalidateBlob(blobRel)
		return
	}
	if d.blobCache != nil {
		d.blobCache.Put(d.stageWinKey(blobRel, w), data)
	}
}

// invalidate 失效该文件全部块/窗口缓存（写/删后调用）。
//
// 精确失效按 chunk blob 逐个对象进行；**meta 未加载**（L1b 淘汰后删/改名路径可能拿不到
// chunk 列表）时退化为**容器前缀失效**（多失效同容器其它文件的窗口，只多几次回源，安全）。
func (d *stageDL) invalidate(e *metaEntry) {
	if d == nil || e == nil {
		return
	}
	if e.meta != nil && len(e.meta.Chunks) > 0 {
		for _, ci := range e.meta.Chunks {
			d.invalidateBlob(d.blobRel(e, ci))
		}
		return
	}
	dir := d.fs.dataSeg(e)
	if dir == "" {
		return
	}
	// 容器前缀失效：路径段边界匹配（blob 路径 = <容器>/<blob 名>）。
	d.epochMu.Lock()
	d.allEpoch++ // 丢弃在途回填（无法逐 blob 校验，保守）
	d.epochMu.Unlock()
	_ = d.pool.InvalidatePrefix(d.volume, dir)
	if d.blobCache != nil {
		d.blobCache.InvalidatePrefix(dir + "/")
	}
}

// invalidateBlob 精确失效一个 blob 的全部窗口条目（并推进代际，丢弃在途回填）。
func (d *stageDL) invalidateBlob(blobRel string) {
	d.bumpBlobEpoch(blobRel)
	_, _ = d.pool.InvalidateObject(d.volume, blobRel)
	if d.blobCache != nil {
		d.blobCache.InvalidatePrefix(blobRel + "|")
	}
}

// invalidateAll 清空本卷在池中的全部窗口条目（RefreshIndex 前调用——索引重建使旧键失效）。
func (d *stageDL) invalidateAll() {
	if d == nil {
		return
	}
	d.epochMu.Lock()
	d.allEpoch++
	d.epochMu.Unlock()
	_ = d.pool.InvalidatePrefix(d.volume, "")
	if d.blobCache != nil {
		d.blobCache.Clear()
	}
}

// close 关闭（池由装配层所有，本层不关闭它）。
func (d *stageDL) close() error { return nil }
