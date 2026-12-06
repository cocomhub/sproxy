// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// volume_cache_recover.go 是「awaiting_upload 补传与崩溃恢复」的**装配接线**（任务 14）：
//
// `pkg/volume/cache` 只定义 `RecoverManager.Recover(ctx)` 与 uploader/Stat 两个窄回调
// （不 import pkg/recovery——依赖倒置），本文件把它们包装成 `recovery.Legacy{Kind:"cache"}`
// 注册到统一恢复协调器（R37 唯一编排入口），在启动时触发补传。
//
// 两条硬约束（设计 §7「崩溃恢复」审查 P0-2/P1-4）：
//  1. **补传经完整装饰链**：uploader 走 `volSet.VolumeView(vol, ViewUser).WriteFile(...)`，
//     保证 capacity 账本 / trusted sidecar / volumestate 失效齐全——绝不拿原始卷 FS 直写
//     （否则账本/sidecar 与真实内容脱节）。**边界**：补传不经 `pkg/files` 域 ⇒ checksum
//     台账与审计事件不由本路径产生（台账由后续读路径/巡检回填，审计不登记）。
//  2. **幂等 Stat 不得走缓存视图**：`CachedFS.Stat` 会为 awaiting_upload 合成「本地大小」，
//     用它做补传前判定会恒「一致」⇒ 永不真正上传。故 Stat 经 `sync.Innermost(view)` 下探
//     到原始远端（那是远端事实的唯一来源）。
//
// 句柄生命周期：补传读源必须在**字节读完时立即关闭**（`closeAtSizeReader`），不能等
// `WriteFile` 返回——装饰链内的 `CachedFS` 会在远端写成功后把新副本 rename 到同一物理名，
// 而 Windows 的 `MoveFileEx(REPLACE_EXISTING)` 在目标仍有打开句柄时以「拒绝访问」失败
// （实测：即便句柄带 FILE_SHARE_DELETE 也不放行）。提前关闭使转正必然成功，避免每个补传
// 条目都留下一条「本地转正失败」的噪声告警。
//
// 恢复语义：单条/单池补传失败只影响该条（错误进统一恢复报告，条目原样保留，下次启动
// 重试）；缓存是加速层，补传问题**不得**阻断启动。

package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/recovery"
	"github.com/cocomhub/sproxy/pkg/server/scheduler"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// cacheRecoverStat 返回某个卷视图的补传幂等 Stat（下探原始远端 FS，不经缓存视图）。
//
// 约定与核对 worker（cacheVerifyStat）一致：远端不存在 ⇒ fs.ErrNotExist；mtime 恒 0
// （后端普遍无稳定 mtime，把抖动值当基线会让条目反复判陈旧）。
func cacheRecoverStat(view syncpkg.FS) cache.RecoverStatFunc {
	return func(ctx context.Context, _ string, rel string) (int64, int64, error) {
		e, err := syncpkg.Innermost(view).Stat(ctx, rel)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return 0, 0, fs.ErrNotExist
			}
			return 0, 0, err
		}
		if e == nil {
			return 0, 0, fs.ErrNotExist
		}
		return e.Size, 0, nil
	}
}

// cacheRecoverUploader 构造补传上传回调：只读打开本地缓存副本，经**完整用户视图**写回远端
// （capacity 账本 / trusted sidecar / volumestate 失效齐全；checksum 台账与审计不由本路径
// 产生，见文件头的边界说明）。
//
// ref.Path 是**卷内相对路径**（外部卷键空间 `<owner>/<bucket>/...`），与用户视图的 `rel`
// **同口径**（WriteFile 的参数保持 ref.Path）。LogicalKey 另按 storage 契约给出 Rel =
// 去掉 owner 首段后的 `bucket/...`（owner 由 Owner 字段承载，配额作用域按 Rel 前缀解析）；
// 零值 key 会被当作「未声明归属」而不记账（补传必须显式声明）。
func cacheRecoverUploader(views cacheVerifyViews) cache.UploadFunc {
	return func(ctx context.Context, ref cache.EntryRef, localPath string) error {
		view, ok := views.VolumeView(ref.Volume, registry.ViewUser)
		if !ok || view == nil {
			return fmt.Errorf("cache: 补传目标卷 %q 视图不可用", ref.Volume)
		}
		f, err := os.Open(localPath) // 只读；写入仍经视图
		if err != nil {
			return fmt.Errorf("cache: 打开本地缓存副本 %q: %w", localPath, err)
		}
		info, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return fmt.Errorf("cache: 读取本地缓存副本元信息 %q: %w", localPath, err)
		}
		src := &closeAtSizeReader{f: f, remaining: info.Size()}
		defer src.Close() // 兜底：inner 未读到声明大小就返回时也必须释放句柄
		// storage.LogicalKey 契约：Rel 是**用户可见相对路径**（含功能桶前缀，如 `user/dir/f`），
		// 不含 owner 首段（owner 由 Owner 字段承载，配额作用域按 Rel 最长前缀解析）。
		key := syncpkg.LogicalKey{Owner: ref.Owner, Rel: bucketRelOf(ref.Path)}
		if werr := view.WriteFile(ctx, key, ref.Path, src, info.Size(), info.ModTime().UnixNano()); werr != nil {
			return fmt.Errorf("cache: 补传写入远端 %q: %w", ref.Path, werr)
		}
		return nil
	}
}

