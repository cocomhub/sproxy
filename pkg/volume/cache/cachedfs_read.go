// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 整文件与区间读路径（openRemote/local、openRange、loadRangeChunk、fetchSegment）（cachedfs.go 拆分，2026-12，纯搬移）。
package cache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	stdfs "io/fs"
	"log/slog"
	"math"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// openRemoteWhole 未命中时回源：先取远端大小（策略体积规则 + 写事务预留都用它），
// 再在单飞名额内二次查本地（可能与前一读者刚提交的条目竞争）。
func (c *CachedFS) openRemoteWhole(ctx context.Context, p string, ref EntryRef) (io.ReadCloser, error) {
	pool := c.currentPool()
	if pool == nil || !c.enabled.Load() {
		return c.inner.OpenRead(ctx, p)
	}
	remoteSize, ok := c.remoteFileSize(ctx, p)
	if !ok {
		slog.Debug("cache: 整文件远端大小不可判定（fail-open 直读）", "volume", c.opts.Volume, "path", p, "private", c.opts.Entry.Private)
		c.recordMiss()
		return c.inner.OpenRead(ctx, p)
	}
	if !c.cacheable(ref, remoteSize) {
		d := c.decisionFor(ref, remoteSize)
		slog.Debug("cache: 整文件策略判定不缓存", "volume", c.opts.Volume, "path", p,
			"size", remoteSize, "reason", d.Reason, "private", c.opts.Entry.Private)
		return c.inner.OpenRead(ctx, p)
	}
	// 单飞：同一文件同一时刻只有一个读者回源，其余排队后重新查本地（命中即用）。
	unlock := c.flights.enter(ctx, c.flightKey(ref))
	if rc, hit := c.openLocalWhole(ref); hit {
		unlock()
		return rc, nil
	}
	h, err := pool.BeginWrite(ref, remoteSize)
	if err != nil {
		c.recordMiss()
		c.recordDegraded()
		unlock()
		return c.inner.OpenRead(ctx, p)
	}
	src, err := c.inner.OpenRead(ctx, p)
	if err != nil {
		h.Abort()
		unlock()
		return nil, err
	}
	c.recordMiss()
	return &teeReadCloser{src: src, handle: h, expected: remoteSize, unlock: unlock}, nil
}

// remoteFileSize 返回远端文件大小；不可判定（不存在/目录/Stat 错误）返回 ok=false。
//
// 整文件读路径**不**把「不可判定」伪装成不存在：ok=false 时调用方直接透传
// `inner.OpenRead`，由底层表达其真实语义（不存在 / 网络错误 / 权限），保持 fail-open。
func (c *CachedFS) remoteFileSize(ctx context.Context, p string) (int64, bool) {
	e, err := c.inner.Stat(ctx, p)
	if err != nil || e == nil || e.IsDir || e.Size < 0 {
		return 0, false
	}
	return e.Size, true
}

// openLocalWhole 在本地打开整文件条目；未命中/本地不可读返回 false（调用方回源）。
//
// 复用 `Pool.OpenEntry`（Pin 先于 Lookup，关闭「Lookup 后、打开前被淘汰」的窗口；
// 同一条目读取入口供 CachedFS 与其它消费层共用一份实现）。
//
// 命中与命中延迟在此计数；未命中不在此计（同一文件在单飞内会被探测两次，见 openRemoteWhole）。
// 缓存侧 panic 视为未命中（P1-8：读路径必须 fail-open，不得让池实现缺陷穿透 handler）。
func (c *CachedFS) openLocalWhole(ref EntryRef) (rc io.ReadCloser, hit bool) {
	defer c.recoverCachePanic("openLocalWhole", ref.Path, func() { rc, hit = nil, false })
	c.maybePanic("openLocalWhole")
	pool := c.currentPool()
	if pool == nil {
		return nil, false
	}
	start := time.Now()
	rc, ok := pool.OpenEntry(ref) // OpenEntry 命中时内部推进 accessAt（LRU）
	if ok {
		c.recordHit(time.Since(start))
		return rc, true
	}
	return nil, false
}

