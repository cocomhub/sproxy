// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 本文件实现 `local_only` 条目的**补传与崩溃恢复**（设计 §7「崩溃恢复」/§17-3）。
//
// `local_only` 是写穿远端失败后留下的**唯一本地副本**（任务 13 产生），进程重启后必须
// 反向上传远端（本文件），而不是让它永久占用容量又永不可淘汰。恢复入口由装配层包装成
// `recovery.Legacy{Kind:"cache"}` 注册到统一协调器（R37）——本包**不 import pkg/recovery**
// （依赖倒置：pkg/volume/cache 是通用能力包，不得反向依赖装配层/恢复编排）。
//
// 四条不可协商的语义：
//  1. **幂等**：上传前先远端 Stat。远端已存在且大小与本地一致 ⇒ 直接转 clean（**不写**，
//     对齐「远端成功但本地状态落盘失败」后的重启：远端已是本次内容，不应再覆盖一次）；
//     远端存在但大小不同 ⇒ 远端内容不由本层这次补传决定（可能是别人更新的版本），
//     **不覆盖**、保留 local_only 交运维/用户处置。
//  2. **不复活已删除数据（幽灵保护）**：`Rebuilt` 条目来自启动重建/salvage——本地只剩
//     一份「曾尝试写入」的疑似副本，但**无法证明远端曾出现过该对象**。远端此刻缺失时，
//     既可能是「上次上传中途失败」也可能是「用户早先带外删除的读缓存/旧副本」；无脑补传
//     就会把已删数据复活（任务 11.5 裁决「保守补传不静默复活」）。因此这类条目只在
//     远端已存在同尺寸对象（第 1 条）时收敛为 clean，绝不主动新建远端对象。
//     写穿产生的 local_only（`Rebuilt=false`）由本进程在远端瞬时失败后写入，语义明确，
//     是补传的主要对象。
//  3. **单条失败不中断**：一条补传/Stat 失败只影响该条（原样保留，下一轮启动重试），
//     其它条目继续；错误汇总返回，使恢复报告可观测。ctx 取消即停。
//  4. **本地事实先复核**：记录存在但物理文件已缺失/非普通文件/大小与记录不符 ⇒ 无法补传，
//     记录保留并告警（设计：损坏的 local_only 标记不可恢复，**不删**——删掉就丢失唯一线索）。
//
// 上传经装配层注入的 `UploadFunc`（完整装饰链：容量记账 / trusted sidecar / checksum
// 台账 / volumestate 失效均生效），本包只负责选择条目、幂等判定与状态收口。
package cache

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"sort"
	"time"
)

// UploadFunc 把本地缓存副本反向上传到远端（由装配层实现，必须经**完整装饰链**的
// `VolumeView(ViewUser).WriteFile`，保证容量记账 / 可信 sidecar / checksum 台账 /
// volumestate 失效齐全）。localPath 是缓存根内的本地物理文件绝对路径（只读打开）。
type UploadFunc func(ctx context.Context, ref EntryRef, localPath string) error

// RecoverStatFunc 查询**远端**对象元信息（size 字节 / mtime UnixNano，0 = 后端不提供）。
//
// 带 volume 维度是因为同一缓存池可能服务多个卷，而远端相对路径不含卷名；装配层据
// ref.Volume 解析对应卷视图。远端不存在必须以 `fs.ErrNotExist` 表达（经 errors.Is 识别）；
// 其它错误视为「本轮无法判定」（条目原样保留）。
//
// 实现**不得**走会合成 local_only 元信息的装饰层（`CachedFS.Stat` 会为 local_only 返回
// 本地大小 ⇒ 补传前的幂等判定恒「一致」而永不真正上传）；装配层应下探到原始远端 FS。
type RecoverStatFunc func(ctx context.Context, volume, rel string) (size, mtime int64, err error)

// RecoverManager 执行一轮 `local_only` 补传（幂等，可重复调用）。
//
// 由装配层为每个缓存池各建一个、包装成 `recovery.Legacy` 注册到统一协调器；本类型
// 只定义 `Recover(ctx) (int, error)`，不 import `pkg/recovery`。
type RecoverManager struct {
	pool   *Pool
	upload UploadFunc
	stat   RecoverStatFunc
}

// NewRecoverManager 构造补传管理器。upload 为 nil 时 `Recover` 返回装配错误（不得静默
// 变成「永不补传」）；stat 可选（`SetStatFunc`），未设置时跳过幂等预检直接补传（仅对
// 写穿来源条目安全——`Rebuilt` 条目仍因幽灵保护被跳过）。
func NewRecoverManager(pool *Pool, upload UploadFunc) *RecoverManager {
	return &RecoverManager{pool: pool, upload: upload}
}

