// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cachedfs_write.go 实现远程卷缓存的**同步写穿**（设计 §8.3/§8.4）。
//
// 三条不可协商的语义：
//  1. **流水线双写**：源流经容错 tee 同时喂给远端 inner 与本地缓存中间文件——绝不
//     「先整份写本地再读回上传」（整文件二次拷贝 / 2× 磁盘峰值）。本地与远端消费同一份字节。
//  2. **本地失败不中断远端**：本地盘写失败（EIO/ENOSPC 等）或超过单条目上限时，只放弃本地
//     副本（容错 tee 不把本地错误返回给源消费方），远端照常收到完整内容。
//  3. **已消费输入后绝不回退直传**：fail-open 直连 inner 只在「尚未消费任何字节」时成立
//     （池不可用 / 策略 nocache / 容量预检或选盘失败）。一旦把 tee 交给 inner，回退只会把
//     已被读走的流再次交出去——那正是截断型缺陷的形态。
//
// 条目收敛（远端写结束后，见 settleTeeWrite）：
//   - 远端成功 + 本地完整 ⇒ fsync + rename 转 `clean`（写穿正常路径不需要 awaiting_upload）；
//   - 远端失败（**瞬时/传输类**）+ 本地完整 ⇒ `awaiting_upload`（唯一的本地副本；补传流程按
//     状态库扫描收口，见任务 14），原样返回远端错误；
//   - 其余（本地不完整 / ctx 取消 / 权限等永久拒绝 / 无法识别的错误）⇒ Abort 中间文件
//     （不留半份缓存、不留永不可补传的幽灵条目），原样返回远端错误。
//
// 覆盖写：进入写穿事务后先失效同路径的 **clean/unverified** 旧条目（完整条目 + 全部窗口
// 部分条目），避免写穿成功后仍命中旧副本；同路径的 `awaiting_upload` 保留（成功时由同一 ref 的
// Commit 原地替换，失败时是要保住的唯一副本）。失效放在 BeginWrite 之后：预检/选盘失败时
// 旧条目保持可用。
//
// **取舍（M2）**：写穿成功只做**前置**失效，没有「后置失效」。原因是本层写入期间可能有并发
// 读者按旧条目回源并把 content 回填为 clean——它的回填内容来自远端**旧**对象（本次写入尚未
// 完成），写成功后该 clean 条目即陈旧。当前接受这一窗口（最长到下一次 `ttl_verify` 核对）：
// 前后双失效的收益是收窄该窗口，代价是每次写多一次前缀扫描；与 Rename/Move 的「前置 + 后置」
// 不同，写穿的目标路径正是本事务自己转正的对象，后置失效会把自己刚转正的条目也删掉（需要
// 带「保留本事务条目」的例外语义），复杂度不成比例。若任务 17/19 判定窗口不可接受，应改为
// 「后置失效 + 按 (storage, LocalName) 排除本事务条目」的实现。
//
// **fail-open 直传成功后必须清 `awaiting_upload`**（见 invalidateAfterPassthrough）：本次内容已在
// 远端成功，同路径遗留的 `awaiting_upload` 描述的是被覆盖的旧字节；留着会让读侧返回陈旧内容、
// 让补传回滚远端、并让外层 `trusted` 的写后交叉校验读到合成大小而删掉刚落的 sidecar。
// 这与「事务内远端失败时保留 awaiting_upload」不矛盾：后者远端没变，前者远端已被替换。
package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	stdfs "io/fs"
	"log/slog"
	"net"
	"os"
	"sync"
	"syscall"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// WriteFile 实现**流水线写穿**：源流经容错 tee 同时喂给远端 inner 与本地缓存中间文件。
//
// 失败语义见文件头；返回的错误恒为 inner 的原始错误（本地缓存问题从不升级为业务错误）。
func (c *CachedFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, size, mtime int64) error {
	h, ok := c.beginTeeWriteSafe(p, size)
	if !ok {
		// 尚未消费任何输入 ⇒ 允许 fail-open 直传（§8.4 唯一允许的降级点）。
		err := c.inner.WriteFile(ctx, key, p, r, size, mtime)
		if err == nil {
			c.invalidateAfterPassthrough(p)
		}
		return err
	}
	tee := &writethroughTee{src: r, h: h, pool: h.pool, localErr: func(err error) { c.markLocalFailure(h, err) }}
	err := c.inner.WriteFile(ctx, key, p, tee, size, mtime)
	c.settleTeeWriteSafe(ctx, h, tee, size, err, p)
	return err
}

