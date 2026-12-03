// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 本文件实现 `awaiting_upload` 条目的**补传与崩溃恢复**（设计 §7「崩溃恢复」/§17-3）。
//
// `awaiting_upload` 是写穿远端失败后留下的**唯一本地副本**（任务 13 产生），进程重启后必须
// 反向上传远端（本文件），而不是让它永久占用容量又永不可淘汰。恢复入口由装配层包装成
// `recovery.Legacy{Kind:"cache"}` 注册到统一协调器（R37）——本包**不 import pkg/recovery**
// （依赖倒置：pkg/volume/cache 是通用能力包，不得反向依赖装配层/恢复编排）。
//
// 五条不可协商的语义：
//  1. **幂等**：上传前先远端 Stat。远端已存在**且大小与内容 hash 都一致** ⇒ 直接转 clean
//     （**不写**）；远端存在但大小不同 ⇒ 远端内容不由本层这次补传决定（可能是别人更新的
//     版本），**不覆盖**、保留 awaiting_upload。大小一致但无法取得远端 hash / hash 不同 ⇒ 也
//     不 promote（同尺寸覆盖是已知盲区，宁可多留一份本地副本，也不把陈旧内容标 clean）。
//  2. **不复活已删除数据（幽灵保护）**：只有「能证明远端此刻的缺失 = 本次写入从未成功」的
//     副本才允许反向上传。两类副本没有该证据、远端缺失时一律保留并告警：
//     - `Rebuilt`（启动重建/salvage 产生，来源不可信）；
//     - `RemoteExisted`（写穿收口时远端**已存在**该对象——他人曾写入 v1 而本次 v2 失败，
//     事后被用户带外删除时，回写就是把已删对象复活）。`RemoteExisted` 的取值保守：
//     写穿收口时远端 Stat 的任何非「明确不存在」回应（含错误）都记为 true。
//  3. **单条失败不中断**：一条补传/Stat 失败只影响该条（原样保留，下一轮启动重试），
//     其它条目继续；错误汇总返回，使恢复报告可观测。ctx 取消即停。
//  4. **本地内容先复核**：本地副本经盘根句柄打开（探测与打开是同一对象，无 Lstat→Open
//     竞态），超声明大小的字节不读；实算 sha256 与记录 `LocalHash` 比对，不符即内容被
//     外部替换/损坏 ⇒ 不补传、不转正（记录保留：删掉就丢失唯一线索）。
//  5. **按卷可再触发**：`RecoverVolume` 只处理指定卷，供晚装配卷（secretdata/封装/运行期
//     用户卷）在装饰完成后补跑（装配层 `tryRecoverVolume`）。
//
// 上传经装配层注入的 `UploadFunc`（完整装饰链：capacity 账本 / trusted sidecar /
// volumestate 失效齐全）。**边界**：补传不经 `pkg/files` 域 ⇒ checksum 台账与审计事件不由
// 本路径产生（台账由后续读路径/巡检回填，审计不登记），勿在文档/注释中夸大。
package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// UploadFunc 把本地缓存副本反向上传到远端（由装配层实现，必须经**完整装饰链**的
// `VolumeView(ViewUser).WriteFile`，保证 capacity 账本 / trusted sidecar / volumestate
// 失效齐全）。localPath 是缓存根内的本地物理文件绝对路径（只读打开）。
//
// 边界（勿夸大）：补传**不经** `pkg/files` 域 ⇒ checksum 台账与审计事件不由本路径产生；
// 台账由后续读路径/巡检回填，审计不登记（设计 §7 明确只要求容量与 sidecar 一致性）。
type UploadFunc func(ctx context.Context, ref EntryRef, localPath string) error

// RecoverStatFunc 查询**远端**对象元信息（size 字节 / mtime UnixNano，0 = 后端不提供）。
//
// 带 volume 维度是因为同一缓存池可能服务多个卷，而远端相对路径不含卷名；装配层据
// ref.Volume 解析对应卷视图。远端不存在必须以 `fs.ErrNotExist` 表达（经 errors.Is 识别）；
// 其它错误视为「本轮无法判定」（条目原样保留）。
//
// 实现**不得**走会合成 awaiting_upload 元信息的装饰层（`CachedFS.Stat` 会为 awaiting_upload 返回
// 本地大小 ⇒ 补传前的幂等判定恒「一致」而永不真正上传）；装配层应下探到原始远端 FS。
type RecoverStatFunc func(ctx context.Context, volume, rel string) (size, mtime int64, err error)

