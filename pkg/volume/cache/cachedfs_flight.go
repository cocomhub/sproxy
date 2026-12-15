// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 缓存决策、单飞（flights）与流包装（pinned/tee/rangeStream）（cachedfs.go 拆分，2026-12，纯搬移）。
package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/waitq"
)

// cacheableRef 构造并校验 p 的完整条目身份，并给出该条目的策略决策；不可安全落盘或策略
// 拒绝 ⇒ ok=false。Decision 供区间读区分 PartWindow / PartWhole（whole 只停新建 Part）。
func (c *CachedFS) cacheableRef(p string, size int64) (EntryRef, Decision, bool) {
	if c.currentPool() == nil || c.inner == nil {
		return EntryRef{}, Decision{}, false
	}
	ref := c.wholeRef(p)
	if err := ref.Validate(); err != nil {
		return EntryRef{}, Decision{}, false
	}
	decision := c.decisionFor(ref, size)
	if decision.Action != ActionCache {
		slog.Debug("cache: 策略判定不缓存", "volume", c.opts.Volume, "path", ref.Path,
			"size", size, "reason", decision.Reason, "private", c.opts.Entry.Private)
		return EntryRef{}, Decision{}, false
	}
	return ref, decision, true
}

// cacheable 判定策略是否允许缓存该条目（非法路径由 Validate 在上游提前排除）。
func (c *CachedFS) cacheable(ref EntryRef, size int64) bool {
	return c.decisionFor(ref, size).Action == ActionCache
}

// decisionFor 按条目身份调用缓存策略（构造期已把 nil 归一为内置默认策略，见 fallbackPolicy）。
//
// 以 EntryRef 为参数而非裸路径：粒度的运行期归属需要卷维度（`FSOptions.Volume` 已固化在
// ref 中），且与核对侧 `TTLFunc(ref, size)` 同口径。
func (c *CachedFS) decisionFor(ref EntryRef, size int64) Decision {
	return c.decide(ref.Path, size)
}

// decide 调用缓存策略（构造期已把 nil 归一为内置默认策略，见 fallbackPolicy）。
func (c *CachedFS) decide(rel string, size int64) Decision {
	return c.currentPolicy().Decide(rel, size, c.opts.Entry)
}

// flightKey 是单飞键：卷 + 本地物理名（含窗口位点）即可唯一定位一条缓存条目。
func (c *CachedFS) flightKey(ref EntryRef) string {
	return ref.Volume + "\x00" + ref.LocalName()
}

// ownerOf 已定义于 rebuild.go（同一包内复用，不重复实现）。
// windowFor 返回 offset 所在的对齐窗口（[n*4MiB, (n+1)*4MiB)，End 为开区间）。
func windowFor(offset int64) Part {
	index := offset / windowSize
	return Part{Window: int(index), Off: index * windowSize, End: (index + 1) * windowSize}
}

// ---- 读句柄 ----

// pinnedReadCloser 是带读保护 pin 的本地文件句柄：Close 时释放 pin（幂等）。
type pinnedReadCloser struct {
	rc      io.ReadCloser
	release func()
	once    sync.Once
}

func (p *pinnedReadCloser) Read(b []byte) (int, error) { return p.rc.Read(b) }

func (p *pinnedReadCloser) Close() error {
	err := p.rc.Close()
	p.once.Do(p.release)
	return err
}

// teeReadCloser 把 inner 读取的字节同时写入缓存中间文件（**容错 tee**）。
//
// 语义：
//   - 读到 **EOF** 才 Commit（提交条目并释放单飞名额）；调用方提前 Close 或源中途出错 ⇒ Abort；
//   - **长度完整性**：EOF 时实际写入字节必须等于构造期已知的远端大小（`expected`），
//     源提前 EOF/并发截断/后端不校验长度 ⇒ Abort（绝不把截断内容持久化为 clean）；
//   - 本地写失败（ENOSPC/EIO/超上限）只放弃本地副本，**不中断**业务读（仍返回源字节）；
//   - Commit 失败同样是 fail-open（数据已完整交给业务；缓存缺失只影响下次是否命中）。
type teeReadCloser struct {
	src      io.ReadCloser
	handle   *WriteHandle
	expected int64
	unlock   func()

	mu          sync.Mutex
	written     int64
	localFailed bool
	done        bool
}