// WriteIfAbsent 实现「目标唯一」写穿。
//
// **先探测能力**：inner 未实现 `sync.WriteIfAbsent` 时立即返回 ErrUnsupported 且
// **不消费 reader**——调用方（pkg/transfer、pkg/cloud）据此回落 `Stat + WriteFile`；
// 若这里先消费再报「未实现」，回落分支只会拿到已耗尽的流（静默写空文件）。
//
// **`(false, nil)`（目标已存在）不转正本地副本**（任务 13-C1）：远端内容不由本次字节决定，
// 把本地副本标 `clean` 会让后续读（尤其 `pkg/cloud` 的 `idempotentMatch` 读回目标卷）命中
// 「调用方这次要写的字节」⇒ 必然与本地一致 ⇒ 把真实冲突误判为已交付成功（W1/W3 覆写保护被
// 绕过）。因此这里丢弃中间文件并失效可能存在的旧条目，只返回 `(false, nil)`。若将来要保留
// 本地副本，必须先证明其与远端相等（Stat size + checksum/ETag），而不是假定。
func (c *CachedFS) WriteIfAbsent(ctx context.Context, p string, r io.Reader, size, mtime int64) (bool, error) {
	w, ok := c.inner.(syncpkg.WriteIfAbsent)
	if !ok {
		return false, fmt.Errorf("CachedFS: 底层未实现 WriteIfAbsent: %w", syncpkg.ErrUnsupported)
	}
	h, cacheable := c.beginTeeWriteSafe(p, size)
	if !cacheable {
		written, err := w.WriteIfAbsent(ctx, p, r, size, mtime)
		if err == nil && written {
			c.invalidateAfterPassthrough(p)
		}
		return written, err
	}
	tee := &writethroughTee{src: r, h: h, pool: h.pool, localErr: func(err error) { c.markLocalFailure(h, err) }}
	written, err := w.WriteIfAbsent(ctx, p, tee, size, mtime)
	if err == nil && !written {
		// 目标已存在：本次字节不是远端内容，不得转正（见函数头）。该路径上的**任何**旧条目
		// （clean/unverified/**awaiting_upload**）都描述的是远端另一份内容，必须强清：留着 awaiting_upload
		// 会让 `pkg/cloud` 的 `idempotentMatch` 读回命中「本次被远端拒绝的字节」⇒ 冲突保护仍被
		// 绕过（第 3 轮安全 MEDIUM）。
		//
		// 用**对象精确**语义务必是这个：`a` 与 `a/b` 在对象存储里可以是两个不同文件（前缀语义
		// 会误伤后者）；窗口部分条目的 Path 同样等于 `p`，随之一起清。
		h.Abort()
		c.invalidateObject(p)
		return false, nil
	}
	c.settleTeeWriteSafe(ctx, h, tee, size, err, p)
	return written, err
}

// WriteFromStagedPath 实现 staging 路径复用写穿（设计 §8.3.4）：把调用方已落盘的
// staging 文件复制进缓存中间文件，再调用 inner 的 WriteFromStagedPath；远端成功转 `clean`。
//
// stagedPath 只读（`sync.StagedPathReuse` 契约）：本层只复制，绝不移动/删除/改写它。
// 本地复制失败只是「本次不缓存」，inner 仍照常执行（其自身会消费 stagedPath）。
func (c *CachedFS) WriteFromStagedPath(ctx context.Context, relPath, stagedPath string, size, mtime int64) error {
	sp, ok := c.inner.(syncpkg.StagedPathReuse)
	if !ok {
		return fmt.Errorf("CachedFS: 底层未实现 WriteFromStagedPath: %w", syncpkg.ErrUnsupported)
	}
	// stagedPath 必须可读：不可读时**不消费**任何输入（inner 会自己读它），直接透传其错误，
	// 避免「缓存判定失败后仍把同一个有毒路径交给 inner」的两套语义分叉。
	//
	// 但**成功时仍须走直传收尾**（审查 P2）：`os.Stat` 与 inner 读之间是 TOCTOU 窗口
	// （权限错判/并发出现），修复/竞态下 inner 可能写成功——此时本层同样把内容完全交给了
	// inner，必须清掉该对象被覆盖的旧 `awaiting_upload`（否则重演 Stat 合成 ⇒ trusted 删 sidecar）。
	if _, serr := os.Stat(stagedPath); serr != nil {
		err := sp.WriteFromStagedPath(ctx, relPath, stagedPath, size, mtime)
		if err == nil {
			c.invalidateAfterPassthrough(relPath)
		}
		return err
	}
	declared := stagedDeclaredSize(stagedPath, size)
	h, cacheable := c.beginTeeWriteSafe(relPath, declared)
	var copied int64
	copiedOK := false
	if cacheable {
		copied, copiedOK = copyStagedInto(stagedPath, h, func(err error) { c.markLocalFailure(h, err) })
	}
	err := sp.WriteFromStagedPath(ctx, relPath, stagedPath, size, mtime)
	if !cacheable {
		if err == nil {
			c.invalidateAfterPassthrough(relPath)
		}
		return err
	}
	complete := copiedOK && (declared <= 0 || copied == declared)
	if cacheable && !complete {
		c.recordTeeFail()
	}
	c.settleStagedWriteSafe(ctx, h, copied, complete, err, relPath)
	return err
}