// OpenRangeRead 实现区间定点读（**不得**透传 inner，否则窗口读完全绕过缓存）。
//
// 契约（sync.RangeReader）：size==0 ⇒ 空流成功；offset/size 为负、或 offset+size 越出
// 文件大小 ⇒ 错误；size>0 时必须恰好可读 size 字节（提前 EOF 由 RangeExactReader 转错误）。
//
// 文件大小的解析分两级（I1）：**本地缓存已完整覆盖请求区间时用本地已知大小**，不触远端
// Stat（远端 Stat 瞬时失败不影响纯本地命中；也避免每个窗口一次网盘 API）；只有本地覆盖
// 不足才查远端 Stat——仅当**明确判定不存在**（nil 或 `fs.ErrNotExist`）才返回 ErrNotExist，
// 其余 Stat 错误原样透传（不得伪装成不存在，否则破坏 openread_notexist 语义）。
//
// 命中判定顺序：整文件条目 / 全部窗口部分条目覆盖请求区间 ⇒ 直接读本地；否则按 4 MiB
// 对齐窗口查部分条目，未命中回源该窗口并落盘（fail-open：落盘失败仍正常返回本次数据）。
//
// panic 兜底（P1-8）：缓存判定 panic 时记 `panicRecovered` 并 fail-open 透传 inner 的区间读
// ——panic 记在**独立**计数器（不记 degraded，degraded 保留「盘满/无盘」容量语义，见
// stats.go 与 cachedfs_panic_internal_test.go）。参数校验类错误（负区间/区间溢出）由本函数
// 直接返回；「请求终点超出远端 Stat 报的大小」**不**报错，而是直读请求区间（外部后端大小
// 可能滞后，见 openRange）；仅**明确判定不存在**才以 ErrNotExist 上抛。
func (c *CachedFS) OpenRangeRead(ctx context.Context, p string, offset, size int64) (rc io.ReadCloser, err error) {
	if offset < 0 || size < 0 {
		return nil, fmt.Errorf("cache: 非法区间 offset=%d size=%d", offset, size)
	}
	if size == 0 {
		return syncpkg.EmptyRangeReader(), nil
	}
	if offset > math.MaxInt64-size {
		return nil, fmt.Errorf("cache: 区间溢出 offset=%d size=%d", offset, size)
	}
	if !c.cacheUsable() {
		// 运行期开关关闭：不查本地、不落盘，直接透传 inner 的区间能力（无该能力则整文件读截取）。
		return c.passThroughRange(ctx, p, offset, size)
	}
	defer c.recoverCachePanic("OpenRangeRead", p, func() {
		rc, err = c.passThroughRange(ctx, p, offset, size)
	})
	c.maybePanic("OpenRangeRead")
	return c.openRange(ctx, p, offset, size)
}