// SetStatFunc 注入远端 Stat 回调（幂等预检用；nil = 不预检）。
func (m *RecoverManager) SetStatFunc(stat RecoverStatFunc) {
	if m == nil {
		return
	}
	m.stat = stat
}

// Recover 执行一轮补传：扫描状态库中的完整 `local_only` 条目，按远端事实与来源分流，
// 成功收口为 clean，返回本轮收口（转 clean）的条目数。
//
// 语义见文件头。池已关闭返回 ErrPoolClosed；重建进行中返回 ErrRebuilding（此时状态库
// 可能正被整盘扫描改写，补传判定不可信）。单条失败汇总进返回 error（条目原样保留，
// 下次启动重试），不中断其余条目。
func (m *RecoverManager) Recover(ctx context.Context) (int, error) {
	if m == nil || m.pool == nil {
		return 0, errors.New("cache: 补传缺少缓存池")
	}
	if m.upload == nil {
		return 0, errors.New("cache: 补传缺少上传回调")
	}
	entries, err := m.pool.pendingUploads()
	if err != nil {
		return 0, err
	}
	var (
		recovered int
		errs      []error
	)
	for _, e := range entries {
		if cerr := ctx.Err(); cerr != nil {
			errs = append(errs, cerr)
			break
		}
		ok, rerr := m.recoverOne(ctx, e)
		if rerr != nil {
			errs = append(errs, rerr)
		}
		if ok {
			recovered++
		}
	}
	// 状态迁移必须落盘：不落盘的话重启后仍按 local_only 再补传一次（幂等但白跑一次远端写）。
	if recovered > 0 {
		if ferr := m.pool.store.Flush(); ferr != nil {
			errs = append(errs, fmt.Errorf("cache: 补传状态落盘: %w", ferr))
		}
	}
	return recovered, errors.Join(errs...)
}

// recoverOne 处理单条 local_only 条目：复核本地事实 → 远端幂等判定 → 补传 → 转 clean。
//
// 返回 (是否收口为 clean, error)。nil error 的非收口分支都是**预期内跳过**（幽灵保护 /
// 远端冲突 / 本地损坏），已各自告警，不计入恢复失败。
func (m *RecoverManager) recoverOne(ctx context.Context, e Entry) (bool, error) {
	ref := e.ref()
	if err := ref.Validate(); err != nil {
		return false, fmt.Errorf("cache: 补传跳过非法条目身份: %w", err)
	}
	if e.Part != nil {
		// 部分条目（窗口碎片）不可补传：远端对象是整文件，窗口片段无法独立上传。
		slog.Warn("缓存补传跳过窗口部分条目（不可补传）", "volume", e.Volume, "path", e.Path)
		return false, nil
	}
	cur, info, ok := m.pool.localUploadSource(ref)
	if !ok {
		// 物理文件缺失/非普通文件：没有可上传的内容，记录保留（删除会丢失唯一线索）。
		slog.Warn("缓存补传跳过：本地物理文件已不可用（记录保留，需人工处置）",
			"volume", e.Volume, "path", e.Path)
		return false, nil
	}
	if size := nonNegative(cur.Size); size != info.Size() {
		// 记录大小与物理事实不符（外部篡改/盘损坏）：内容不可信，不补传。
		slog.Warn("缓存补传跳过：记录大小与本地文件不符（内容不可信）",
			"volume", e.Volume, "path", e.Path, "record", size, "local", info.Size())
		return false, nil
	}
	if done, ok, err := m.remoteConverged(ctx, cur); err != nil || done {
		return ok, err
	}
	if cur.Rebuilt {
		slog.Warn("缓存补传跳过：重建来源的待补传副本无法证明远端曾存在该对象，"+
			"保守不回写（避免复活已被删除的数据）", "volume", e.Volume, "path", e.Path)
		return false, nil
	}
	localPath := m.pool.uploadLocalPath(cur)
	if err := m.upload(ctx, ref, localPath); err != nil {
		return false, fmt.Errorf("cache: 补传 %s/%s: %w", e.Volume, e.Path, err)
	}
	return m.pool.promoteLocalOnly(ref, 0)
}