// beginTeeWriteSafe 是 beginTeeWrite 的 panic 兜底版（P1-8）：缓存侧判定 panic 时放弃本次
// 缓存（返回 false）。**尚未消费输入**是 fail-open 直传的前提，beginTeeWrite 在消费前返回，
// 因此这里的 fallback 与「缓存不可用」完全同口径。
func (c *CachedFS) beginTeeWriteSafe(p string, size int64) (h *WriteHandle, ok bool) {
	defer c.recoverCachePanic("beginTeeWrite", p, func() { h, ok = nil, false })
	c.maybePanic("beginTeeWrite")
	return c.beginTeeWrite(p, size)
}

// settleTeeWriteSafe 是 settleTeeWrite 的 panic 兜底版（P1-8）：panic 时输入已被内层消费、
// 远端结果已确定，只能放弃本地副本（Abort 幂等）并保留业务返回的远端错误/成功。
func (c *CachedFS) settleTeeWriteSafe(ctx context.Context, h *WriteHandle, t *writethroughTee, declared int64, remoteErr error, p string) {
	defer c.recoverCachePanic("settleTeeWrite", p, func() { c.abortWriteHandle(h) })
	c.maybePanic("settleTeeWrite")
	c.settleTeeWrite(ctx, h, t, declared, remoteErr)
}

// settleStagedWriteSafe 是 settleStagedWrite 的 panic 兜底版（语义同上）。
func (c *CachedFS) settleStagedWriteSafe(ctx context.Context, h *WriteHandle, written int64, complete bool, remoteErr error, p string) {
	defer c.recoverCachePanic("settleStagedWrite", p, func() { c.abortWriteHandle(h) })
	c.maybePanic("settleStagedWrite")
	c.settleStagedWrite(ctx, h, written, complete, remoteErr)
}

// abortWriteHandle 在 panic 兜底路径上放弃写事务（幂等；转正后是 no-op）。
func (c *CachedFS) abortWriteHandle(h *WriteHandle) {
	if h != nil {
		h.Abort()
	}
}

// beginTeeWrite 尝试开启一次缓存写穿事务（**不消费任何输入流**）。
//
// 返回 (h, true) 表示进入写穿路径；返回 (nil, false) 表示本次不缓存且**未消费输入**，
// 调用方必须直接透传 inner（§8.4 的 fail-open 边界）。
//
// 顺序：运行期开关/池可用 → 策略与路径安全 → 容量预检（Reserve）→ 选盘 + 预留 + 建中间
// 文件（BeginWrite）→ 覆盖写的旧条目失效。所有失败都在消费前返回 false，不改变 inner 语义。
func (c *CachedFS) beginTeeWrite(p string, size int64) (*WriteHandle, bool) {
	pool := c.currentPool()
	if pool == nil || !c.enabled.Load() {
		return nil, false
	}
	ref, _, ok := c.cacheableRef(p, size)
	if !ok {
		return nil, false
	}
	// 容量预检：不占位，只判断「值不值得进入缓存写路径」（单条目上限 / 水位 / 盘空间）。
	// 负 size（未知）预检必然失败 ⇒ 直传，不在这里猜实际大小。
	if err := pool.Reserve(size); err != nil {
		if size >= 0 {
			c.recordDegraded()
		}
		return nil, false
	}
	h, err := pool.BeginWrite(ref, size)
	if err != nil {
		c.recordDegraded()
		return nil, false
	}
	// 覆盖写：旧 clean/unverified 条目在写入前失效（否则写穿成功后仍可能命中旧副本）。
	// 放在 BeginWrite 之后：预检/选盘失败时旧条目保持可用（fail-open 只放弃本次缓存，
	// 不牺牲既有副本）。
	//
	// **保留 awaiting_upload**（任务 13 第 2 轮）：同路径的待补传副本要么在本次写穿成功时被
	// 同一 ref 的 Commit 原地替换（不会留下陈旧内容），要么在本次失败时正是要保住的数据——
	// 反过来连它一起删，会让一次失败的覆盖写销毁唯一本地副本（数据丢失）。远端成功而本地
	// 不完整的分支由 settle* 补做对象级强清（第 3 轮 Important）。
	c.invalidateClean(p)
	return h, true
}