// openRange 是 OpenRangeRead 的缓存判定主体（panic 由外层统一兜底，P1-8）。
//
// 策略判定在确定文件大小后进行（体积规则依赖 size），Decision 随流下传：PartWhole 时
// `loadRangeChunk` 只停新建 Part，miss 直读请求区间；已存在的 Part 仍可命中。
func (c *CachedFS) openRange(ctx context.Context, p string, offset, size int64) (io.ReadCloser, error) {
	end := offset + size
	if fileSize, ok := c.localRangeBound(p, offset, end); ok {
		ref, decision, cached := c.cacheableRef(p, fileSize)
		if !cached {
			return c.passThroughRange(ctx, p, offset, size)
		}
		return c.serveRange(ctx, p, ref, applyExactRangeDecision(ctx, decision), fileSize, offset, end, size), nil
	}
	fileSize, err := c.remoteRangeSize(ctx, p)
	if err != nil {
		slog.Debug("cache: 区间读远端大小不可判定（fail-open 直读）", "volume", c.opts.Volume,
			"path", p, "offset", offset, "size", size, "error", err)
		// 远端大小不可判定（Stat 瞬时失败等）但请求区间**已被本地窗口完整覆盖**：fail-open
		// 按本地读（缓存是加速层，元信息探测失败不得让本来可读的本地数据变成读失败）。
		// 此时没有可信的远端大小，窗口裁剪取本轮请求终点 `end`（只会少读、不会读到窗口外）。
		if ref, decision, cached := c.cacheableRef(p, end); cached && c.localPartsCover(p, offset, end) {
			return c.serveRange(ctx, p, ref, applyExactRangeDecision(ctx, decision), end, offset, end, size), nil
		}
		// **inner 具备区间能力**时 fail-open 直读（2026-11-30 生产实测修正）：外部后端
		// （百度网盘）的直接 Stat 可能不可靠——对存在的密文 blob 返回「不存在」，若把该错误
		// 上抛，缓存就把**本来可读**的读变成失败（secretdata 段读被打断：
		// `cache: 范围读 "s/<blob>": file does not exist`；同一路径禁用缓存后读取正常）。
		// 有 RangeReader ⇒ 直读是廉价且可信的替代路径，真实「不存在」仍由 inner 表达。
		// 无区间能力则保留原错误（I1：不得把真错误伪装成"不存在"，也不为此做整文件放大）。
		if syncpkg.AssertRangeReader(c.inner) != nil {
			// 与整文件路径（openRemoteWhole 的「远端大小不可判定」分支）**同口径**记一次
			// 未命中：这也是一次「缓存本应服务、却因元信息不可判定而回源」的直读。此前不计
			// ⇒ 该读既不入 hits 也不入 misses，命中率被系统性抬高（区间读与整文件读不对称）。
			c.recordMiss()
			return c.passThroughRange(ctx, p, offset, size)
		}
		return nil, err
	}
	if end > fileSize {
		// 请求区间超出**远端 Stat 报的大小**：外部后端（百度网盘等）的大小可能滞后/近似
		// （新写入对象可见性延迟），此时若硬性报错，会把本来可读的读变成失败——违反
		// 「缓存故障一律 fail-open」契约（2026-11-30 生产实测：secretdata 段读被这条校验
		// 打断，`范围读取失败（无 parity 可恢复…）`，同一路径禁用缓存后读取正常）。
		// 改为直读请求区间：真实越界时由 inner 自己给出错误/短读（与无缓存路径一致）。
		return c.passThroughRange(ctx, p, offset, size)
	}
	ref, decision, cached := c.cacheableRef(p, fileSize)
	if !cached {
		return c.passThroughRange(ctx, p, offset, size)
	}
	return c.serveRange(ctx, p, ref, applyExactRangeDecision(ctx, decision), fileSize, offset, end, size), nil
}

// serveRange 构造覆盖 [offset,end) 的惰性窗口读流。
//
// 惰性读的 panic 同样不得穿透业务：`load` 闭包内的缓存判定失败回落为「直接回源该段」，
// 因此 handler 在 Read 阶段最多看到 inner 的错误，而不是进程级 panic（P1-8）。
func (c *CachedFS) serveRange(ctx context.Context, p string, ref EntryRef, decision Decision,
	fileSize, offset, end, size int64) io.ReadCloser {
	stream := &rangeStream{
		fileSize: fileSize,
		pos:      offset,
		end:      end,
		load: func(start, wantEnd int64) (buf []byte, err error) {
			defer c.recoverCachePanic("loadRangeChunk", p, func() {
				c.recordMiss()
				buf, err = c.fetchSegment(ctx, p, start, wantEnd-start)
			})
			return c.loadRangeChunk(ctx, p, ref, decision, start, wantEnd, fileSize)
		},
	}
	return syncpkg.ExactRangeReader(stream, size)
}

