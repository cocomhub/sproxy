// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// WriteHandle（写句柄）与写请求校验（pool.go 拆分，2026-12，纯搬移）。
package cache

import (
	"errors"
	"fmt"
	"os"
	"path"
	"sync"
	"time"
)

// WriteHandle 是一次缓存写入事务：数据先落中间文件，Commit 时 fsync + rename
// 转正并记录条目；Abort 丢弃中间文件并释放预留。方法可被并发调用（内部加锁）。
type WriteHandle struct {
	pool    *Pool
	ref     EntryRef
	storage int
	// root 是本次事务所在盘的根句柄：中间文件创建/目标目录/rename/转正复核/Lstat 全部相对它
	// 执行（防根目录在启动后被替换为符号链接导致写入逃逸）。
	root *cacheRoot
	// finalRel/stagingRel 是相对盘根的 "/" 分隔物理名。
	finalRel   string
	stagingRel string
	file       *os.File
	resID      uint64
	// renameFn 是转正实现，恒为盘根句柄的 Rename（old/new 都是 root 相对名）；作为实例
	// 字段而非包级变量，使测试能在自己的句柄上注入 rename 失败（跨平台确定性覆盖该失败
	// 分支，且不影响并行用例）。
	renameFn func(oldRel, newRel string) error
	// maxBytes 是本次事务允许写入的硬上限（见 Pool.hardCapLocked）：声明大小 + 所选盘
	// 剩余额度，并受单条目上限约束。超出即 ErrEntryTooLarge（调用方 fail-open）。
	maxBytes int64
	// writeFn 覆盖中间文件写入实现（生产恒为 nil = 直接写 os.File）；仅测试用来注入
	// 本地盘错误（如 ENOSPC），以跨平台确定性覆盖「写失败 ⇒ 放弃本地副本」分支。
	// 与 renameFn 同一模式：实例字段而非包级变量，并行用例互不影响。
	writeFn func([]byte) (int, error)

	mu      sync.Mutex
	written int64
	done    bool
}

// Write 把 p 写入中间文件并累计字节数（超过硬上限返回 ErrEntryTooLarge，
// 不写入任何字节）。硬上限同时约束单条目大小与所选盘可用预算（见 maxBytes）。
func (h *WriteHandle) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		return 0, ErrWriteHandleDone
	}
	if int64(len(p)) > h.maxBytes-h.written {
		return 0, fmt.Errorf("%w: 已写 %d 字节、本次再写 %d 会超过上限 %d",
			ErrEntryTooLarge, h.written, len(p), h.maxBytes)
	}
	n, err := h.file.Write(p)
	if h.writeFn != nil {
		n, err = h.writeFn(p)
	}
	h.written += int64(n)
	return n, err
}

// Abort 放弃本次写入：关闭并删除中间文件、释放预留。幂等；Commit 之后为 no-op。
func (h *WriteHandle) Abort() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.abortLocked()
}

// abortLocked 执行 Abort 的实际清理（调用方须持有 h.mu）。成功后设置 done，
// 保证不会二次释放预留或误删已转正的文件。
func (h *WriteHandle) abortLocked() {
	if h.done {
		return
	}
	h.done = true
	if h.file != nil {
		_ = h.file.Close()
		h.file = nil
	}
	if h.stagingRel != "" {
		_ = h.root.h.Remove(h.stagingRel)
		// 中间文件删掉后其目录链通常变空（`.sproxy-staging/<卷>/<多层路径>.<nonce>.tmp`）。
		h.root.pruneEmptyParents(h.stagingRel)
	}
	h.pool.releaseReservation(h.resID)
	h.resID = 0
}

// finishFile 同步并关闭中间文件；两个错误合并返回（先 Sync 再 Close，关闭总是执行），
// 句柄置空以便后续清理路径不再重复关闭。调用方须持有 h.mu。
func (h *WriteHandle) finishFile() error {
	serr := h.file.Sync()
	cerr := h.file.Close()
	h.file = nil
	return errors.Join(serr, cerr)
}

