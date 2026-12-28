// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package backup 提供通用备份引擎（源任意 sync.FS → 目标任意 sync.FS）：
// 全量/增量（manifest 比较 size+mtime）+ 每文件可选校验 + 单文件错误隔离与重试 + 报告。
// P1 只做纯函数引擎层，不涉及路由/CLI/装配（见
// docs/archive/2026-09-24-backup-remote-volume.md 的片划分）。
package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/pipe"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// ManifestRel 是 manifest 的**默认键**（目标 FS 命名空间内，设计文档：<backup>/manifest.json）。
// 装配层可经 Options.ManifestRel/ManifestFS 把它移到**独立功能桶**（backup 桶）——
// 落在 user 桶时该键是用户 API 可读写路径（可被覆写/伪造 → 增量静默跳过）。
const ManifestRel = "backup/manifest.json"

// Options 控制一次备份。
type Options struct {
	Concurrent int      // 并发传输文件数；<=0 回落默认 4
	Verify     bool     // 传输后对目标 Stat 校验 size（防截断/静默损坏落盘）
	MaxRetries int      // 单文件写入失败重试次数（指数退避 100ms×2ⁿ；总尝试 = 1+MaxRetries）
	Exclude    []string // 排除 glob 模式（path.Match 语义，对齐 pkg/sync 的 ParseFilters）
	// ManifestRel 是 manifest 在 manifest 命名空间内的键（空 = ManifestRel 常量）。
	ManifestRel string
	// ManifestFS 是 manifest 的落盘 FS（nil = 与 dst 同一 FS）。装配层传入**独立功能桶**
	// FS（`<owner>/backup/`）后：manifest 不在用户 API 可寻址的用户桶，用户无法覆写/
	// 伪造/删除它（可信备份正确性的前提）；备份数据仍写 dst，不受影响。
	ManifestFS syncpkg.FS
}

// manifestTarget 归一 manifest 的落盘 FS 与键（零值 Options = 旧行为：与 dst 同 FS）。
func (o Options) manifestTarget(dst syncpkg.FS) (syncpkg.FS, string) {
	fs := o.ManifestFS
	if fs == nil {
		fs = dst
	}
	rel := o.ManifestRel
	if rel == "" {
		rel = ManifestRel
	}
	return fs, rel
}

// concurrency 归一化并发数（默认 4）。
func (o Options) concurrency() int {
	if o.Concurrent <= 0 {
		return 4
	}
	return o.Concurrent
}

// FileError 是单文件失败记录（不中断整体备份）。
type FileError struct {
	Path string
	Err  error
}

// Report 是一次备份的结果报告。
type Report struct {
	Files     int         // 成功传输的文件数
	Bytes     int64       // 成功传输的字节数
	Skipped   int         // 因 manifest 命中（size+mtime 相同）或符号链接而跳过的文件数
	Failed    int         // 失败文件数（含校验失败与 manifest 写失败）
	Errors    []FileError // 失败明细
	Truncated bool        // ctx 取消/超时：仅部分完成
}

// manifestEntry 是 manifest 中单文件条目（rel → size+mtime）。
type manifestEntry struct {
	Size  int64 `json:"size"`
	MTime int64 `json:"mtime"`
}

// manifestFile 是目标卷 <backup>/manifest.json 的结构。
// Checksum 是 Files 的规范校验和（键排序后逐条 rel/size/mtime 哈希）——用于识别
// 截断/半写/被覆写/被伪造的 manifest：不一致按**全量重扫**处理，绝不据此跳过文件。
type manifestFile struct {
	Files    map[string]manifestEntry `json:"files"`
	Checksum string                   `json:"checksum,omitempty"`
}