// localRangeBound 返回**可证明文件上界**的本地大小；ok=false 表示本地证据不足，需要远端
// 大小（越界校验与窗口裁剪），即「宁可回源」。
//
// 两类证据（均为 O(1)，只读状态库内存索引，不做 Lstat，见 P1-4）：
//   - **整文件条目** Size 覆盖请求终点（该 Size 是填充缓存时观测到的完整文件大小）；
//   - 请求**末窗**的部分条目是「文件末端窗口」（size < 窗口跨度）且覆盖请求终点：
//     末端窗口的 size 由 `min(win.End, fileSize)` 裁剪而来 ⇒ `win.Off+size` 就是文件末端。
//
// **满窗部分条目不构成上界**：它只证明文件在该窗口之前存在（下界），无法证明文件当前
// 仍有这么大。I1 的反例：8 MiB 文件缓存的 W1 满窗条目在文件被外部截短到 2 MiB 后仍在，
// 若把 `end` 伪造成 fileSize 就会把 [4 MiB,8 MiB) 的陈旧字节当成功返回。因此满窗命中必须
// 回源取真实大小，越界按远端分支同口径拒绝。同理，末端窗口的 size 不足以覆盖请求终点时
// （文件可能在缓存后增长）也不作为上界。
// panic（池实现缺陷）⇒ 当作「本地证据不足」，回源取远端大小（P1-8 fail-open）。
func (c *CachedFS) localRangeBound(p string, offset, end int64) (size int64, ok bool) {
	defer c.recoverCachePanic("localRangeBound", p, func() { size, ok = 0, false })
	pool := c.currentPool()
	if pool == nil {
		return 0, false
	}
	ref := c.wholeRef(p)
	if err := ref.Validate(); err != nil {
		return 0, false
	}
	if whole, found := pool.Entry(ref); found && whole.Size >= end {
		return whole.Size, true
	}
	win := windowFor(end - 1)
	e, ok := pool.Entry(refWithPart(ref, win))
	if !ok {
		return 0, false
	}
	span := win.End - win.Off
	if e.Size >= span || e.Size < end-win.Off {
		return 0, false
	}
	return win.Off + e.Size, true
}

// localPartsCover 报告请求区间是否已被窗口部分条目**完整覆盖**（全部按内存记录判定）。
//
// 只作为「远端大小不可判定」（Stat 瞬时失败）时的 fail-open 退路：此时无法做远端口径的
// 越界校验，但缓存是加速层——本地数据已覆盖请求时不应让一次元信息探测失败变成读失败。
// 常规路径不调用它（P1-5：512 窗口请求不再请求前逐窗扫描）。
// panic ⇒ 视为「未覆盖」（fail-open：宁可不走本地加速）。
func (c *CachedFS) localPartsCover(p string, offset, end int64) (covered bool) {
	defer c.recoverCachePanic("localPartsCover", p, func() { covered = false })
	pool := c.currentPool()
	if pool == nil {
		return false
	}
	ref := c.wholeRef(p)
	if err := ref.Validate(); err != nil {
		return false
	}
	for cur := offset; cur < end; {
		win := windowFor(cur)
		wantEnd := min(end, win.End)
		e, ok := pool.Entry(refWithPart(ref, win))
		if !ok || e.Size < wantEnd-win.Off {
			return false
		}
		cur = win.End
	}
	return true
}

// remoteRangeSize 查询远端文件大小供区间越界校验。
//
// 只有**明确的「不存在」**（Stat 返回 nil 或 os.ErrNotExist）才表达为 ErrNotExist；
// 其它 Stat 错误原样透传（伪装成不存在会让调用方错误地走「文件缺失」分支）。
//
// 成功结果进**短 TTL 大小缓存**（P2-1）：同一文件的连续窗口读只打一次 Stat；错误不缓存，
// 写/删/改名/显式失效会清掉对应缓存（见 invalidate* / sizes.go）。
func (c *CachedFS) remoteRangeSize(ctx context.Context, p string) (int64, error) {
	if size, ok := c.sizeCache.get(p); ok {
		return size, nil
	}
	e, err := c.inner.Stat(ctx, p)
	if err != nil {
		if errors.Is(err, stdfs.ErrNotExist) {
			return 0, fmt.Errorf("cache: 范围读 %q: %w", p, err)
		}
		return 0, fmt.Errorf("cache: 读取 %q 的元信息: %w", p, err)
	}
	if e == nil {
		return 0, fmt.Errorf("cache: 范围读 %q: %w", p, stdfs.ErrNotExist)
	}
	if e.IsDir {
		return 0, fmt.Errorf("cache: 范围读目标 %q 是目录", p)
	}
	if e.Size < 0 {
		return 0, fmt.Errorf("cache: 范围读 %q 的元信息大小非法: %d", p, e.Size)
	}
	c.sizeCache.put(p, e.Size)
	return e.Size, nil
}

