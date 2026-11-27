// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cachedfs_write.go 实现远程卷缓存的**同步写穿**（设计 §8.3/§8.4）。
//
// 三条不可协商的语义：
//  1. **流水线双写**：源流经容错 tee 同时喂给远端 inner 与本地缓存中间文件——绝不
//     「先整份写本地再读回上传」（整文件二次拷贝 / 2× 磁盘峰值）。本地与远端消费同一份字节。
//  2. **本地失败不中断远端**：本地盘 ENOSPC/EIO/超过单条目上限只放弃本地副本（容错 tee
//     不把本地错误返回给源消费方），远端照常收到完整内容。
//  3. **已消费输入后绝不回退直传**：fail-open 直连 inner 只在「尚未消费任何字节」时成立
//     （池不可用 / 策略 nocache / 容量预检或选盘失败）。一旦把 tee 交给 inner，回退只会把
//     已被读走的流再次交出去——那正是截断型缺陷的形态。
//
// 条目收敛（远端写结束后，见 settleTeeWrite）：
//   - 远端成功 + 本地完整 ⇒ fsync + rename 转 `clean`（写穿正常路径不需要 local_only）；
//   - 远端失败 + 本地完整 ⇒ `local_only`（唯一的本地副本；补传流程按状态库扫描收口，
//     见任务 14），原样返回远端错误；
//   - 其余 ⇒ Abort 中间文件（本地不完整时不留下半份缓存），原样返回远端错误。
//
// 覆盖写：进入写穿事务后先失效同路径旧条目（完整条目 + 全部窗口部分条目），避免写穿成功后
// 仍命中旧副本。失效放在 BeginWrite 之后：预检/选盘失败时旧条目保持可用。
package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// WriteFile 实现**流水线写穿**：源流经容错 tee 同时喂给远端 inner 与本地缓存中间文件。
//
// 失败语义见文件头；返回的错误恒为 inner 的原始错误（本地缓存问题从不升级为业务错误）。
func (c *CachedFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, size, mtime int64) error {
	h, ok := c.beginTeeWrite(p, size)
	if !ok {
		// 尚未消费任何输入 ⇒ 允许 fail-open 直传（§8.4 唯一允许的降级点）。
		err := c.inner.WriteFile(ctx, key, p, r, size, mtime)
		if err == nil {
			// 直传成功同样要让旧缓存让位：否则最长 ttl_verify 内会读到旧副本。
			c.invalidate(p)
		}
		return err
	}
	tee := &writethroughTee{src: r, h: h}
	err := c.inner.WriteFile(ctx, key, p, tee, size, mtime)
	c.settleTeeWrite(h, tee, size, err)
	return err
}

// WriteIfAbsent 实现「目标唯一」写穿。
//
// **先探测能力**：inner 未实现 `sync.WriteIfAbsent` 时立即返回 ErrUnsupported 且
// **不消费 reader**——调用方（pkg/transfer、pkg/cloud）据此回落 `Stat + WriteFile`；
// 若这里先消费再报「未实现」，回落分支只会拿到已耗尽的流（静默写空文件）。
//
// inner 返回 (false, nil)（目标已存在）时，本地完整副本仍标 `clean`：调用方语义是
// 「本节点判定目标不存在才调用」，返回已存在即判定为幂等命中（目标内容即本次内容），
// 本地副本因此可继续参与读加速（设计 §8.3.3「以远端为准」）。
func (c *CachedFS) WriteIfAbsent(ctx context.Context, p string, r io.Reader, size, mtime int64) (bool, error) {
	w, ok := c.inner.(syncpkg.WriteIfAbsent)
	if !ok {
		return false, fmt.Errorf("CachedFS: 底层未实现 WriteIfAbsent: %w", syncpkg.ErrUnsupported)
	}
	h, cacheable := c.beginTeeWrite(p, size)
	if !cacheable {
		written, err := w.WriteIfAbsent(ctx, p, r, size, mtime)
		if err == nil && written {
			c.invalidate(p)
		}
		return written, err
	}
	tee := &writethroughTee{src: r, h: h}
	written, err := w.WriteIfAbsent(ctx, p, tee, size, mtime)
	c.settleTeeWrite(h, tee, size, err)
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
	declared := stagedDeclaredSize(stagedPath, size)
	h, cacheable := c.beginTeeWrite(relPath, declared)
	var copied int64
	copiedOK := false
	if cacheable {
		copied, copiedOK = copyStagedInto(stagedPath, h)
	}
	err := sp.WriteFromStagedPath(ctx, relPath, stagedPath, size, mtime)
	if !cacheable {
		if err == nil {
			c.invalidate(relPath)
		}
		return err
	}
	complete := copiedOK && (declared <= 0 || copied == declared)
	c.settleStagedWrite(h, copied, complete, err)
	return err
}