// writethroughTee 是写穿的**容错 tee**：把从源读到的字节同时写入本地缓存中间文件。
//
// 与 `io.TeeReader` 的关键区别：本地写失败（ENOSPC/EIO/超过单条目上限）**不返回给源
// 消费方**，只置 localFailed——远端流因此能完整收到源数据；本地副本只在数据确实完整时
// 才转正（见 localComplete）。
//
// 并发：inner 实现可能在自己的 goroutine 里读源（分片上传 / 进度协程），故状态由 mu 保护。
// tee 不实现 Close：生命周期由 settleTeeWrite 负责（Commit/Abort）。
type writethroughTee struct {
	src  io.Reader
	h    *WriteHandle
	pool *Pool
	// localErr 在**首次**本地写失败时被调用（可空）：用于计数并把磁盘级错误
	// （ENOSPC/EIO 等）回标为「该盘不可用」，避免后续写入继续撞同一块坏盘。
	localErr func(error)

	mu          sync.Mutex
	written     int64
	localFailed bool
	sawEOF      bool
}

// Read 实现 io.Reader：源的字节原样返回，本地写入错误只标记不传播。
func (t *writethroughTee) Read(p []byte) (int, error) {
	n, err := t.src.Read(p)
	var werr error
	t.mu.Lock()
	if n > 0 && !t.localFailed {
		if _, werr = t.h.Write(p[:n]); werr != nil {
			t.localFailed = true // 本地盘失败：只放弃本地副本，不中断远端流
			if t.pool != nil {
				t.pool.stats.teeFail.Add(1)
			}
		} else {
			t.written += int64(n)
		}
	}
	if errors.Is(err, io.EOF) {
		t.sawEOF = true
	}
	t.mu.Unlock()
	if werr != nil && t.localErr != nil {
		t.localErr(werr) // 锁外回调：记账/标记盘态，不持 tee 锁
	}
	return n, err
}

// localComplete 报告本地中间文件是否包含完整内容（可安全转正）。
//
// 判据：本地从未失败，且要么源已读到 EOF，要么已写满调用方声明的大小（size<=0 = 未知，
// 只能靠 EOF 判定）。严格判据避免把截断内容持久化为 clean/awaiting_upload。
func (t *writethroughTee) localComplete(declared int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.localFailed {
		return false
	}
	return t.sawEOF || (declared > 0 && t.written == declared)
}

// bytesWritten 返回已落本地的字节数（转正时作为条目大小）。
func (t *writethroughTee) bytesWritten() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.written
}