// passThroughRange 是不缓存路径的区间读：inner 实现 RangeReader 则直接用它（流式转发，
// 长度契约由 inner 承诺），否则整文件读并跳过前缀（按精确长度组装）。
func (c *CachedFS) passThroughRange(ctx context.Context, p string, offset, size int64) (io.ReadCloser, error) {
	if rr := syncpkg.AssertRangeReader(c.inner); rr != nil {
		return rr.OpenRangeRead(ctx, p, offset, size)
	}
	buf, err := c.fetchSegment(ctx, p, offset, size)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(buf)), nil
}

// loadRangeChunk 返回 [start, wantEnd) 的字节：先整文件条目、再窗口部分条目，都没有
// 则按 Decision.Part 处置——PartWindow 回源该对齐窗口并落盘；PartWhole **不新建 Part**，
// 直读请求区间（既不整文件回填也不落盘）。单飞粒度是**窗口**（同一窗口的并发读者只回源
// 一次）；PartWhole 因不落盘仍按窗口去重（只减少回源次数，不改变「不写盘」语义）。
func (c *CachedFS) loadRangeChunk(ctx context.Context, p string, ref EntryRef, decision Decision,
	start, wantEnd, fileSize int64) ([]byte, error) {
	if buf, ok := c.readLocalAt(ref, 0, start, wantEnd); ok {
		return buf, nil
	}
	win := windowFor(start)
	winEnd := min(win.End, fileSize)
	if decision.Part == PartWhole {
		return c.loadWholeModeChunk(ctx, p, ref, win, start, wantEnd)
	}
	if winEnd <= win.Off {
		// 窗口下界溢出/非法（极端超大偏移）：不缓存，按需精确回源。
		c.recordMiss()
		return c.fetchSegment(ctx, p, start, wantEnd-start)
	}
	partRef := refWithPart(ref, win)
	unlock := c.flights.enter(ctx, c.flightKey(partRef))
	defer unlock()
	if buf, ok := c.readLocalAt(ref, 0, start, wantEnd); ok {
		return buf, nil
	}
	if buf, ok := c.readLocalAt(partRef, win.Off, start, wantEnd); ok {
		return buf, nil
	}
	c.recordMiss()
	data, err := c.fetchSegment(ctx, p, win.Off, winEnd-win.Off)
	if err != nil {
		if !errors.Is(err, errShortRead) {
			return nil, err
		}
		// 窗口放大短读（远端 Stat 声明的大小偏大 / 后端不校验长度）：**不落盘**（截断内容
		// 入缓存会污染后续命中），降级为按**请求区间**精确回源——与无缓存路径同口径，
		// 把「本来可读的读」交还给底层自己表达（fail-open）。
		return c.fetchSegment(ctx, p, start, wantEnd-start)
	}
	if start < win.Off || wantEnd <= start || wantEnd > win.Off+int64(len(data)) {
		// 窗口不变量（win.Off <= start < wantEnd <= winEnd）被破坏：不缓存，按需精确回源，
		// 绝不越界切片（读路径不 panic 是 fail-open 的底线）。
		return c.fetchSegment(ctx, p, start, wantEnd-start)
	}
	c.storePart(partRef, data)
	buf := data[start-win.Off : wantEnd-win.Off]
	return buf, nil
}

// loadWholeModeChunk 是 `part=whole` 的窗口级加载：命中既有 Part 照常读（历史 PartWindow
// 写入或 secretdata stage_downloader 直写的内容有效），miss **直读请求区间**且不落盘。
//
// 与 PartWindow 同样按窗口单飞去重（同一窗口并发读者只回源一次），区别仅在「不新建条目」。
func (c *CachedFS) loadWholeModeChunk(ctx context.Context, p string, ref EntryRef, win Part,
	start, wantEnd int64) ([]byte, error) {
	partRef := refWithPart(ref, win)
	unlock := c.flights.enter(ctx, c.flightKey(partRef))
	defer unlock()
	if buf, ok := c.readLocalAt(ref, 0, start, wantEnd); ok {
		return buf, nil
	}
	if buf, ok := c.readLocalAt(partRef, win.Off, start, wantEnd); ok {
		return buf, nil
	}
	c.recordMiss()
	return c.fetchSegment(ctx, p, start, wantEnd-start)
}