// beginTeeWrite 尝试开启一次缓存写穿事务（**不消费任何输入流**）。
//
// 返回 (h, true) 表示进入写穿路径；返回 (nil, false) 表示本次不缓存且**未消费输入**，
// 调用方必须直接透传 inner（§8.4 的 fail-open 边界）。
//
// 顺序：运行期开关/池可用 → 策略与路径安全 → 容量预检（Reserve）→ 选盘 + 预留 + 建中间
// 文件（BeginWrite）→ 覆盖写的旧条目失效。所有失败都在消费前返回 false，不改变 inner 语义。
func (c *CachedFS) beginTeeWrite(p string, size int64) (*WriteHandle, bool) {
	if !c.cacheUsable() {
		return nil, false
	}
	ref, ok := c.cacheableRef(p, size)
	if !ok {
		return nil, false
	}
	// 容量预检：不占位，只判断「值不值得进入缓存写路径」（单条目上限 / 水位 / 盘空间）。
	// 负 size（未知）预检必然失败 ⇒ 直传，不在这里猜实际大小。
	if err := c.pool.Reserve(size); err != nil {
		return nil, false
	}
	h, err := c.pool.BeginWrite(ref, size)
	if err != nil {
		return nil, false
	}
	// 覆盖写：旧条目在写入前失效（否则写穿成功后仍可能命中旧副本）。放在 BeginWrite 之后：
	// 预检/选盘失败时旧条目保持可用（fail-open 只放弃本次缓存，不牺牲既有副本）。
	c.invalidate(p)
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
	src io.Reader
	h   *WriteHandle

	mu          sync.Mutex
	written     int64
	localFailed bool
	sawEOF      bool
}

// Read 实现 io.Reader：源的字节原样返回，本地写入错误只标记不传播。
func (t *writethroughTee) Read(p []byte) (int, error) {
	n, err := t.src.Read(p)
	t.mu.Lock()
	if n > 0 && !t.localFailed {
		if _, werr := t.h.Write(p[:n]); werr != nil {
			t.localFailed = true // 本地盘失败：只放弃本地副本，不中断远端流
		} else {
			t.written += int64(n)
		}
	}
	if errors.Is(err, io.EOF) {
		t.sawEOF = true
	}
	t.mu.Unlock()
	return n, err
}

// localComplete 报告本地中间文件是否包含完整内容（可安全转正）。
//
// 判据：本地从未失败，且要么源已读到 EOF，要么已写满调用方声明的大小（size<=0 = 未知，
// 只能靠 EOF 判定）。严格判据避免把截断内容持久化为 clean/local_only。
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
func (c *CachedFS) settleTeeWrite(h *WriteHandle, t *writethroughTee, declared int64, remoteErr error) {
	if h == nil {
		return
	}
	complete := t.localComplete(declared)
	written := t.bytesWritten()
	switch {
	case remoteErr == nil && complete:
		if err := h.Commit(written, StateClean); err != nil {
			// 远端已成功：缓存转正失败只影响命中率，绝不能升级为业务错误。
			slog.Warn("缓存写穿转正失败（远端已成功，不影响业务）", "volume", c.opts.Volume, "error", err)
		}
	case remoteErr != nil && complete:
		// 远端失败但本地完整：唯一的本地副本转待补传（补传流程按状态库扫描 local_only）。
		if err := h.Commit(written, StateLocalOnly); err != nil {
			slog.Warn("缓存写穿本地副本转待补传失败", "volume", c.opts.Volume, "error", err)
			return
		}
		slog.Warn("写穿远端失败，本地副本转为待补传（local_only）", "volume", c.opts.Volume)
	default:
		// 本地未完整（本地盘失败 / 源被中断 / tee 未被读到底）：丢弃中间文件，不留半份缓存。
		h.Abort()
	}
}

// settleStagedWrite 收敛 staged 写穿的本地副本（语义同 settleTeeWrite）。
func (c *CachedFS) settleStagedWrite(h *WriteHandle, written int64, complete bool, remoteErr error) {
	switch {
	case remoteErr == nil && complete:
		if err := h.Commit(written, StateClean); err != nil {
			slog.Warn("缓存 staged 写穿转正失败（远端已成功，不影响业务）", "volume", c.opts.Volume, "error", err)
		}
	case remoteErr != nil && complete:
		if err := h.Commit(written, StateLocalOnly); err != nil {
			slog.Warn("缓存 staged 写穿本地副本转待补传失败", "volume", c.opts.Volume, "error", err)
			return
		}
		slog.Warn("staged 写穿远端失败，本地副本转为待补传（local_only）", "volume", c.opts.Volume)
	default:
		h.Abort()
	}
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
// stagedPath 只读打开（实现方不得移动/删除/改写它）。
func copyStagedInto(stagedPath string, h *WriteHandle) (int64, bool) {
	f, err := os.Open(stagedPath)
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()
	n, cerr := io.Copy(h, f)
	if cerr != nil {
		return n, false
	}
	return n, true
}