// readManifest 读取目标现有 manifest；不存在 → 空；损坏/校验和不符 → Warn + 全量重扫
// （不中断备份，绝不把不可信 manifest 当增量依据）。
func readManifest(ctx context.Context, fs syncpkg.FS, key string) map[string]manifestEntry {
	rc, err := fs.OpenRead(ctx, key)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("备份 manifest 读取失败，按全量重扫", "path", key, "error", err)
		}
		return map[string]manifestEntry{}
	}
	defer rc.Close()
	var m manifestFile
	if err := json.NewDecoder(rc).Decode(&m); err != nil {
		slog.Warn("备份 manifest 损坏，按全量重扫", "path", key, "error", err)
		return map[string]manifestEntry{}
	}
	if m.Files == nil {
		m.Files = map[string]manifestEntry{}
	}
	// 完整性自校验：缺校验和/不符 ⇒ 不可信（旧版本 manifest 无 checksum 也走全量重扫，
	// 一次性代价换「绝不据不可信 manifest 漏备份」）。
	if want := manifestChecksum(m.Files); m.Checksum != want {
		slog.Warn("备份 manifest 校验和不符（截断/覆写/伪造），按全量重扫",
			"path", key, "checksum", m.Checksum, "expect", want)
		return map[string]manifestEntry{}
	}
	return m.Files
}

// manifestChecksum 计算 Files 的规范校验和：键排序后逐条 `len(rel)␀rel␀size␀mtime` 哈希。
// 不依赖 map 迭代顺序（同内容恒同和），供读侧校验与写侧生成共用。
func manifestChecksum(files map[string]manifestEntry) string {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		e := files[k]
		fmt.Fprintf(h, "%d:%s\x00%d\x00%d\n", len(k), k, e.Size, e.MTime)
	}
	return hex.EncodeToString(h.Sum(nil))
}

var manifestTmpSeq atomic.Uint64

// writeManifest 原子写 manifest（tmp 写入 + Rename 替换，对齐 DedupStore.save 模式）+ 写校验和。
// tmp 键必须唯一（旧实现固定 key+".tmp"：并发备份同一目标会互相覆盖/先 Rename 删除临时文件，
// 后到 Rename ENOENT 失败）；失败时清理自己创建的 tmp。
func writeManifest(ctx context.Context, fs syncpkg.FS, key string, files map[string]manifestEntry) error {
	m := manifestFile{Files: files, Checksum: manifestChecksum(files)}
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("序列化 manifest 失败: %w", err)
	}
	tmp := fmt.Sprintf("%s.tmp.%d.%d", key, time.Now().UnixNano(), manifestTmpSeq.Add(1))
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, tmp, bytes.NewReader(data), int64(len(data)), 0); err != nil {
		cleanupManifestTmp(ctx, fs, tmp)
		return fmt.Errorf("写 manifest 临时文件失败: %w", err)
	}
	if err := fs.Rename(ctx, tmp, key); err != nil {
		cleanupManifestTmp(ctx, fs, tmp)
		return fmt.Errorf("原子替换 manifest 失败: %w", err)
	}
	return nil
}

// cleanupManifestTmp 清理失败的 manifest 临时文件；清理失败只 Warn（不覆盖主错误）。
func cleanupManifestTmp(ctx context.Context, fs syncpkg.FS, tmp string) {
	if err := fs.Delete(ctx, tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("清理备份 manifest 临时文件失败", "path", tmp, "error", err)
	}
}

// Run 执行一次备份：walk 源（ListDir 递归）→ manifest 比对（size+mtime 相同 skip）
// → OpenRead → dst.WriteFile（失败按 MaxRetries 指数退避重试）→ Verify 时对端 Stat
// 校验 size → 更新 manifest（原子写）→ 报告。
//
// 单文件失败不中止整体（记 Failed + FileError 继续）；ctx 取消/超时返回已拷贝部分
// 并标记 Truncated。符号链接跳过（按逻辑文件备份，见设计文档风险节）。
func Run(ctx context.Context, src, dst syncpkg.FS, opts Options) (*Report, error) {
	rep := &Report{}
	if err := ctx.Err(); err != nil {
		rep.Truncated = true
		return rep, nil
	}
	filters := syncpkg.ParseFilters(nil, opts.Exclude)
	mfs, mkey := opts.manifestTarget(dst)
	entries, err := syncpkg.WalkEntries(ctx, src, "", true, false, filters)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			rep.Truncated = true
			return rep, nil
		}
		return nil, fmt.Errorf("枚举源失败: %w", err)
	}

	prev := readManifest(ctx, mfs, mkey)
	next := map[string]manifestEntry{}

	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, opts.concurrency())
	w := &backupWorker{ctx: ctx, src: src, dst: dst, opts: opts, rep: rep, mu: &mu, prev: prev, next: next, sem: sem, wg: &wg}

	for i := range entries {
		e := entries[i]
		if !w.processBackupEntry(&e) {
			break
		}
	}
	wg.Wait()

	// ctx 取消/超时：无论各 worker 走了哪条路径（sem 抢占后 transferFile 返回 ctx 错误，
	// 或 select 走 ctx.Done 分支），统一标记 Truncated 并返回已拷贝部分。
	mu.Lock()
	if ctx.Err() != nil {
		rep.Truncated = true
	}
	mu.Unlock()
	if rep.Truncated {
		return rep, nil
	}
	if merr := writeManifest(ctx, mfs, mkey, next); merr != nil {
		recordBackupResult(rep, &mu, 0, 1, FileError{Path: mkey, Err: merr})
	}
	return rep, nil
}