// Commit 结束写入事务：fsync → 冲突重探 → rename 为完整物理名 → 记录条目（默认 clean）。
//
// state 为空串时按 StateClean 处理；写穿远端失败等场景由调用方显式传
// StateAwaitingUpload。size 是调用方声明的大小，仅要求非负；**条目大小以实际写入
// 字节数为准**（声明的 size 用于选盘预留估计，流式写入可能与之不同）。
//
// meta 是可选附加元信息（最多一个，见 CommitMeta），仅 StateAwaitingUpload 有意义：LocalHash
// 由调用方给出时按给出值记录，未给出时在读中间文件时补算（成本 = 一次本地顺序读，仅发生在
// 待补传条目上）；RemoteExisted 由调用方按「远端是否已存在该对象」给出（幽灵保护判据）。
//
// 防 TOCTOU：BeginWrite 的探测到这里的 rename 之间可能有外部进程在目标路径放下
// 外来文件；rename 前在句柄锁内**重跑一次冲突探测**，目标已存在且不属于本条目
// （状态库无该 ref 记录）⇒ 删中间文件并返回 ErrPathConflict，绝不覆盖。
//
// 并发语义（勿夸大）：**同一 ref 的并发写不串行化**——两次 Commit 谁最后 rename 谁生效
// （文件系统 rename 的原子替换），状态库记录也随之收敛到最后一次；读取内容与记录是否
// 一致由后台核对（ttl_verify）与远端语义最终收敛。**多进程**互斥由装配层的启动期
// filelock 保证（任务 12），本层不提供跨进程写锁。
//
// 状态落盘：`awaiting_upload` 提交**同步落盘**（唯一本地副本，崩溃窗口内也不能丢）；
// `clean` 等状态只把记录标脏（合并落盘由 flusher 周期执行，见 flush.go）；rename
// 成功而记录写入失败时返回错误并保留已转正的文件（启动重建会以 unverified 兜底），
// 不会回滚数据。
//
// 重建进行中返回 ErrRebuilding（此时不消费句柄：调用方须 Abort，中间文件与预留由
// Abort 释放；重建可能已清掉本句柄的中间文件，Abort 对「文件已不存在」幂等；若已在
// 重建开始前完成 rename，则文件保留、由重建登记为 unverified）。
func (h *WriteHandle) Commit(size int64, state State, meta ...CommitMeta) error {
	var m CommitMeta
	if len(meta) > 0 {
		m = meta[0]
	}
	if size < 0 {
		return ErrInvalidSize
	}
	if state == "" {
		state = StateClean
	}
	if !validState(state) {
		return fmt.Errorf("%w: %q", ErrInvalidState, state)
	}
	if h.pool.rebuilding.Load() {
		return ErrRebuilding
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		return ErrWriteHandleDone
	}
	if h.pool.isClosed() {
		// 池关闭会关闭盘根句柄：此后无法再落盘/rename，明确按 ErrPoolClosed 拒绝，
		// 不让调用方看到 "file already closed" 这类底层错误（语义仍是「本次不缓存」）。
		h.abortLocked()
		return ErrPoolClosed
	}
	if h.written > h.maxBytes {
		h.abortLocked()
		return ErrEntryTooLarge
	}
	if err := h.finishFile(); err != nil {
		h.abortLocked()
		return fmt.Errorf("cache: 落盘中间文件: %w", err)
	}
	if err := h.finalizeLocked(state, &m); err != nil {
		return err
	}
	return h.pool.commitEntry(h.buildEntry(state, m), h.takeResID())
}

// finalizeLocked 是 Commit 的重命名前/后物理阶段（调用方须持有 h.mu）：
// 补算 awaiting_upload 的 LocalHash、建目标目录、冲突重探、rename 转正。
func (h *WriteHandle) finalizeLocked(state State, m *CommitMeta) error {
	// awaiting_upload 的 LocalHash：调用方未给出时在中间文件仍在原位（rename 之前）时补算，
	// 保证 hash 描述的是本次转正的内容。补算失败不阻断（hash 为空 ⇒ 补传时按「无法
	// 证明一致」保守保留 awaiting_upload，方向安全）。
	if state == StateAwaitingUpload && m.LocalHash == "" {
		m.LocalHash = hashStagingFile(h.root, h.stagingRel)
	}
	// 建目录 + 冲突重探 + rename 必须整体重试：并发删除触发的空目录清理
	// （prune.go，keep 层级之上都会被删）可能在 mkdir 之后把父目录删掉，
	// 让 rename 报 ENOENT/EACCES —— 重建目录重试即可（见 retryMkdirThen）。
	var probeErr error
	if err := retryMkdirThen(h.root.h.MkdirAll, path.Dir(h.finalRel), func() error {
		_, owned := h.pool.store.Get(h.ref)
		if perr := probeConflict(h.root.h, h.ref.LocalName(), owned); perr != nil {
			probeErr = perr
			return perr // 语义拒绝：重试无意义，但 losing 循环会在首次即返回
		}
		if rerr := h.renameFn(h.stagingRel, h.finalRel); rerr != nil {
			return fmt.Errorf("cache: 转正中间文件 %q: %w", h.root.abs(h.finalRel), rerr)
		}
		return nil
	}); err != nil {
		h.abortLocked()
		if probeErr != nil {
			return probeErr
		}
		return err
	}
	// 自此文件已转正：失败路径不得再删除它（否则数据丢失）。
	h.done = true
	return nil
}

// buildEntry 由写句柄与元信息构造待入库条目。调用方须持有 h.mu（读 written）。
func (h *WriteHandle) buildEntry(state State, m CommitMeta) Entry {
	entry := Entry{
		Owner:    h.ref.Owner,
		Volume:   h.ref.Volume,
		Path:     h.ref.Path,
		Part:     h.ref.Part, // Entry.Part 是共享身份的一部分，不可变；Store.Put 内部深拷贝
		Size:     h.written,
		State:    state,
		Storage:  h.storage,
		AccessAt: time.Now().Unix(),
	}
	if state == StateAwaitingUpload {
		entry.LocalHash = m.LocalHash
		entry.RemoteExisted = m.RemoteExisted
	}
	if info, err := h.root.h.Lstat(h.finalRel); err == nil {
		// 与 sync.Entry.MTime 一致：纳秒（供 awaiting_upload 的 Stat 合成元信息）。
		entry.MTime = info.ModTime().UnixNano()
	}
	return entry
}

// takeResID 取出并清空预留 ID（无论入库成功与否都消费该预留，避免 Abort/Commit 竞态
// 导致重复释放）。调用方须持有 h.mu。
func (h *WriteHandle) takeResID() uint64 {
	resID := h.resID
	h.resID = 0
	return resID
}