// settleTeeWrite 在远端写结束后收敛 tee 对应的本地条目（h 为 nil 时为空操作）。
//
// 按**远端结果**与本地完整性分三路：
//   - 远端成功 + 本地完整 ⇒ clean（正常写穿）；
//   - 远端成功 + 本地不完整 ⇒ Abort 中间文件并**强清该对象的既有条目**（含 awaiting_upload）。
//     远端此刻已是本次新内容，本层任何旧副本都已与远端不一致：留着会让读侧返回旧内容，
//     还会让补传把远端的最新成功写入静默回滚（第 3 轮 Important）。
//   - 远端失败 + 本地完整（且非取消、可重试）⇒ awaiting_upload；其余失败一律 Abort，**保留**
//     既有 awaiting_upload（失败不代表旧副本失效，它是待补传的唯一副本）。
func (c *CachedFS) settleTeeWrite(ctx context.Context, h *WriteHandle, t *writethroughTee, declared int64, remoteErr error) {
	if h == nil {
		return
	}
	// 远端写入已结束（无论成败）⇒ 该对象大小可能已变：丢掉区间读的大小缓存（P2-1）。
	c.sizeCache.invalidatePath(h.ref.Path)
	complete := t.localComplete(declared)
	written := t.bytesWritten()
	switch {
	case remoteErr == nil && complete:
		if err := h.Commit(written, StateClean); err != nil {
			// 远端已成功：缓存转正失败只影响命中率，绝不能升级为业务错误。Commit 的早退
			// 分支（池关闭/重建中/句柄已结束）不消费句柄 ⇒ 必须 Abort 释放中间文件、文件
			// 句柄与在途预留；Abort 幂等，已在 rename 后转正的句柄上是 no-op。
			h.Abort()
			slog.Warn("缓存写穿转正失败（远端已成功，不影响业务）", "volume", c.opts.Volume, "error", err)
		}
	case remoteErr == nil:
		// 远端成功但本地副本不完整：远端已被本次写入替换 ⇒ 该对象的旧条目（含 awaiting_upload）
		// 必须强清（对象精确语义：不误伤 `a/b` 这类同前缀的其它对象）。
		h.Abort()
		c.invalidateObject(h.ref.Path)
	case remoteErr != nil && complete && ctx.Err() == nil && isTransientRemoteWriteErr(remoteErr):
		// 远端瞬时失败但本地完整：唯一的本地副本转待补传（补传流程按状态库扫描 awaiting_upload）。
		// 收口时记录「远端是否已存在该对象」（幽灵保护，见 Entry.RemoteExisted）；LocalHash 由
		// Commit 读中间文件补算（描述本次转正的内容）。
		meta := CommitMeta{RemoteExisted: c.remoteObjectExisted(ctx, h.ref.Path)}
		if err := h.Commit(written, StateAwaitingUpload, meta); err != nil {
			h.Abort()
			slog.Warn("缓存写穿本地副本转待补传失败", "volume", c.opts.Volume, "error", err)
			return
		}
		slog.Warn("写穿远端失败，本地副本转为待补传（awaiting_upload）", "volume", c.opts.Volume, "error", remoteErr)
	default:
		// 本地副本未达完整且远端失败，或远端失败不可重试（ctx 取消 / 永久拒绝 / 无法识别）：
		// 丢弃中间文件；既有条目保持原状（远端未变，旧 awaiting_upload 仍是待补传的唯一副本）。
		h.Abort()
	}
}

// settleStagedWrite 收敛 staged 写穿的本地副本（三路语义同 settleTeeWrite）。
func (c *CachedFS) settleStagedWrite(ctx context.Context, h *WriteHandle, written int64, complete bool, remoteErr error) {
	c.sizeCache.invalidatePath(h.ref.Path)
	switch {
	case remoteErr == nil && complete:
		if err := h.Commit(written, StateClean); err != nil {
			h.Abort() // 早退分支不消费句柄，必须释放中间文件/句柄/预留（幂等）
			slog.Warn("缓存 staged 写穿转正失败（远端已成功，不影响业务）", "volume", c.opts.Volume, "error", err)
		}
	case remoteErr == nil:
		h.Abort()
		c.invalidateObject(h.ref.Path)
	case remoteErr != nil && complete && ctx.Err() == nil && isTransientRemoteWriteErr(remoteErr):
		meta := CommitMeta{RemoteExisted: c.remoteObjectExisted(ctx, h.ref.Path)}
		if err := h.Commit(written, StateAwaitingUpload, meta); err != nil {
			h.Abort()
			slog.Warn("缓存 staged 写穿本地副本转待补传失败", "volume", c.opts.Volume, "error", err)
			return
		}
		slog.Warn("staged 写穿远端失败，本地副本转为待补传（awaiting_upload）", "volume", c.opts.Volume, "error", remoteErr)
	default:
		h.Abort()
	}
}

// remoteObjectExisted 报告写穿收口时刻远端是否**已存在**该对象（幽灵保护判据）。
//
// 语义刻意保守（fail-closed）：只有「明确不存在」（Stat 返回 nil，或错误链含
// fs.ErrNotExist）才返回 false；其它任何回应（Stat 成功 / 其它错误 / 底层不支持）都返回
// true —— 本地副本因此不被视为「远端从未有过的新对象」，补传在远端缺失时不回写，宁可不补传
// 也不复活用户已带外删除的数据。Stat 本身只作为一次性事实查询，不参与缓存决策。
func (c *CachedFS) remoteObjectExisted(ctx context.Context, p string) bool {
	e, err := c.inner.Stat(ctx, p)
	if err == nil {
		return e != nil
	}
	return !errors.Is(err, stdfs.ErrNotExist)
}