// readLocalAt 从本地条目 ref 读取 [start, wantEnd)（base 是该条目在远端坐标中的起点：
// 整文件条目为 0，部分条目为窗口起点）。
//
// 覆盖判据用**物理文件大小**（打开后的 fstat）：记录大小不足以覆盖请求区间，或物理文件
// 被外部截短，都视为未命中，由调用方回源刷新该窗口（fail-open）。打开走
// `Pool.openPinnedEntry`（Pin + 打开 + fstat；Unix 为单次 openat，Windows/js 为
// Lstat+Open 两次解析，见 P1-4/P2-2）。
// 命中与命中延迟在此计数；未命中在真正回源处计一次（`loadRangeChunk`），避免一个窗口内
// 「整文件条目 → 部分条目」两次尝试把分母重复放大。
// panic ⇒ 视为未命中（fail-open，P1-8）。
func (c *CachedFS) readLocalAt(ref EntryRef, base, start, wantEnd int64) (buf []byte, ok bool) {
	defer c.recoverCachePanic("readLocalAt", ref.Path, func() { buf, ok = nil, false })
	c.maybePanic("readLocalAt")
	begin := time.Now()
	pool := c.currentPool()
	if pool == nil {
		return nil, false
	}
	f, size, ok := pool.openPinnedEntry(ref)
	if !ok {
		return nil, false
	}
	// Unpin 先于 Close 的次序不影响语义（pin 只阻止整组淘汰），两者都必须执行。
	defer pool.Unpin(ref)
	defer func() { _ = f.Close() }()
	if size < wantEnd-base {
		return nil, false
	}
	buf = make([]byte, wantEnd-start)
	if _, rerr := f.ReadAt(buf, start-base); rerr != nil {
		return nil, false
	}
	pool.TouchEntry(ref) // 读命中推进 accessAt（LRU 依据，秒级节流）
	c.recordHit(time.Since(begin))
	return buf, true
}

// fetchSegment 从 inner 取 [off, off+n)：优先窗口级 RangeReader，未实现则整文件读并跳过前缀。
func (c *CachedFS) fetchSegment(ctx context.Context, p string, off, n int64) ([]byte, error) {
	if n <= 0 {
		return nil, nil
	}
	if rr := syncpkg.AssertRangeReader(c.inner); rr != nil {
		return readExactly(func() (io.ReadCloser, error) {
			return rr.OpenRangeRead(ctx, p, off, n)
		}, n, p)
	}
	rc, err := c.inner.OpenRead(ctx, p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	if err := syncpkg.SkipPrefix(rc, off); err != nil {
		return nil, fmt.Errorf("cache: 跳过前缀 %d 字节（%q）: %w", off, p, err)
	}
	buf := make([]byte, n)
	if _, rerr := io.ReadFull(rc, buf); rerr != nil {
		return nil, fmt.Errorf("cache: 读取区间 [%d,+%d)（%q）: %w", off, n, p, rerr)
	}
	return buf, nil
}

// errShortRead 标记「底层只给了部分字节」：与真错误区分，供调用方**降级重试**而不是
// 直接失败（见 loadRangeChunk）。
var errShortRead = errors.New("cache: 区间读短读")

// readExactly 从 open 打开的流读取恰好 n 字节（不足即错误，防静默短读）。
//
// 短读同时携带 `errShortRead` 哨兵：窗口读放大（按窗口而非请求区间回源）遇到「Stat 声明
// 偏大 / 后端不校验长度」时会短读，调用方据此**降级为按请求区间精确回源**——否则本来
// 可读的读会被缓存层放大成失败（违反 fail-open 契约，2026-12-02 实测）。
func readExactly(open func() (io.ReadCloser, error), n int64, p string) ([]byte, error) {
	rc, err := open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	buf := make([]byte, n)
	if _, rerr := io.ReadFull(rc, buf); rerr != nil {
		return nil, fmt.Errorf("cache: 区间读 %q 未读满 %d 字节: %w", p, n, errors.Join(rerr, errShortRead))
	}
	return buf, nil
}