func (t *teeReadCloser) Read(p []byte) (int, error) {
	n, err := t.src.Read(p)
	var werr error
	t.mu.Lock()
	if n > 0 && !t.localFailed {
		if _, werr = t.handle.Write(p[:n]); werr != nil {
			t.localFailed = true // 容错 tee：只放弃本地副本
		} else {
			t.written += int64(n)
		}
	}
	t.mu.Unlock()
	if werr != nil && t.handle.pool != nil {
		// 读回填的本地写失败必须计入 teeFail（与写穿 tee 同口径）：否则「读路径磁盘
		// 故障」在指标上完全不可见（Minor 修复：此前只有写路径计数）。
		t.handle.pool.stats.teeFail.Add(1)
		if isStorageUnavailableErr(werr) {
			_ = t.handle.pool.MarkStorageUnavailable(t.handle.storage)
		}
	}
	if err != nil {
		t.finish(errors.Is(err, io.EOF))
	}
	return n, err
}

func (t *teeReadCloser) Close() error {
	err := t.src.Close()
	t.finish(false)
	return err
}

// finish 结束本次缓存写入（只执行一次；Commit 与 Abort 由 commit 参数决定）。
//
// 干净的 EOF 也只在实际字节数等于构造期已知的远端大小时才提交：源提前 EOF（后端未校验
// 长度/通道提前关闭/并发截断）必须 Abort，绝不能把截断内容持久化为 clean。
func (t *teeReadCloser) finish(commit bool) {
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return
	}
	t.done = true
	written, failed := t.written, t.localFailed
	t.mu.Unlock()
	if commit && !failed && written == t.expected {
		_ = t.handle.Commit(written, StateClean)
	} else {
		t.handle.Abort()
	}
	if t.unlock != nil {
		t.unlock()
	}
}

// rangeStream 是区间读的惰性逐窗口读流：每次 Read 最多产出一个窗口内的连续字节。
//
// ctx 经 load 闭包捕获（结构体不持 context.Context 字段——containedctx）。
type rangeStream struct {
	fileSize int64
	pos      int64
	end      int64
	load     func(start, wantEnd int64) ([]byte, error)

	buf      []byte
	bufStart int64
	err      error
}

func (r *rangeStream) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if r.pos >= r.end {
		return 0, io.EOF
	}
	cur := r.pos
	if !r.buffered(cur) {
		wantEnd := min(r.end, min(windowFor(cur).End, r.fileSize))
		buf, err := r.load(cur, wantEnd)
		if err != nil {
			r.err = err
			return 0, err
		}
		if len(buf) == 0 {
			r.err = fmt.Errorf("cache: 区间读在 %d 处无数据（请求终点 %d）: %w", cur, r.end, io.ErrUnexpectedEOF)
			return 0, r.err
		}
		r.buf, r.bufStart = buf, cur
	}
	n := copy(p, r.buf[cur-r.bufStart:])
	r.pos += int64(n)
	return n, nil
}

// buffered 报告 cur 是否落在当前缓冲区覆盖的区间内。
func (r *rangeStream) buffered(cur int64) bool {
	return len(r.buf) > 0 && cur >= r.bufStart && cur < r.bufStart+int64(len(r.buf))
}

// Close 释放读流（缓冲在内存中，无持久句柄）。
func (r *rangeStream) Close() error { return nil }

// ---- 单飞去重（pkg/waitq） ----