// remoteConverged 做上传前的幂等判定：远端已存在且与本条大小一致 ⇒ 收口为 clean（不写）。
//
// 返回 done=true 表示本轮已判定完毕（收敛为 clean 时 ok=true，远端冲突时 ok=false）；
// done=false 表示远端缺失，交由调用方决定是否补传；err 表示远端无法判定（条目原样保留）。
func (m *RecoverManager) remoteConverged(ctx context.Context, e Entry) (done, ok bool, err error) {
	if m.stat == nil {
		return false, false, nil
	}
	size, mtime, err := m.stat(ctx, e.Volume, e.Path)
	switch {
	case err == nil && size == nonNegative(e.Size):
		promoted, perr := m.pool.promoteLocalOnly(e.ref(), mtime)
		return true, promoted, perr
	case err == nil:
		// 远端存在但内容大小不同：不由本次补传决定，绝不覆盖（可能是他人更新的版本）。
		slog.Warn("缓存补传跳过：远端已存在同名对象但大小不同，保留本地副本不覆盖",
			"volume", e.Volume, "path", e.Path, "remote", size, "local", e.Size)
		return true, false, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, false, nil
	default:
		return true, false, fmt.Errorf("cache: 补传查询远端 %s/%s: %w", e.Volume, e.Path, err)
	}
}

// pendingUploads 返回当前需补传的完整 local_only 条目快照（稳定排序，结果确定）。
//
// 所在盘不在池中的条目跳过：该盘启动时根目录不可打开（被整体禁用），本地文件无法读取，
// 记录原样保留（与重建的盘级容错一致，绝不因盘不可用删记录）。
func (p *Pool) pendingUploads() ([]Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	if p.rebuilding.Load() {
		return nil, ErrRebuilding
	}
	var out []Entry
	for _, e := range p.store.Snapshot() {
		if e.State != StateLocalOnly || e.Part != nil {
			continue
		}
		if _, known := p.roots[e.Storage]; !known {
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ref().key() < out[j].ref().key() })
	return out, nil
}

// localUploadSource 复核条目的本地物理事实：返回当前记录与文件信息。
//
// 经盘根句柄 Lstat（不跟随末段符号链接，与读路径同口径）：不存在、非普通文件或未知盘
// 一律 ok=false（不可补传）。Pool.Lookup 对 local_only 缺失文件会保留记录并返回 false，
// 这里直接以句柄探测以同时拿到大小（记录/物理一致性复核）。
func (p *Pool) localUploadSource(ref EntryRef) (Entry, fs.FileInfo, bool) {
	p.mu.Lock()
	e, ok := p.store.Get(ref)
	if !ok {
		p.mu.Unlock()
		return Entry{}, nil, false
	}
	root, known := p.roots[e.Storage]
	p.mu.Unlock()
	if !known {
		return Entry{}, nil, false
	}
	info, err := root.h.Lstat(filepath.FromSlash(ref.LocalName()))
	if err != nil || !info.Mode().IsRegular() {
		return Entry{}, nil, false
	}
	return e, info, true
}

// uploadLocalPath 返回条目本地物理文件的绝对路径（供装配层只读打开上传）。
//
// roots 在 Open 后不可变（见 cacheRoot 注释），可无锁读取；调用方须先经 localUploadSource
// 确认文件存在且是普通文件。路径仅用于**只读**上传，写入仍经卷视图。
func (p *Pool) uploadLocalPath(e Entry) string {
	root, ok := p.roots[e.Storage]
	if !ok {
		return ""
	}
	return root.abs(e.ref().LocalName())
}

// promoteLocalOnly 把仍是 local_only 的条目标记为 clean（幂等：已是 clean 视为已收口，
// 记录已不存在或仍为他态时返回 false）。
//
// 大小不变 ⇒ 记账无需调整；remoteMTime > 0 时记录远端基线（供后续核对判陈旧），并刷新
// LastVerifyAt。调用方负责最终 Flush。
func (p *Pool) promoteLocalOnly(ref EntryRef, remoteMTime int64) (bool, error) {
	p.mu.Lock()
	cur, ok := p.store.Get(ref)
	if !ok {
		p.mu.Unlock()
		return false, nil
	}
	if cur.State == StateClean {
		p.mu.Unlock()
		return true, nil // 写穿补传成功时装饰层已原地转 clean：幂等收口
	}
	if cur.State != StateLocalOnly {
		p.mu.Unlock()
		return false, nil
	}
	cur.State = StateClean
	cur.LastVerifyAt = time.Now().Unix()
	if remoteMTime > 0 {
		cur.RemoteMTime = remoteMTime
	}
	err := p.store.Put(cur)
	p.mu.Unlock()
	if err != nil {
		return false, fmt.Errorf("cache: 补传转 clean 写入状态库: %w", err)
	}
	return true, nil
}
