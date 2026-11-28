// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// volume_cache_recover.go 是「local_only 补传与崩溃恢复」的**装配接线**（任务 14）：
//
// `pkg/volume/cache` 只定义 `RecoverManager.Recover(ctx)` 与 uploader/Stat 两个窄回调
// （不 import pkg/recovery——依赖倒置），本文件把它们包装成 `recovery.Legacy{Kind:"cache"}`
// 注册到统一恢复协调器（R37 唯一编排入口），在启动时触发补传。
//
// 两条硬约束（设计 §7「崩溃恢复」审查 P0-2/P1-4）：
//  1. **补传经完整装饰链**：uploader 走 `volSet.VolumeView(vol, ViewUser).WriteFile(...)`，
//     保证 capacity 记账 / trusted sidecar / checksum 台账 / volumestate 失效全部生效——
//     绝不拿原始卷 FS 直写（否则账本/sidecar 与真实内容脱节）。
//  2. **幂等 Stat 不得走缓存视图**：`CachedFS.Stat` 会为 local_only 合成「本地大小」，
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
	"os"
	"sort"

	"github.com/cocomhub/sproxy/pkg/recovery"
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
// （容量记账 / 可信 sidecar / checksum 台账 / volumestate 失效齐全）。
//
// ref.Path 已含 owner 首段（外部卷键空间 `<owner>/<bucket>/...`），与用户视图的 `rel`
// 同口径。LogicalKey 由 ref.Owner + ref.Path 组装：容量/台账按 owner 归属，零值 key 会被
// 当作「未声明归属」而不记账（补传必须显式声明）。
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
		key := syncpkg.LogicalKey{Owner: ref.Owner, Rel: ref.Path}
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

// cacheRecoverLegacies 构造缓存 `local_only` 补传的恢复入口（无池/无卷视图 ⇒ nil）。
//
// 为什么一个 Kind 覆盖全部池：`recovery.Legacy` 按 Kind 互斥注册，恢复点只允许一个缓存
// 入口；入口内部按池各建 `RecoverManager`（各扫自己的状态库，避免跨池条目被上传到别的
// 卷），逐个执行并汇总。StatFunc 按条目 `ref.Volume` 解析对应卷视图（同池多卷也能路由）。
func (w *cacheWiring) cacheRecoverLegacies(views cacheVerifyViews) []recovery.Legacy {
	names, pools, ok := w.recoverPools()
	if !ok || views == nil {
		return nil
	}
	upload := cacheRecoverUploader(views)
	stat := cacheRecoverStatFor(views)
	managers := make([]*cache.RecoverManager, 0, len(names))
	for _, name := range names {
		mgr := cache.NewRecoverManager(pools[name], upload)
		mgr.SetStatFunc(stat)
		managers = append(managers, mgr)
	}
	return []recovery.Legacy{{
		Kind:    "cache",
		Recover: func(ctx context.Context) (int, error) { return runCacheRecover(ctx, managers) },
	}}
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