// closeAtSizeReader 在**读满声明字节数**（或源 EOF）时立即关闭底层文件句柄。
//
// 为什么必须提前关闭：装饰链内的 `CachedFS` 在远端写成功后把新副本 rename 到同一物理名；
// Windows 上目标仍有打开句柄时 `MoveFileEx(REPLACE_EXISTING)` 会失败（见文件头）。补传读取
// 的总字节数由记录大小限定（调用方已复核物理大小一致），读满即关闭不改变交给 inner 的内容。
// 重复 Read 循环里 Close 幂等（sync.Once 语义由 closed 标记保证）。
type closeAtSizeReader struct {
	f         *os.File
	remaining int64
	closed    bool
}

// Read 读至多 len(p) 字节；耗尽声明大小或源 EOF 时关闭句柄（随后仍返回本次读到的字节）。
func (r *closeAtSizeReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, io.EOF
	}
	if r.remaining == 0 {
		// 空文件/已读满：直接 EOF（不得返回 (0,nil)——io.Copy 会把它当「无进展」空转）。
		r.Close()
		return 0, io.EOF
	}
	// 不读超声明大小：避免把并发追加的字节交给 inner（声明大小是远端对象应有的长度）。
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.f.Read(p)
	if r.remaining > 0 {
		r.remaining -= int64(n)
	}
	// 常规文件上「短读」即 EOF（os.File 只在 EOF/错误时返回 n < len(p)）；at-size 读满
	// 同样关闭。提前关闭是装饰链转正在 Windows 上成功的前提（见文件头）。
	if r.remaining == 0 || err != nil || n < len(p) {
		r.Close()
	}
	return n, err
}

// Close 关闭底层句柄（幂等）。
func (r *closeAtSizeReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	return r.f.Close()
}

// cacheRecoverLegacies 构造缓存 `awaiting_upload` 补传的恢复入口（无池/无卷视图 ⇒ nil）。
//
// 为什么一个 Kind 覆盖全部池：`recovery.Legacy` 按 Kind 互斥注册，恢复点只允许一个缓存
// 入口；入口内部按池各建 `RecoverManager`（各扫自己的状态库，避免跨池条目被上传到别的
// 卷），逐个执行并汇总。StatFunc 按条目 `ref.Volume` 解析对应卷视图（同池多卷也能路由）。
func (w *cacheWiring) cacheRecoverLegacies(views cacheVerifyViews) []recovery.Legacy {
	managers := w.cacheRecoverManagers(views)
	if managers == nil {
		return nil
	}
	return []recovery.Legacy{{
		Kind:    "cache",
		Recover: func(ctx context.Context) (int, error) { return runCacheRecover(ctx, managers) },
	}}
}

// cacheRecoverManagers 构造各池的补传管理器（**唯一构造点**：启动恢复与周期补传共用）。
//
// 为什么周期化（2026-12-04 用户裁定）：此前补传**只在进程启动时跑一轮** ⇒ 远端瞬时写失败
// 后若长期不重启，远端会持续缺数据（本地副本 `awaiting_upload` 占空间且不可淘汰）。
// `Recover` 本身已幂等、单条有 uploadTimeout、单条失败不中断其余，且 `pendingUploads`
// 只查 awaiting 条目（无条目时开销极低）⇒ 可安全周期执行。
//
// 每次调用**重新快照**池集合（运行期新建/删除池都能被下一轮看到），故返回的 managers
// 只对当轮有效。
func (w *cacheWiring) cacheRecoverManagers(views cacheVerifyViews) []*cache.RecoverManager {
	names, pools, ok := w.recoverPools()
	if !ok || views == nil {
		return nil
	}
	upload := cacheRecoverUploader(views)
	stat := cacheRecoverStatFor(views)
	hash := cacheRemoteHashFor(views)
	managers := make([]*cache.RecoverManager, 0, len(names))
	for _, name := range names {
		mgr := cache.NewRecoverManager(pools[name], upload)
		mgr.SetStatFunc(stat)
		mgr.SetRemoteHashFunc(hash)
		managers = append(managers, mgr)
	}
	return managers
}