// isTransientRemoteWriteErr 报告远端写错误是否属于**可重试的瞬时/传输失败**——只有这类错误
// 才值得把完整的本地副本留成 awaiting_upload 等补传。调用方还须先确认 `ctx.Err() == nil`：
// 请求取消/超时引发的连接关闭（`net.ErrClosed`/`io.ErrClosedPipe`）不是远端故障。
//
// 判定刻意保守（fail-closed）：
//   - `context.Canceled` / `context.DeadlineExceeded` 是**调用方**的意图，不是远端故障 ⇒
//     不保留（否则用户取消会留下幽灵文件）；
//   - 明确的永久拒绝（权限 / 只读 / 配额 / 非法路径等）没有统一的哨兵错误，一律按「无法识别」
//     ⇒ 不保留；
//   - 可识别的传输瞬时错误才保留：`net.Error` 超时、管道断开/关闭、传输提前 EOF，
//     以及**平台相关的 errno**（Windows 是 WSA* = 10053/10054/10060/10061…；Unix 是
//     ECONNRESET/ECONNREFUSED/ECONNABORTED/ETIMEDOUT/EPIPE 等，见 transient_errno_*.go）。
//
// 为什么 errno 必须按平台判定：Windows 的 Go syscall 包把 `ECONNRESET` 映射成一个伪值
// （536870935），而真实 RST 的 errno 是 `WSAECONNRESET`=10054 —— `errors.Is(err,
// syscall.ECONNRESET)` 对真实错误恒 false（实测），这里若用常量白名单，Windows 上「上传
// 收完被 RST」会被判永久而丢唯一副本，补传在最常见的瞬时失败上失效。
//
// 方向安全：识别错（把永久错误当瞬时）会留下不可补传的幽灵条目，因此这里宁可少认
// （多丢一份本地副本，只损失补传机会）也不扩大 awaiting_upload 的产生面。
func isTransientRemoteWriteErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	for _, sentinel := range []error{io.ErrUnexpectedEOF, io.ErrClosedPipe, net.ErrClosed} {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return isTransientErrno(errno)
	}
	return false
}

// markLocalFailure 把**磁盘级**本地写错误回标到选盘器：该盘标记不可用（选盘器跳过），
// 后续写入走其它盘或 fail-open 直传；恢复依赖下一次成功的容量探测（`Pool.SetAvailable`）。
//
// 只对磁盘级错误（ENOSPC/EDQUOT/EROFS/EIO，见 storage_errno_*.go）生效：超单条目上限
// （ErrEntryTooLarge）之类是「本条目不可缓存」的局部信号，不代表整盘不可用。
func (c *CachedFS) markLocalFailure(h *WriteHandle, err error) {
	if c == nil || h == nil || h.pool == nil || err == nil || !isStorageUnavailableErr(err) {
		return
	}
	if merr := h.pool.MarkStorageUnavailable(h.storage); merr != nil {
		slog.Warn("缓存盘不可用标记失败（不阻断业务）", "volume", c.opts.Volume,
			"storage", h.storage, "error", merr)
		return
	}
	slog.Warn("缓存盘写入遇磁盘级错误，已标记不可用（等待容量探测恢复）",
		"volume", c.opts.Volume, "storage", h.storage, "error", err)
}

// stagedDeclaredSize 解析 staging 文件的声明大小：优先调用方给出的 size（>0），否则以文件
// 实测量为准（size<=0 = 未知）。stat 失败时原样返回（随后容量预检失败 ⇒ 直传）。
func stagedDeclaredSize(stagedPath string, size int64) int64 {
	if size > 0 {
		return size
	}
	info, err := os.Stat(stagedPath)
	if err != nil || !info.Mode().IsRegular() {
		return size
	}
	return info.Size()
}

// copyStagedInto 把 staging 文件复制进缓存中间文件，返回已复制字节数与是否成功。
//
// stagedPath 只读打开（实现方不得移动/删除/改写它）。onErr 在本地复制失败时被调用
// （可空）：用于把磁盘级错误回标为「该盘不可用」（与写穿 tee 同一处置）。
func copyStagedInto(stagedPath string, h *WriteHandle, onErr func(error)) (int64, bool) {
	f, err := os.Open(stagedPath)
	if err != nil {
		if onErr != nil {
			onErr(err)
		}
		return 0, false
	}
	defer func() { _ = f.Close() }()
	n, cerr := io.Copy(h, f)
	if cerr != nil {
		if onErr != nil {
			onErr(cerr)
		}
		return n, false
	}
	return n, true
}
