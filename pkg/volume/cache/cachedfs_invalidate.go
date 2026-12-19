// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 写段落地与失效（storePart/Rename/Delete/invalidate*/Invalidate*）（cachedfs.go 拆分，2026-12，纯搬移）。
package cache

import (
	"context"
	"errors"
	stdfs "io/fs"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// warnDue 判断节流时间戳 last 是否允许在 now（UnixNano）发出一次告警；
// 允许时原子推进 last，保证并发调用最多一个获得许可。
func warnDue(last *atomic.Int64, now int64) bool {
	l := last.Load()
	return now-l > int64(time.Minute) && last.CompareAndSwap(l, now)
}

func (c *CachedFS) warnNoWritableStorage(partRef EntryRef, err error) {
	if c == nil || err == nil {
		return
	}
	if !warnDue(&c.storeWarnAt, time.Now().UnixNano()) {
		return
	}
	slog.Warn("cache: 无可写缓存盘（窗口不落盘，读取将持续回源；提高 cache_pools max_bytes 或等待淘汰）",
		"volume", c.opts.Volume, "path", partRef.Path, "error", err)
}

func (c *CachedFS) warnStorePartFailure(partRef EntryRef, op string, err error) {
	if c == nil || err == nil {
		return
	}
	if errors.Is(err, ErrNoStorage) {
		c.warnNoWritableStorage(partRef, err)
		return
	}
	if !warnDue(&c.storeFailWarnAt, time.Now().UnixNano()) {
		return
	}
	slog.Warn("cache: 窗口落盘失败（本次不缓存，读取回源）",
		"volume", c.opts.Volume, "path", partRef.Path, "op", op, "error", err)
}

// storePart 把对齐窗口数据落为部分条目（fail-open：任何失败只放弃缓存）。
func (c *CachedFS) storePart(partRef EntryRef, data []byte) {
	pool := c.currentPool()
	if pool == nil {
		return
	}
	h, err := pool.BeginWrite(partRef, int64(len(data)))
	if err != nil {
		slog.Debug("cache: 窗口落盘分配失败（本次不缓存）", "volume", c.opts.Volume,
			"path", partRef.Path, "bytes", len(data), "error", err)
		c.warnStorePartFailure(partRef, "begin", err)
		return
	}
	if _, werr := h.Write(data); werr != nil {
		slog.Debug("cache: 窗口落盘写失败（本次不缓存）", "volume", c.opts.Volume,
			"path", partRef.Path, "bytes", len(data), "error", werr)
		c.warnStorePartFailure(partRef, "write", werr)
		if isStorageUnavailableErr(werr) {
			_ = pool.MarkStorageUnavailable(h.storage)
		}
		h.Abort()
		return
	}
	// Commit 失败时数据可能已转正（由启动重建兜底），Abort 幂等。
	if cerr := h.Commit(int64(len(data)), StateClean); cerr != nil {
		slog.Debug("cache: 窗口落盘提交失败（本次不缓存）", "volume", c.opts.Volume,
			"path", partRef.Path, "bytes", len(data), "error", cerr)
		c.warnStorePartFailure(partRef, "commit", cerr)
	}
}

// 写路径（WriteFile / WriteIfAbsent / WriteFromStagedPath）是**同步写穿**，见
// cachedfs_write.go：源流经容错 tee 同时喂给远端与本地，远端成功转 clean、远端失败但
// 本地完整转 awaiting_upload（待补传）。

// Rename 透传改名，采用**前置 + 后置双失效**作用于目标前缀，源前缀在成功后失效。
//
// 为什么目标要失效两次（TOCTOU 闭合）：前置失效（设计 §8.5「to 旧条目先失效」）只覆盖
// 「改名开始前已存在的 to 旧缓存」；而前置失效与底层改名完成之间，并发读者可能按**旧 to**
// 回源并把内容重新回填为 clean 条目 ⇒ 改名成功后仍会命中陈旧 to。因此成功分支必须再失效
// 一次 to，把这段窗口内被回填的条目一并清掉。失败时不再失效 to 之外的东西：此时 to 内容
// 未变（改名未发生），多清一次只多一次回源，代价可忽略。
//
// **awaiting_upload 语义（Critical-1）**：前后两次前缀失效都只清 clean/unverified
// （`invalidateClean`）——底层操作**失败**时不能销毁目标路径上待补传的唯一本地副本。
// 只有底层**成功**后才追加一次**对象精确**的 `invalidateObject(to)`：此时远端 to 的内容
// 已被本次改名替换，旧的 awaiting_upload 描述的正是被替换掉的旧内容，必须清掉（否则本节点读到
// 陈旧数据）；而 `a` 与 `a/b` 是不同对象，对象精确语义不会误伤同前缀的其它路径。
//
// 不可反过来「先失效 from」——那会在改名失败时白白丢掉仍然有效的缓存，且 awaiting_upload
// 数据会失去可见性。
func (c *CachedFS) Rename(ctx context.Context, from, to string) error {
	c.invalidateClean(to)
	if err := c.inner.Rename(ctx, from, to); err != nil {
		return err
	}
	c.invalidateClean(to)   // 后置：清掉改名完成前被并发回填的 to 缓存（见上方 TOCTOU 说明）
	c.invalidateObject(to)  // 对象精确：远端 to 已被本次改名替换，旧 awaiting_upload 必须让位
	c.invalidateClean(from) // 保留源路径上仍待补传的 awaiting_upload
	return nil
}

// Delete 透传删除；远端确认删除（或远端本就不存在）后失效本地 **clean/unverified** 条目。
//
// 顺序不可颠倒（数据安全）：远端删除**失败**时必须保留本地副本（尤其 `awaiting_upload`
// 尚未上传的数据），否则会出现「远端没有、本地也删了」的丢失。
//
// 幂等（任务 12b）：inner 返回 `fs.ErrNotExist` 视为**成功**——远端对象已被带外删除时，
// 本地 `clean` 条目正是需要清理的残留，不看这条分支会在缓存里永久占位直到核对/重建。
//
// **`awaiting_upload` 不被删除路径清除**（任务 13-I2 闭口）：它是尚未上传的**唯一本地副本**，
// 而调用方（如 `pkg/transfer.writeUnique` 的写失败自清）会把 `Delete` 当作失败清理手段——
// 若这里连带删除 awaiting_upload，唯一副本就被抹掉（数据丢失）。awaiting_upload 只能由补传成功
// （转 clean）或用户显式 force purge（`Invalidate` / 整卷删除，走 `InvalidatePrefix`）处置。
func (c *CachedFS) Delete(ctx context.Context, p string) error {
	err := c.inner.Delete(ctx, p)
	if err == nil {
		c.invalidateClean(p)
		return nil
	}
	if !errors.Is(err, stdfs.ErrNotExist) {
		return err
	}
	// 远端本就不存在 ⇒ 删除目标状态已满足，清掉本地 clean 残留后按成功返回。
	c.invalidateClean(p)
	return nil
}

// invalidateAfterPassthrough 是本层**放弃缓存写穿、把内容完全交给 inner 直传**成功后的
// 统一收尾：按**对象精确**语义失效该远端对象在缓存里的全部条目（整文件 + 全部窗口部分
// 条目，**含 `awaiting_upload`**）。
//
// 为什么必须连 `awaiting_upload` 一起清（而不是"保留唯一副本"）：本次写入**已在远端成功**，
// 该对象此刻的内容由本次字节决定；同路径遗留的 `awaiting_upload` 描述的是**旧内容**：① 读侧仍
// 会命中它（`OpenRead` 不看状态、直接读本地），返回已被覆盖的旧字节；② 补传流程会在远端正
// 常时把它当作"待补传副本"，把远端最新成功写入静默回滚；③ `Stat` 会继续为该路径合成旧
// 大小 —— 而外层 `trusted` 的写后交叉校验（`metaContentMatches`）正是用 `Stat` 复核，
// 于是刚写好的正确 sidecar 被判"主文件与 meta 不一致"而删除，该对象从此无校验（实测复现，
// 回归见 `pkg/volume/trusted/cache_meta_verify_test.go`）。
//
// 为什么不再按前缀清（旧实现顺带调了 `invalidateClean(p)`）：`p` 与 `p/xxx` 在对象存储里
// 是**不同对象**，写 `p` 不改变 `p/xxx` 的内容 ⇒ 那些条目仍然有效，动它们只会白白损失命中率。
//
// 对象精确（而非前缀）语义保证不误伤 `a/b` 这类同前缀的其它对象。
// 失效本身是 best-effort：缓存问题从不升级为业务错误（本次远端写入已成功）。
//
// **成本控制**：`InvalidateObject` 是状态库的 O(条目数) 遍历。直传路径在池打满
// （`Reserve` 持续失败）时会**每次上传都走到这里**，40 万条目的池上不可接受 ⇒ 先用
// **文件级索引**（`Store.KeyCountForFile`，O(1)）判该对象是否有任何条目（完整条目 + 全部
// 窗口部分条目），没有就直接返回。策略拒绝 / 首写等直传主流场景本就无条目。
func (c *CachedFS) invalidateAfterPassthrough(p string) {
	c.sizeCache.invalidatePrefix(p)
	pool := c.currentPool()
	if pool == nil {
		return
	}
	trimmed := strings.Trim(p, "/")
	if pool.keyCountForPath(c.opts.Volume, trimmed) == 0 {
		return // 该对象在缓存里没有任何条目：无需失效
	}
	if _, err := pool.InvalidateObject(c.opts.Volume, trimmed); err != nil {
		slog.Warn("缓存对象失效失败（不阻断业务）", "volume", c.opts.Volume, "path", p, "error", err)
	}
}

// invalidateClean 只失效 p 前缀的 clean/unverified 条目，**保留 awaiting_upload**（best-effort）。
//
// 用于删除类路径（`Delete`）：删除请求只作用于可丢弃的缓存副本，待补传的唯一副本
// 由补传流程或显式 force purge 处置。也是写面**前置失效**的统一形态（覆盖写、改名/复制/
// 移动的目标、RegisterMeta 前）：底层操作可能失败，失败时不得销毁目标路径上的唯一副本。
func (c *CachedFS) invalidateClean(p string) {
	c.sizeCache.invalidatePrefix(p)
	pool := c.currentPool()
	if pool == nil {
		return
	}
	if _, err := pool.InvalidateCleanPrefix(c.opts.Volume, strings.Trim(p, "/")); err != nil {
		slog.Warn("缓存 clean 前缀失效失败（不阻断业务）", "volume", c.opts.Volume, "path", p, "error", err)
	}
}

// Invalidate 显式失效 p 前缀的缓存并返回错误（**强一致入口 / force purge**）。
//
// 供装配层在「内容已被本层不可见的方式替换」时使用（如 presign 直传完成后 settle），
// 与内部 best-effort 失效共用同一实现；缓存未启用（pool==nil）时为空操作。
// **含 awaiting_upload**：这是用户显式清理入口，其在设计 §7 中优先于 awaiting_upload 保护。
func (c *CachedFS) Invalidate(p string) error {
	c.sizeCache.invalidatePrefix(p)
	pool := c.currentPool()
	if pool == nil {
		return nil
	}
	return pool.InvalidatePrefix(c.opts.Volume, strings.Trim(p, "/"))
}

// InvalidateObject 精确失效 p 这个**远端对象**的全部缓存条目（整文件 + 全部窗口部分条目，
// **含 awaiting_upload**），不影响同前缀下的其它路径（对象存储里 `a` 与 `a/b` 可同时是不同对象）。
//
// 用于「该对象在远端的内容已不由本层写入决定」的场景：`WriteIfAbsent` 返回「已存在」
// （本次字节被远端拒绝）时，同 ref 的 awaiting_upload 描述的是被拒绝的字节，必须清掉，否则
// 幂等读回会命中它而把真实冲突当成已交付。
func (c *CachedFS) InvalidateObject(p string) error {
	c.sizeCache.invalidatePath(p)
	pool := c.currentPool()
	if pool == nil {
		return nil
	}
	_, err := pool.InvalidateObject(c.opts.Volume, strings.Trim(p, "/"))
	return err
}

// InvalidateCachedObject 实现 `syncpkg.CacheInvalidator`（带 ctx 的能力形态）：
// 供**卷层**在检测到「缓存返回的数据解密/校验失败」时调用，使该对象缓存失效 ⇒
// 下一次读必然 miss ⇒ 回源拿正确数据（缓存是加速层，损坏应表现为 miss 而非读失败）。
//
// 为什么单独一个方法：既有 `InvalidateObject(p string)` 无 ctx（历史 API，装配层已用），
// 能力接口统一带 ctx；两者共用同一实现，不引入第二套语义。
func (c *CachedFS) InvalidateCachedObject(ctx context.Context, p string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.InvalidateObject(p)
}

// invalidateObject 是 InvalidateObject 的 best-effort 版本（失败仅告警）。
func (c *CachedFS) invalidateObject(p string) {
	if err := c.InvalidateObject(p); err != nil {
		slog.Warn("缓存对象失效失败（不阻断业务）", "volume", c.opts.Volume, "path", p, "error", err)
	}
}

// ---- 条目身份与策略 ----

// wholeRef 返回 p 的完整条目身份（Owner = 路径首段：外部卷键空间 `<owner>/<bucket>/...`）。
func (c *CachedFS) wholeRef(p string) EntryRef {
	return EntryRef{Owner: ownerOf(p), Volume: c.opts.Volume, Path: p}
}

// refWithPart 返回 p 的窗口部分条目身份。
func refWithPart(ref EntryRef, win Part) EntryRef {
	return EntryRef{Owner: ref.Owner, Volume: ref.Volume, Path: ref.Path, Part: &win}
}

// 编译期断言：本装饰器必须转发「缓存条目失效」（R21/R24：聚合接口强制，漏转发编译期失败）。
var (
	_ syncpkg.CacheInvalidator = (*CachedFS)(nil)
)