// recoverPools 快照当前已打开且 wiring 未关闭的池（按名排序，结果确定）。
func (w *cacheWiring) recoverPools() (names []string, pools map[string]*cache.Pool, ok bool) {
	if w == nil {
		return nil, nil, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || len(w.pools) == 0 {
		return nil, nil, false
	}
	pools = make(map[string]*cache.Pool, len(w.pools))
	for name, pool := range w.pools {
		pools[name] = pool
		names = append(names, name)
	}
	sort.Strings(names) // 稳定顺序便于报告/测试断言
	return names, pools, true
}

// cacheRecoverStatFor 返回按卷路由的补传 Stat（每次调用按 ref.Volume 解析视图）。
//
// 同池多卷时各卷路由到自己的视图；闭包无共享可变状态，可被并发调用。
func cacheRecoverStatFor(views cacheVerifyViews) cache.RecoverStatFunc {
	return func(ctx context.Context, volume, rel string) (int64, int64, error) {
		view, ok := views.VolumeView(volume, registry.ViewUser)
		if !ok || view == nil {
			return 0, 0, fmt.Errorf("cache: 补传查询卷 %q 视图不可用", volume)
		}
		return cacheRecoverStat(view)(ctx, volume, rel)
	}
}

// bucketRelOf 去掉路径首段（owner），返回用户视图 rel（storage.LogicalKey.Rel 口径）。
func bucketRelOf(path string) string {
	if _, rest, ok := strings.Cut(path, "/"); ok {
		return rest
	}
	return path
}

// runCacheRecover 顺序执行各池补传并汇总（单池失败不阻断其余池）。
func runCacheRecover(ctx context.Context, managers []*cache.RecoverManager) (int, error) {
	total := 0
	var errs []error
	for _, mgr := range managers {
		n, err := mgr.Recover(ctx)
		total += n
		if err != nil {
			errs = append(errs, err)
		}
	}
	return total, errors.Join(errs...)
}

// tryRecoverVolume 在某个卷被缓存装饰后触发一次**按卷**补传（幂等、单飞、异步）。
//
// 为什么需要再触发（审查 Important-1）：启动恢复协调器在 `RegisterRoutes` 内**同步**执行，
// 而 secretdata / 封装 / 运行期用户卷在此之后才装配（`storeSecretDataSet` / `AttachAll` /
// `restoreUserVolumes`）。这些卷在启动恢复时视图不可用 ⇒ 其 `awaiting_upload` 恒失败且永不重试。
// 与核对 worker 的 `tryStartVerifyVolume` 同构：装饰完成后按卷补一次（失败只 Warn，缓存是
// 加速层，补传问题不得影响卷可用性）。
//
// 单飞：同一卷同时只跑一轮（`recoverInflight`），重复触发直接跳过——两轮内容相同、互相
// 幂等，重叠只白跑远端写。
func (w *cacheWiring) tryRecoverVolume(name string) {
	if w == nil || name == "" {
		return
	}
	w.mu.Lock()
	views := w.verifyViews
	closed := w.closed
	ctx := w.runCtx
	w.mu.Unlock()
	if closed || views == nil || ctx == nil {
		return
	}
	ex, ok := w.CacheBaseline(name)
	if !ok {
		return
	}
	pool := w.PoolByName(ex.Pool)
	if pool == nil {
		return
	}
	if !w.beginRecover(name) {
		return
	}
	// WaitGroup 的 Add 受 w.mu 串行化并与 closed 复检绑定：Close 在同一把锁内置 closed 后才
	// Wait ⇒ 这里若仍 closed==false，则 Add 必发生在 Wait 之前（不存在「Wait 之后 Add」）。
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		w.endRecover(name)
		return
	}
	w.recoverWG.Add(1)
	w.mu.Unlock()
	mgr := cache.NewRecoverManager(pool, cacheRecoverUploader(views))
	mgr.SetStatFunc(cacheRecoverStatFor(views))
	mgr.SetRemoteHashFunc(cacheRemoteHashFor(views))
	go func() {
		defer w.recoverWG.Done()
		defer w.endRecover(name)
		n, err := mgr.RecoverVolume(ctx, name)
		w.logRecoverResult(name, ex.Pool, n, err)
	}()
}

// logRecoverResult 统一按卷补传的结果日志：关闭/取消类错误降为 Debug（P3），
// 避免把正常收尾误报成远端错误；其余错误 Warn（条目保留，下次启动/装饰重试）。
func (w *cacheWiring) logRecoverResult(name, poolName string, recovered int, err error) {
	switch {
	case err == nil && recovered > 0:
		w.log.Info("缓存 awaiting_upload 补传完成", "volume", name, "pool", poolName, "recovered", recovered)
	case err == nil:
	case isRecoverShutdownErr(err):
		w.log.Debug("缓存补传被取消（关闭/超时，条目保留待下次重试）",
			"volume", name, "pool", poolName, "error", err)
	default:
		w.log.Warn("缓存 awaiting_upload 补传失败（条目保留，下次启动/装饰重试）",
			"volume", name, "pool", poolName, "error", err)
	}
}