// recordBackupResult 原子累加报告计数并追加单文件错误明细。
func recordBackupResult(rep *Report, mu *sync.Mutex, files, failed int, fe FileError) {
	mu.Lock()
	rep.Files += files
	rep.Failed += failed
	if fe.Path != "" || fe.Err != nil {
		rep.Errors = append(rep.Errors, fe)
	}
	mu.Unlock()
}

// manifestHit 判断 manifest 命中（size+mtime 相同 → 增量跳过）。
func manifestHit(prev map[string]manifestEntry, path string, size, mtime int64) (manifestEntry, bool) {
	pe, ok := prev[path]
	if !ok || pe.Size != size || pe.MTime != mtime {
		return manifestEntry{}, false
	}
	return pe, true
}

// backupWorker 是备份遍历的共享工作上下文（S107：收敛 processBackupEntry 等 11 参数
// 为结构体；ctx/src/dst/opts/rep/mu/next/sem/wg 在遍历全程不变）。
type backupWorker struct {
	//nolint:containedctx // S8242 已评估：单次 Run 作用域共享 ctx（遍历生命周期），非请求作用域——与下行 NOSONAR 双抑制
	ctx  context.Context // NOSONAR: S8242 — 单次 Run 的作用域共享 ctx（遍历生命周期），S107 收敛后的字段，非请求作用域
	src  syncpkg.FS
	dst  syncpkg.FS
	opts Options
	rep  *Report
	mu   *sync.Mutex
	prev map[string]manifestEntry
	next map[string]manifestEntry
	sem  chan struct{}
	wg   *sync.WaitGroup
}

// processBackupEntry 处理单个枚举条目：空目录补建 / 符号链接跳过 / manifest 命中跳过 /
// 其余异步传输。返回 false 表示 ctx 已取消（调用方终止遍历）。
func (w *backupWorker) processBackupEntry(e *syncpkg.Entry) bool {
	ctx := w.ctx
	if err := ctx.Err(); err != nil {
		w.mu.Lock()
		w.rep.Truncated = true
		w.mu.Unlock()
		return false
	}
	if e.IsDir {
		// 空目录：在目标补建（WriteFile 已隐式创建父目录，这里只处理叶子空目录）。
		if derr := w.dst.MakeDir(ctx, e.Path); derr != nil {
			recordBackupResult(w.rep, w.mu, 0, 1, FileError{Path: e.Path, Err: fmt.Errorf("创建目录失败: %w", derr)})
		}
		return true
	}
	if e.IsSymlink {
		w.mu.Lock()
		w.rep.Skipped++
		w.mu.Unlock()
		return true
	}
	if pe, ok := manifestHit(w.prev, e.Path, e.Size, e.MTime); ok && w.targetStillMatches(e) {
		// manifest 命中（size+mtime 相同）且目标仍存在/大小一致 → 增量跳过；条目保留到新 manifest。
		// 必须持锁：并发 worker goroutine 也会写 w.next（不持锁 = concurrent map writes
		// → 运行时 fatal 直接终止进程）。
		w.mu.Lock()
		w.next[e.Path] = pe
		w.rep.Skipped++
		w.mu.Unlock()
		return true
	}
	w.startBackupTransfer(e)
	return true
}