// RecoverHashFunc 查询**远端**对象的整文件内容 hash（通常 sha256 hex）。
//
// 补传的「远端已一致」判据用它做内容校验：仅大小相等不足以证明内容相同（同尺寸覆盖是
// 已知盲区）。无法计算（后端不提供 / 读取失败 / 未注入本回调）⇒ 补传**不 promote**，
// 保留 awaiting_upload 并告警（宁可多留一份本地副本，也不把陈旧内容标成 clean）。
// 返回空串表示「无法判定」（同样按不 promote 处理）。
type RecoverHashFunc func(ctx context.Context, volume, rel string) (hash string, err error)

// RecoverManager 执行一轮 `awaiting_upload` 补传（幂等，可重复调用）。
//
// 由装配层为每个缓存池各建一个、包装成 `recovery.Legacy` 注册到统一协调器；本类型
// 只定义 `Recover(ctx) (int, error)`，不 import `pkg/recovery`。
type RecoverManager struct {
	pool   *Pool
	upload UploadFunc
	stat   RecoverStatFunc
	hash   RecoverHashFunc
	// uploadTimeout 是**单条**补传上传的 deadline（<=0 使用 DefaultRecoverUploadTimeout）。
	// P1-7：补传在关闭/取消时需要可中断，且单条远端写不应无限期挂着。
	uploadTimeout time.Duration
}

// DefaultRecoverUploadTimeout 是单条补传上传的默认 deadline。
//
// 取值远大于正常上传耗时（高延迟网盘上的大文件），只为兜住「对端不响应」的悬挂：
// 超时后该条保留 awaiting_upload，下一轮启动重试。
const DefaultRecoverUploadTimeout = 10 * time.Minute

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

// SetRemoteHashFunc 注入远端内容 hash 回调（内容一致性校验用；nil = 无法判定 ⇒ 不 promote）。
func (m *RecoverManager) SetRemoteHashFunc(hash RecoverHashFunc) {
	if m == nil {
		return
	}
	m.hash = hash
}

// Recover 执行一轮补传：扫描状态库中的完整 `awaiting_upload` 条目，按远端事实与来源分流，
// 成功收口为 clean，返回本轮收口（转 clean）的条目数。
//
// 语义见文件头。池已关闭返回 ErrPoolClosed；重建进行中返回 ErrRebuilding（此时状态库
// 可能正被整盘扫描改写，补传判定不可信）。单条失败汇总进返回 error（条目原样保留，
// 下次启动重试），不中断其余条目。
func (m *RecoverManager) Recover(ctx context.Context) (int, error) {
	return m.recoverWhere(ctx, "")
}

// uploadDeadline 返回单条补传上传的 deadline（配置值 <=0 用默认）。
func (m *RecoverManager) uploadDeadline() time.Duration {
	if m.uploadTimeout > 0 {
		return m.uploadTimeout
	}
	return DefaultRecoverUploadTimeout
}

// RecoverVolume 只处理**指定卷**的 awaiting_upload 条目（晚装配卷在装饰完成后触发的补传，
// 与 `VerifyWorker` 的按卷启动同构；幂等，可安全重复调用）。
func (m *RecoverManager) RecoverVolume(ctx context.Context, volume string) (int, error) {
	if volume == "" {
		return 0, errors.New("cache: 补传缺少卷名")
	}
	return m.recoverWhere(ctx, volume)
}