// isRecoverShutdownErr 报告补传错误是否只是「关闭/取消」的收尾信号（非远端故障）。
//
// `os.ErrClosed` 是关闭期盘根句柄已关的正常竞态；`context.Canceled/DeadlineExceeded` 是
// 生命周期取消或单条上传 deadline 到点（条目保留，下一轮重试）。
func isRecoverShutdownErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, os.ErrClosed)
}

// beginRecover 尝试登记某卷的补传单飞名额；返回 false 表示已在跑（本次跳过）。
func (w *cacheWiring) beginRecover(name string) bool {
	w.recoverMu.Lock()
	defer w.recoverMu.Unlock()
	if w.recoverInflight == nil {
		w.recoverInflight = map[string]struct{}{}
	}
	if _, running := w.recoverInflight[name]; running {
		return false
	}
	w.recoverInflight[name] = struct{}{}
	return true
}

// endRecover 释放某卷的补传单飞名额。
func (w *cacheWiring) endRecover(name string) {
	w.recoverMu.Lock()
	delete(w.recoverInflight, name)
	w.recoverMu.Unlock()
}

// cacheRemoteHashFor 返回按卷路由的远端内容 hash 回调（补传的内容一致性校验）。
//
// 取值优先级：`meta.ChecksumProvider`（远端自带的整文件 checksum，多为 sha256）→ 空串
// （无法判定 ⇒ 补传不 promote，见 cache.RecoverManager 的语义）。守卫/容量/状态缓存的
// 装饰器都会透传该能力，`sync.Innermost` 下探保证拿到的是原始远端实现。
func cacheRemoteHashFor(views cacheVerifyViews) cache.RecoverHashFunc {
	return func(ctx context.Context, volume, rel string) (string, error) {
		view, ok := views.VolumeView(volume, registry.ViewUser)
		if !ok || view == nil {
			return "", fmt.Errorf("cache: 补传查询卷 %q 视图不可用", volume)
		}
		cp, ok := syncpkg.Innermost(view).(meta.ChecksumProvider)
		if !ok {
			return "", nil // 后端不提供 → 无法判定（不 promote）
		}
		hash, _, err := cp.ChecksumAndSize(ctx, rel)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return "", nil
			}
			return "", err
		}
		return hash, nil
	}
}

// cacheRecoverInterval 是 `awaiting_upload` 周期补传的间隔（用户裁定 2026-12-04 周期化）。
//
// 取值理由：补传的目标是「远端瞬时失败后尽快收敛」，但重传成本高（大文件）；
// 10 分钟既能在一轮失败后较快重试，又不会对远端造成持续压力。
// 无 awaiting 条目时每轮只做一次内存查询（`Pool.pendingUploads`），开销可忽略。
const cacheRecoverInterval = 10 * time.Minute

// registerCacheRecoverTask 注册缓存 `awaiting_upload` 的**周期补传**任务。
//
// 与启动恢复（`cacheRecoverLegacies` → `recovery.Legacy`）**共用** `cacheRecoverManagers`，
// 不存在第二套构造；`Run` 每轮重新快照池集合 ⇒ 运行期新建的池也会被补传。
func registerCacheRecoverTask(h *Handlers, cachePools *cacheWiring, log *slog.Logger) {
	if h == nil || cachePools == nil || log == nil {
		return
	}
	if h.scheduler == nil {
		h.scheduler = scheduler.NewScheduler(log.With("component", "scheduler"))
	}
	if regErr := h.scheduler.Register(scheduler.Task{
		Name:     "cache-recover",
		Interval: cacheRecoverInterval,
		Run: func(ctx context.Context) {
			managers := cachePools.cacheRecoverManagers(cachePools.verifyViewsSnapshot())
			if len(managers) == 0 {
				return // 无池/未装配 ⇒ 本轮无事可做
			}
			n, err := runCacheRecover(ctx, managers)
			if err != nil {
				log.Warn("缓存等待上传条目的周期补传部分失败（条目保留待下轮）", "recovered", n, "error", err.Error())
				return
			}
			if n > 0 {
				log.Info("缓存等待上传条目已周期补传", "recovered", n)
			}
		},
	}); regErr != nil {
		log.Error("cache-recover 任务注册失败（补传仍会在下次启动时执行）", "error", regErr.Error())
	}
}