// targetStillMatches 在 manifest 命中后复核目标侧仍存在且 size 一致：manifest 只证明
// 「上次备份过」；目标文件可能被删除/截断/覆盖写，仅凭 manifest 跳过会让备份永久缺失
// （看似成功但目标无该文件）。只比 size（外部卷可能不保留源 mtime，不能据此误判重传）。
func (w *backupWorker) targetStillMatches(e *syncpkg.Entry) bool {
	se, err := w.dst.Stat(w.ctx, e.Path)
	if err != nil || se == nil || se.IsDir {
		return false
	}
	return se.Size == e.Size
}

// startBackupTransfer 异步传输单个文件：抢占并发信号量 → transferFile → 记录结果。
func (w *backupWorker) startBackupTransfer(e *syncpkg.Entry) {
	rel := e.Path
	w.wg.Go(func() {
		select {
		case w.sem <- struct{}{}:
		case <-w.ctx.Done():
			w.mu.Lock()
			w.rep.Truncated = true
			w.mu.Unlock()
			return
		}
		defer func() { <-w.sem }()
		if ferr := transferFile(w.ctx, w.src, w.dst, rel, e.Size, e.MTime, w.opts); ferr != nil {
			recordBackupResult(w.rep, w.mu, 0, 1, FileError{Path: rel, Err: ferr})
			return
		}
		w.mu.Lock()
		w.rep.Files++
		w.rep.Bytes += e.Size
		w.next[rel] = manifestEntry{Size: e.Size, MTime: e.MTime}
		w.mu.Unlock()
	})
}

// transferFile 传输单个文件：OpenRead → WriteFile（按 MaxRetries 指数退避重试）→
// Verify 时对端 Stat 校验 size。返回错误即该文件失败。
//
// 校验失败不重试：写入本身已成功，重试只会重复同一失败（篡改/持续损坏场景无意义）。
func transferFile(ctx context.Context, src, dst syncpkg.FS, rel string, size, mtime int64, opts Options) error {
	if err := transferWithRetry(ctx, src, dst, rel, size, mtime, opts.MaxRetries); err != nil {
		return err
	}
	if opts.Verify {
		return verifyTransferred(ctx, dst, rel, size)
	}
	return nil
}

// transferWithRetry 带指数退避重试的写入循环：总尝试 = 1+MaxRetries。
//
// 退避机制**收敛到 `pkg/pipe`**（此前本包自写一份 100ms×2ⁿ 循环；同一语义在仓库内
// 曾有 ≥5 份实现）—— pipe 保证退避可被 ctx 打断，且次数/倍率由 Policy 声明。
func transferWithRetry(ctx context.Context, src, dst syncpkg.FS, rel string, size, mtime int64, maxRetries int) error {
	pol := pipe.Policy{
		Attempts: maxRetries + 1, // 总尝试 = 1 + MaxRetries（与原实现一致）
		Base:     100 * time.Millisecond,
		Factor:   2,
	}
	if err := pipe.Retry(ctx, pipe.Env{}, pol, func(ctx context.Context, _ int) error {
		return writeOnce(ctx, src, dst, rel, size, mtime)
	}); err != nil {
		return fmt.Errorf("写入目标失败: %w", err)
	}
	return nil
}

// verifyTransferred Verify 校验：对端 Stat 比对 size（防截断/静默损坏落盘）。
func verifyTransferred(ctx context.Context, dst syncpkg.FS, rel string, size int64) error {
	se, verr := dst.Stat(ctx, rel)
	if verr != nil {
		return fmt.Errorf("校验失败: %w", verr)
	}
	var got int64
	if se != nil {
		got = se.Size
	}
	if got != size {
		return fmt.Errorf("校验失败（目标大小 %d != 源 %d）", got, size)
	}
	return nil
}

// writeOnce 单次写入尝试：每次重试重新打开源（前一次失败可能已耗尽 reader）。
func writeOnce(ctx context.Context, src, dst syncpkg.FS, rel string, size, mtime int64) error {
	rc, err := src.OpenRead(ctx, rel)
	if err != nil {
		return fmt.Errorf("打开源文件失败: %w", err)
	}
	defer rc.Close()
	return dst.WriteFile(ctx, syncpkg.LogicalKey{}, rel, rc, size, mtime)
}