// recoverWhere 是 Recover/RecoverVolume 的共同实现；volume 为空表示全部卷。
func (m *RecoverManager) recoverWhere(ctx context.Context, volume string) (int, error) {
	if m == nil || m.pool == nil {
		return 0, errors.New("cache: 补传缺少缓存池")
	}
	if m.upload == nil {
		return 0, errors.New("cache: 补传缺少上传回调")
	}
	entries, err := m.pool.pendingUploads(volume)
	if err != nil {
		return 0, err
	}
	var (
		recovered int
		errs      []error
	)
	for _, e := range entries {
		if cerr := ctx.Err(); cerr != nil {
			// 关闭/取消是正常收尾，不是远端故障：Debug 记录即可（P3：避免刷 Warn）。
			slog.Debug("缓存补传被取消（关闭/超时），条目保留待下次重试", "volume", volume, "error", cerr)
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
	// 状态迁移与补填的 LocalHash 必须落盘（不落盘则重启后会重复远端写 / 重复 hash）。
	// Store.Flush 无变更时为 no-op，故无条件调用。
	if ferr := m.pool.store.Flush(); ferr != nil {
		errs = append(errs, fmt.Errorf("cache: 补传状态落盘: %w", ferr))
	}
	return recovered, errors.Join(errs...)
}

// recoverOne 处理单条 awaiting_upload 条目：复核本地事实 → 远端幂等判定 → 补传 → 转 clean。
//
// 返回 (是否收口为 clean, error)。nil error 的非收口分支都是**预期内跳过**（幽灵保护 /
// 远端冲突 / 本地损坏），已各自告警，不计入恢复失败。
func (m *RecoverManager) recoverOne(ctx context.Context, e Entry) (bool, error) {
	ref := e.Ref()
	if err := ref.Validate(); err != nil {
		return false, fmt.Errorf("cache: 补传跳过非法条目身份: %w", err)
	}
	if e.Part != nil {
		// 部分条目（窗口碎片）不可补传：远端对象是整文件，窗口片段无法独立上传。
		slog.Warn("缓存补传跳过窗口部分条目（不可补传）", "volume", e.Volume, "path", e.Path)
		return false, nil
	}
	src, ok := m.pool.openAwaitingUploadSource(ref)
	if !ok {
		// 物理文件缺失/非普通文件：没有可上传的内容，记录保留（删除会丢失唯一线索）。
		slog.Warn("缓存补传跳过：本地物理文件已不可用（记录保留，需人工处置）",
			"volume", e.Volume, "path", e.Path)
		return false, nil
	}
	defer src.Close()
	h := sha256.New()
	if _, cerr := io.Copy(h, src); cerr != nil {
		slog.Warn("缓存补传跳过：本地副本读取失败（内容不可信）",
			"volume", e.Volume, "path", e.Path, "error", cerr)
		return false, nil
	}
	if !src.Complete() {
		// 记录大小与物理事实不符（外部篡改/盘损坏）：内容不可信，不补传。
		slog.Warn("缓存补传跳过：记录大小与本地文件不符（内容不可信）",
			"volume", e.Volume, "path", e.Path, "record", nonNegative(e.Size), "local", src.Size())
		return false, nil
	}
	localHash := hex.EncodeToString(h.Sum(nil))
	cur, ok, mismatch := m.pool.applyLocalHash(ref, localHash)
	if !ok {
		slog.Warn("缓存补传跳过：条目在读取期间被并发改写/移除", "volume", e.Volume, "path", e.Path)
		return false, nil
	}
	if mismatch {
		// 既有 LocalHash 与实算不符：本地内容已被外部替换/损坏（设计：localHash 不符 ⇒ 不可恢复）。
		slog.Warn("缓存补传跳过：本地内容 hash 与记录不符（内容已损坏/被替换，记录保留）",
			"volume", e.Volume, "path", e.Path)
		return false, nil
	}
	src2, handled, promoted, err := m.remoteConverged(ctx, cur, localHash)
	if err != nil || handled {
		return promoted, err
	}
	// 幽灵保护：重建来源或「写穿时远端已存在过」的副本都无法证明远端此刻的缺失是
	// 「本次写入从未成功」，回写会复活用户已带外删除的数据 ⇒ 只在两者都不成立时上传。
	if src2.Rebuilt || src2.RemoteExisted {
		slog.Warn("缓存补传跳过：副本无「远端从未存在」证据（重建来源或写穿时远端已有），"+
			"保守不回写（避免复活已被删除的数据）",
			"volume", src2.Volume, "path", src2.Path, "rebuilt", src2.Rebuilt, "remote_existed", src2.RemoteExisted)
		return false, nil
	}
	localPath := m.pool.uploadLocalPath(src2)
	// 单条上传带 deadline（P1-7）：与调用方 ctx 取更早者；超时只影响本条（保留 awaiting_upload）。
	uploadCtx, cancel := context.WithTimeout(ctx, m.uploadDeadline())
	uerr := m.upload(uploadCtx, ref, localPath)
	cancel()
	if uerr != nil {
		return false, fmt.Errorf("cache: 补传 %s/%s: %w", e.Volume, e.Path, uerr)
	}
	return m.pool.promoteAwaitingUpload(ref, localHash, 0)
}

// remoteConverged 做上传前的幂等判定：远端已存在且与本条大小一致 ⇒ 收口为 clean（不写）。
//
// 返回 done=true 表示本轮已判定完毕（收敛为 clean 时 ok=true，远端冲突时 ok=false）；
// done=false 表示远端缺失，交由调用方决定是否补传；err 表示远端无法判定（条目原样保留）。
func (m *RecoverManager) remoteConverged(ctx context.Context, e Entry, localHash string) (Entry, bool, bool, error) {
	cur := e
	if m.stat != nil {
		size, mtime, err := m.stat(ctx, e.Volume, e.Path)
		switch {
		case err == nil && size != nonNegative(e.Size):
			// 远端存在但内容大小不同：不由本次补传决定，绝不覆盖（可能是他人更新的版本）。
			slog.Warn("缓存补传跳过：远端已存在同名对象但大小不同，保留本地副本不覆盖",
				"volume", e.Volume, "path", e.Path, "remote", size, "local", e.Size)
			return cur, true, false, nil
		case err == nil:
			// 大小一致仍须校验内容：同尺寸覆盖是已知盲区，hash 不等或无判据一律不 promote。
			remoteHash := m.remoteHashOf(ctx, e)
			if localHash == "" || remoteHash == "" {
				slog.Warn("缓存补传跳过：远端大小一致但内容 hash 无法判定，保留 awaiting_upload（不标 clean）",
					"volume", e.Volume, "path", e.Path)
				return cur, true, false, nil
			}
			if !strings.EqualFold(localHash, remoteHash) {
				slog.Warn("缓存补传跳过：远端大小一致但内容 hash 不同，保留 awaiting_upload（不标 clean）",
					"volume", e.Volume, "path", e.Path, "local_hash", localHash, "remote_hash", remoteHash)
				return cur, true, false, nil
			}
			promoted, perr := m.pool.promoteAwaitingUpload(e.Ref(), localHash, mtime)
			return cur, true, promoted, perr
		case errors.Is(err, fs.ErrNotExist):
			return cur, false, false, nil
		default:
			return cur, true, false, fmt.Errorf("cache: 补传查询远端 %s/%s: %w", e.Volume, e.Path, err)
		}
	}
	// 无 Stat 回调：无法判定远端现状 ⇒ 交由调用方按「远端从未存在」的候选判定
	// （非重建、非 RemoteExisted）决定是否上传；见 recoverOne 的幽灵保护。
	return cur, false, false, nil
}

// remoteHashOf 取远端内容 hash（未注入回调或取值失败 ⇒ 空串 = 无法判定）。
func (m *RecoverManager) remoteHashOf(ctx context.Context, e Entry) string {
	if m.hash == nil {
		return ""
	}
	h, err := m.hash(ctx, e.Volume, e.Path)
	if err != nil {
		slog.Warn("缓存补传：远端内容 hash 读取失败（按无法判定处理）",
			"volume", e.Volume, "path", e.Path, "error", err)
		return ""
	}
	return strings.TrimSpace(h)
}

// pendingUploads 返回当前需补传的完整 awaiting_upload 条目快照（稳定排序，结果确定）。
//
// 所在盘不在池中的条目跳过：该盘启动时根目录不可打开（被整体禁用），本地文件无法读取，
// 记录原样保留（与重建的盘级容错一致，绝不因盘不可用删记录）。
func (p *Pool) pendingUploads(volume string) ([]Entry, error) {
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
		if e.State != StateAwaitingUpload || e.Part != nil {
			continue
		}
		if volume != "" && e.Volume != volume {
			continue
		}
		if _, known := p.roots[e.Storage]; !known {
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref().key() < out[j].Ref().key() })
	return out, nil
}

// localSource 是补传读源：经盘根句柄打开，读取限定在记录声明的字节数内。
//
// **为什么经句柄而非绝对路径二次打开**（Minor-4）：Lstat 判存在与后续 Open 之间存在
// TOCTOU 窗口（期间文件可被替换/删除）。这里直接 `root.open`（同一 os.Root 句柄，符号
// 链接不逃逸根），并用 **fstat** 取物理大小——探测与打开是同一个对象，不存在路径竞态。
type localSource struct {
	f        *os.File
	limit    *io.LimitedReader
	physical int64
	declared int64
}

// Read 读至多 p 的长度（受记录声明大小限制）。
func (s *localSource) Read(p []byte) (int, error) { return s.limit.Read(p) }

// Complete 报告物理大小是否恰等于记录声明大小（不符 ⇒ 内容不可信）。
func (s *localSource) Complete() bool { return s.physical == s.declared }

// Size 返回物理大小（诊断用）。
func (s *localSource) Size() int64 { return s.physical }

// Close 关闭底层句柄。
func (s *localSource) Close() error { return s.f.Close() }

// openAwaitingUploadSource 打开条目的本地副本（复核物理事实：普通文件、大小与记录一致）。
//
// 返回 ok=false 表示不可补传（文件缺失/非普通文件/未知盘）。**读取方必须 Close**。
func (p *Pool) openAwaitingUploadSource(ref EntryRef) (*localSource, bool) {
	p.mu.Lock()
	e, ok := p.store.Get(ref)
	if !ok {
		p.mu.Unlock()
		return nil, false
	}
	root, known := p.roots[e.Storage]
	p.mu.Unlock()
	if !known {
		return nil, false
	}
	// 双路径兜底：旧布局迁移失败的 awaiting_upload 在新路径不存在时回落到旧路径。
	f, _, err := openEntryNames(root, e)
	if err != nil {
		return nil, false
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, false
	}
	declared := nonNegative(e.Size)
	return &localSource{
		f:        f,
		limit:    &io.LimitedReader{R: f, N: declared},
		physical: info.Size(),
		declared: declared,
	}, true
}

// applyLocalHash 把实算的内容 hash 与该条目已记录的 LocalHash 比对（并在缺失时补写记录）。
//
// 返回 (当前条目, ok, mismatch)。ok=false ⇒ 条目已不存在/不再是 awaiting_upload（并发改写，
// 本轮跳过）。mismatch=true ⇒ 既有 hash 与实算不符（本地内容被外部替换/损坏，不得补传：
// 把它标 clean 会让读取命中错误内容）。
func (p *Pool) applyLocalHash(ref EntryRef, computed string) (Entry, bool, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.store.Get(ref)
	if !ok || cur.State != StateAwaitingUpload {
		return Entry{}, false, false
	}
	switch {
	case cur.LocalHash == "":
		cur.LocalHash = computed
		if perr := p.store.Put(cur); perr != nil {
			slog.Warn("缓存补传补写 LocalHash 失败（本轮按记录原状继续）", "path", cur.Path, "error", perr)
		}
		return cur, true, false
	case !strings.EqualFold(cur.LocalHash, computed):
		return cur, true, true
	default:
		return cur, true, false
	}
}

// uploadLocalPath 返回条目本地物理文件的绝对路径（供装配层只读打开上传）。
//
// roots 在 Open 后不可变（见 cacheRoot 注释），可无锁读取；调用方须先经
// `openAwaitingUploadSource` 确认文件存在、是普通文件且 hash 已复核。路径仅用于**只读**上传，
// 写入仍经卷视图。
//
// 已知残留（Minor-4，接受并记录）：装配层用绝对路径再次 `os.Open`，与本地打开之间仍有
// 极小的 Lstat→Open 窗口（读源已改为句柄，但 uploader 契约携带路径）。前提是缓存根目录
// 仅由本服务写入（Unix 由启动期 filelock 保证单进程；Windows 无跨进程锁属既有平台限制，
// 见 volume_cache_wiring.go）。有写权限的攻击者本已可篡改缓存内容本身，故不为此扩大 API。
func (p *Pool) uploadLocalPath(e Entry) string {
	root, ok := p.roots[e.Storage]
	if !ok {
		return ""
	}
	// 双路径：先按新布局名探测，不存在时落到旧布局名（LegacyPath）。仅用于只读上传，
	// 调用方已先经 openAwaitingUploadSource 确认文件存在/普通/大小一致。
	for _, rel := range entryLocalNames(e) {
		if _, err := root.h.Lstat(filepath.FromSlash(rel)); err == nil {
			return root.abs(rel)
		}
	}
	return root.abs(entryLocalNames(e)[0])
}

// promoteAwaitingUpload 把仍是 awaiting_upload 的条目标记为 clean。
//
// 并发安全（Minor-3）：**按 ref 重取条目**并校验状态与内容身份（`LocalHash` 必须等于
// 本次校验通过的 hash）；期间被并发覆盖写替换（hash 变化）或删除 ⇒ 返回 false，绝不把
// 别人的新内容标成 clean 或干扰写穿路径自己的收口。
//
// 幂等：已是 clean 且 hash 一致视为已收口（写穿成功时装饰层会原地转 clean）。
// remoteMTime > 0 时记录远端基线；调用方负责最终 Flush。
func (p *Pool) promoteAwaitingUpload(ref EntryRef, localHash string, remoteMTime int64) (bool, error) {
	p.mu.Lock()
	cur, ok := p.store.Get(ref)
	if !ok {
		p.mu.Unlock()
		return false, nil
	}
	if cur.LocalHash != "" && localHash != "" && !strings.EqualFold(cur.LocalHash, localHash) {
		p.mu.Unlock()
		return false, nil // 并发覆盖写：内容已不是本次校验的那份
	}
	if cur.State == StateClean {
		p.mu.Unlock()
		return true, nil
	}
	if cur.State != StateAwaitingUpload {
		p.mu.Unlock()
		return false, nil
	}
	if localHash != "" {
		cur.LocalHash = localHash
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