// flights 是读 miss 的单飞表：同一缓存条目同时只允许一个读者回源，其余读者经
// `pkg/waitq` 排队（FIFO / ctx 取消 / 定向唤醒），醒来后重新查本地——命中即用，
// 未命中（前一读者中止）则自己成为新的回源者。
//
// 不引入第二套等待原语（不自造 sync.Cond）：等待语义复用通用能力包。
//
// mu 同时承担两个职责：保护 res 引用表，并作为 waitq.AcquireUnder 的**协作锁**——
// 释放侧「改状态（Release）+ 唤醒（Notify）」与等待侧「查状态 + 入队」在同一把锁下，
// 结构性消除丢唤醒窗口（否则 DefaultWait=0 的等待者可能永远睡下去）。
type flights struct {
	q    *waitq.Queue
	mu   sync.Mutex
	res  map[string]*flightResource
	wait time.Duration // 等待上限（见 defaultFlightWait）；测试可注入更短值
}

// flightResource 是一条条目的单飞名额（容量 1）。
type flightResource struct {
	name string
	held atomic.Bool
	// refs 是引用计数（受 flights.mu 保护）：归零时从表中移除，避免 map 无限增长。
	refs int
}

func newFlights() *flights {
	return &flights{q: waitq.New(waitq.Options{}), res: make(map[string]*flightResource), wait: defaultFlightWait}
}

// Name 实现 waitq.Resource（键唯一）。
func (r *flightResource) Name() string { return r.name }

// Capacity 实现 waitq.Resource（单飞 = 容量 1）。
func (r *flightResource) Capacity() int64 { return 1 }

// Used 实现 waitq.Resource。
func (r *flightResource) Used() int64 {
	if r.held.Load() {
		return 1
	}
	return 0
}

// TryAcquire 实现 waitq.Resource（非阻塞占用）。
func (r *flightResource) TryAcquire(int64) error {
	if !r.held.CompareAndSwap(false, true) {
		return waitq.ErrInsufficient
	}
	return nil
}

// Release 实现 waitq.Resource（唤醒由调用方经 Queue.Notify 完成）。
func (r *flightResource) Release(int64) { r.held.Store(false) }

// enter 获取 key 的单飞名额，返回释放函数。
//
// 等待有上限（`f.wait`，ctx 更早则按 ctx）：leader 句柄泄漏（既不读完也不 Close）时，
// 后续读者超时后**放弃去重、自行回源**——正确性不受影响，代价是一次重复远端读。
// 获取失败（超时/ctx 取消/队列关闭）同样不阻塞业务：返回空的释放函数。
// 获取与释放共用 f.mu 与 waitq 协作（见类型注释），结构性消除丢唤醒窗口。
func (f *flights) enter(ctx context.Context, key string) func() {
	r := f.resource(key)
	req := waitq.Request{Group: []waitq.Resource{r}, N: 1, Label: "cache-read", Timeout: f.wait}
	lease, err := f.q.AcquireUnder(ctx, req, &f.mu)
	if err != nil {
		f.drop(key, r)
		return func() {}
	}
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		lease.Release()
		f.q.Notify(r)
		f.dropLocked(key, r)
	}
}

// resource 取（或创建）key 的名额并增加引用。
func (f *flights) resource(key string) *flightResource {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.res[key]
	if r == nil {
		r = &flightResource{name: key}
		f.res[key] = r
	}
	r.refs++
	return r
}

// drop 减少引用；归零时移除表项（仅当表项仍是同一指针）。
func (f *flights) drop(key string, r *flightResource) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropLocked(key, r)
}

// dropLocked 是 drop 的持锁版本（调用方须持有 f.mu）。
func (f *flights) dropLocked(key string, r *flightResource) {
	r.refs--
	if r.refs <= 0 && f.res[key] == r {
		delete(f.res, key)
	}
}

// ---- 能力全量转发（R21/R24）----
//
// 透明装饰器必须实现全部可选能力接口：漏转发时编译仍通过，但上层 `fs.(能力)` 断言恒
// false ⇒ **静默降级**。底层未实现 ⇒ 返回 `sync.ErrUnsupported`，由调用方按「未实现」
// 处置（而不是让断言失败）。
