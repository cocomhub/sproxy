// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// Service 是**meta sidecar 写入/校验策略**（实现 files.FileMetaPolicy 一族接口）。
//
// 为什么独立成包：sidecar 的生成、覆盖写差分、配额记账、陈旧清理、逐块读回校验
// 是一整套**自洽策略**（约 560 行），与「文件读写编排」耦合很弱 —— 只需 4 个能力
// （logger / 配置 / 指标闸 / 配额 Scope 解析）。搬出后装配根不再持有 sidecar 细节。
type Service struct{ d Deps }

var _ files.FileMetaPolicy = Service{}

// Enabled 恒 true（用户裁定：meta 恒生成——只关校验不关 meta；sidecar 是完整性证据，
// 写入路径必落。skip_verify 只关读侧校验，不关本写侧 meta 生成）。
func (p Service) Enabled() bool { return true }

// VerifyDownload 返回下载流的逐分块校验包装（信任保证演进：普通下载读回比对 meta，
// 异常 fail-closed——跨信任边界静默损坏在下发客户端前被拦截）。
// 装配层未注入 / skip_verify（显式放宽） / meta sidecar 缺失 → 返回 nil（直通零回归）。
// 实现：读 meta/<rel>.meta（root 相对）→ meta.VerifyReadSeeker 包装 r。
func (p Service) VerifyDownload(ctx context.Context, root *storage.Root, rel string, r files.SeekReadCloser) (files.SeekReadCloser, error) {
	if p.verifySkipped() {
		return nil, nil // 显式跳过下载校验（极端性能场景；meta 仍恒生成）
	}
	if root != nil && root.IsEncrypted() {
		// 加密卷：sidecar 由 computeMeta 走 root.Open（密文）算，而本路径的流是明文
		// （OpenDecrypted），二者必然失配。加密卷完整性由卷内 GCM 认证保证——与
		// chunked_download.go 同口径跳过。
		return nil, nil
	}
	mrel := meta.MetaPath(rel)
	rc, err := root.Open(mrel)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			// C2（P0）：sidecar **存在但读失败** → fail-closed，绝不直通。否则「后端同时
			// 坏 sidecar + 数据」时损坏内容静默下发（「异常 fail-closed」承诺仅对 meta
			// 完好时成立 = 信任承诺瓦解）。运营上如需彻底关闭校验，用既有的
			// `trusted_volume.skip_verify` 开关（显式、可观测）。
			return nil, fmt.Errorf("meta: sidecar 读取失败（存在但不可读，拒绝下发未校验内容）: %w", err)
		}
		// 真·sidecar 缺失（旁路写/未启用/存量数据）→ 直通：**本路径不提供任何服务端校验**，
		// **不重算 meta、不校验**。可观测性（第 5 轮对抗评审 P1）：升级后存量文件全部无 sidecar，
		// 运维必须能区分「无校验能力」与「校验通过」；用 Debug 避免大目录刷屏。
		p.warnDegradeDebug("sidecar 缺失", rel, err)
		return nil, nil
	}
	defer rc.Close()
	raw, rerr := io.ReadAll(io.LimitReader(rc, meta.MaxMetaSidecarBytes()+1))
	if rerr != nil {
		// C2（P0）：**有 sidecar 但读不完整** → 拒绝（不得静默直通）。
		p.warnDegrade("读取失败", rel, rerr)
		return nil, fmt.Errorf("meta: sidecar 读取失败（拒绝下发未校验内容）: %w", rerr)
	}
	if int64(len(raw)) > meta.MaxMetaSidecarBytes() {
		// 显式超限拒绝（与 trusted_fs.FileMeta 同口径）：截读会得到非法 JSON →
		// 静默直通；此处拒绝并告警，防被注入超大 JSON 的 OOM DoS（P2 对抗评审）。
		p.warnDegrade("大小超限", rel, nil)
		return nil, fmt.Errorf("meta: sidecar 超过上限 %d 字节（拒绝下发未校验内容）", meta.MaxMetaSidecarBytes())
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		// C2（P0）：**sidecar 损坏（解析/校验失败）** → 拒绝。损坏的 sidecar 意味着无法
		// 提供任何完整性证据——直通等于静默放弃承诺；报文可观测（Warn + 错误返回）。
		// m9：损坏 sidecar 的常见成因是「写 meta 崩溃于 rename 前」——同目录 `.tmp.*`
		// 孤儿一并清理（best-effort），避免孤儿常驻 meta 桶占配额。
		p.SweepMetaTmp(root, mrel)
		p.warnDegrade("解析失败", rel, uerr)
		return nil, fmt.Errorf("meta: sidecar 损坏（拒绝下发未校验内容）: %w", uerr)
	}
	// **崩溃窗口补偿**（第 5 轮对抗评审 ③）：主文件与 sidecar 是两次独立原子写，崩溃发生在
	// 「主文件已落新内容、sidecar 未更新」之间时会留下**陈旧 sidecar**（size 与实测内容长度
	// 不一致）。此处**提前到流下发之前**判定（VerifyReadSeeker 内部虽也判，但那时已在
	// ServeContent 流中，错误只能中断流），以便：
	//   1. 保留 C2 口径——**仍拒绝下发未校验内容**（不静默降级为「直通/未校验」，否则「内容
	//      被截断/追加」会被洗白成可信态，完整性承诺瓦解）；
	//   2. 与「sidecar 损坏」区分开：报 ErrStaleMeta + 专用 Warn（可告警/可分类），并给出
	//      可操作修复——重建 sidecar（重写一次该文件，或运维调 filesMetaPolicy.WriteMeta），
	//      不再表现为「无提示、永久不可读」。
	if size, serr := seekEndSize(r); serr == nil && size != fm.Size {
		p.warnStaleMeta(rel, size, fm.Size)
		return nil, fmt.Errorf("%w: 内容 %d B ≠ sidecar %d B（疑崩溃窗口留陈旧 sidecar；已拒绝下发未校验内容，重建 sidecar 后恢复）", meta.ErrStaleMeta, size, fm.Size)
	}
	// 外部卷下的 sidecar 与数据同存不受信后端：畸形 meta 一律由 VerifyReadSeeker 内部
	// 入口 Validate fail-closed（见 pkg/files/meta/verify.go），不在此处降级为直通。
	// 包装为逐分块校验流（ServeContent 消费，Seek 语义保持）。具体类型实现 Close——
	// 断言回 SeekReadCloser（底层 r 可 Close，包装透传）。
	v := meta.VerifyReadSeeker(r, fm)
	sr, ok := v.(files.SeekReadCloser)
	if !ok {
		return nil, nil // 防御：不可 Close 断言失败直通（正常不可达）
	}
	return sr, nil
}

// ReadMetaSidecarBytes 读本地卷 meta sidecar 原始字节（`meta.MetaPath(rel)` 已由调用方算出）——
// **唯一实现**（装配层 `meta_remote` 的远程 meta 读取也走它，2026-12-09 收敛两份副本）。
//
// 语义（2026-10-26 读闭环）：ctx 已取消 ⇒ 立即 ctx 错误；root 未持有 ⇒ `os.ErrNotExist`；
// 缺失 → `os.ErrNotExist`；存在但不可读/超限 → 错误。上限口径与 VerifyDownload 同源。
func ReadMetaSidecarBytes(ctx context.Context, root *storage.Root, mrel string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if root == nil {
		return nil, os.ErrNotExist
	}
	rc, err := root.Open(mrel)
	if err != nil {
		return nil, err // 含 os.ErrNotExist（真缺失）与读取失败（调用方区分）
	}
	defer func() { _ = rc.Close() }()
	raw, rerr := io.ReadAll(io.LimitReader(rc, meta.MaxMetaSidecarBytes()+1))
	if rerr != nil {
		return nil, fmt.Errorf("meta: sidecar 读取失败: %w", rerr)
	}
	if int64(len(raw)) > meta.MaxMetaSidecarBytes() {
		return nil, fmt.Errorf("meta: sidecar 超过上限 %d 字节", meta.MaxMetaSidecarBytes())
	}
	return raw, nil
}

// ReadMetaRaw 是 `files.FileMetaPolicy` 的接口适配器：能力只有一份实现
// （`ReadMetaSidecarBytes`），这里仅为满足接口而委托。
func (Service) ReadMetaRaw(ctx context.Context, root *storage.Root, mrel string) ([]byte, error) {
	return ReadMetaSidecarBytes(ctx, root, mrel)
}

// inheritOldExtra 把旧 sidecar 的 extra 继承到新算出的 FileMeta（覆盖写合并语义）。
//
// 为什么需要（2026-10-26 用户裁定「默认新增而非覆盖」）：computeMeta 从主文件**重算**
// FileMeta ⇒ Extra 为空；若直接 applyMetaExtra，覆盖写会把旧 KV 整体丢掉。
// 旧 sidecar 缺失/不可读/损坏 → 静默跳过（缺失 = 无旧 KV；主文件已写成功，不因 meta
// 问题阻断上传），并将旧 Extra 赋给 fm（后续 applyMetaExtra 在其上合并本次新增键）。
// inheritOldExtra 在覆盖写时继承旧 sidecar 的**文件级属性**（Extra + Tags）。
//
// 语义（用户裁定 2026-10-26 默认新增而非覆盖；2026-12-04 补 Tags）：
// 标签是**文件级属性**，不属于某一次内容版本 ⇒ 覆盖写（版本恢复 / 重传 / S3/DAV 写）
// 后必须保留。此前只继承 `Extra` 而**漏了 `Tags`**：`fm.Tags` 仅由 `UpdateMetaTags` 设置，
// 写路径不设置 ⇒ 覆盖写后 tags 恒丢（`pkg/files` 的测试夹具把 tags 存在独立 map 里，
// 掩盖了这个缺陷 —— 典型的「fake 掩盖真 bug」）。
func inheritOldExtra(ctx context.Context, p Service, root *storage.Root, mrel string, fm *meta.FileMeta) {
	oldRaw, oerr := p.ReadMetaRaw(ctx, root, mrel)
	if oerr != nil {
		return
	}
	oldFM, uerr := meta.Unmarshal(oldRaw)
	if uerr != nil {
		return
	}
	if len(oldFM.Extra) > 0 {
		fm.Extra = oldFM.Extra
	}
	// 标签统一存 Extra["tags"]（2026-12-10）：旧 sidecar 的 FileMeta.Tags 在此**迁移**，
	// 否则覆盖写后新 sidecar 会只剩历史字段（写路径不再使用它）。
	if tags := meta.EffectiveTags(oldFM); len(tags) > 0 {
		meta.SetTags(fm, tags)
	}
}

// UpdateMetaExtra 旁路更新本地卷文件 meta 的 Extra（读-校验-合并-写 sidecar）。
//
// 为什么需要（2026-10-26 修复 P0）：此前本地卷补录走 files.MetaExtraUpdater 接缝 →
// Set.External(volName)，而**本地卷不在 external**（assembleLocalVolume 只写 roots）
// ⇒ 恒 nil ⇒ meta set 对本地卷恒 503「未装配 meta 旁路更新能力」。
// 本地卷的 sidecar 本就由本 policy 维护，故补录直接在此实现（与 trusted 逻辑同构）。
//
// 语义（用户裁定）：模式由 ctx syncpkg.MetaUpdateModeFrom 决定；
// merge（默认新增，同名更新）/ replace（整表替换）/ delete（删指定键）；
// **merge/replace 下值 null 的键视为删除**（JSON 直觉）。
// sidecar 缺失 → ErrMetaUnavailable（无内容基线，拒绝盲写）。
func (p Service) UpdateMetaExtra(ctx context.Context, owner string, root *storage.Root, rel string, extra map[string]any) error {
	if root == nil {
		return files.ErrMetaUnavailable
	}
	mrel := meta.MetaPath(rel)
	raw, rerr := p.ReadMetaRaw(ctx, root, mrel)
	if rerr != nil {
		if errors.Is(rerr, os.ErrNotExist) {
			return files.ErrMetaUnavailable // 无 sidecar = 无内容基线，拒绝盲写
		}
		return rerr
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		return fmt.Errorf("meta: sidecar 损坏，拒绝更新: %w", uerr)
	}
	if serr := verifyMetaContentSize(root, rel, "Extra 更新", fm); serr != nil {
		return serr
	}
	applyMetaUpdateMode(ctx, fm, extra)
	return p.writeMetaBlob(ctx, owner, root, mrel, fm)
}

// UpdateMetaTags 把用户标签写入 meta 的 Tags 字段（读-改-写 + 原子落盘 + 配额记账）。
//
// 实现要点与 UpdateMetaExtra 一致：读现有 meta（缺失 ⇒ ErrMetaUnavailable，拒绝凭空
// 造 meta）→ 设 Tags → 走同一个 writeMetaBlob（tmp→rename + meta 桶配额）。
// **不重算内容哈希**（标签变更与文件内容无关）。
func (p Service) UpdateMetaTags(ctx context.Context, owner string, root *storage.Root, rel string, tags []string) error {
	if root == nil {
		return files.ErrMetaUnavailable
	}
	mrel := meta.MetaPath(rel)
	raw, rerr := p.ReadMetaRaw(ctx, root, mrel)
	if rerr != nil {
		if errors.Is(rerr, os.ErrNotExist) {
			return files.ErrMetaUnavailable // 无 sidecar = 无内容基线，拒绝盲写
		}
		return rerr
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		return fmt.Errorf("meta: sidecar 损坏，拒绝更新标签: %w", uerr)
	}
	// 与 UpdateMetaExtra 同口径：主文件缺失/大小不一致 ⇒ 拒绝写陈旧基线。
	if serr := verifyMetaContentSize(root, rel, "标签更新", fm); serr != nil {
		return serr
	}
	// 统一写入口（Extra["tags"]）——不再写历史字段，避免两份可能漂移。
	meta.SetTags(fm, tags)
	return p.writeMetaBlob(ctx, owner, root, mrel, fm)
}

// verifyMetaContentSize 校验主文件当前可见存在且大小与 sidecar 基线一致：
// 缺失（孤儿 sidecar）或读取失败都拒绝更新（fail-closed），大小不一致视为并发覆盖拒绝。
func verifyMetaContentSize(root *storage.Root, rel, verb string, fm *meta.FileMeta) error {
	sz, serr := rootfs.UserVisibleSize(root, rel)
	if serr != nil {
		if errors.Is(serr, os.ErrNotExist) {
			return fmt.Errorf("meta: 主文件不存在，拒绝%s（残留 sidecar 无内容基线）", verb)
		}
		return fmt.Errorf("meta: 读取主文件大小失败，拒绝%s: %w", verb, serr)
	}
	if sz != fm.Size {
		return fmt.Errorf("meta: 主文件大小 %d ≠ sidecar %d（疑并发覆盖），已拒绝%s", sz, fm.Size, verb)
	}
	return nil
}

// applyMetaUpdateMode 按 ctx 模式把 extra 应用到 fm.Extra（单一实现，与 trusted 同语义）：
// merge（默认新增/同名更新）/ replace（整表替换）/ delete（删指定键）；
// merge/replace 下**值为 nil 的键视为删除**（JSON 直觉，与 --delete 等价）。
func applyMetaUpdateMode(ctx context.Context, fm *meta.FileMeta, extra map[string]any) {
	if fm.Extra == nil {
		fm.Extra = make(map[string]any, len(extra))
	}
	mode := syncpkg.MetaUpdateModeFrom(ctx)
	if mode == syncpkg.MetaUpdateReplace {
		fm.Extra = make(map[string]any, len(extra))
	}
	if mode == syncpkg.MetaUpdateDelete {
		for k := range extra {
			delete(fm.Extra, k)
		}
		return
	}
	for k, v := range extra {
		if v == nil {
			delete(fm.Extra, k) // null = 删除（JSON 直觉）
			continue
		}
		fm.Extra[k] = v
	}
}

// writeMetaBlob 把已构造好的 FileMeta 序列化并原子落盘 sidecar（含配额预留/差分结算）。
// 复用 WriteMeta 的落盘/配额/补偿口径，但不重算内容哈希（补录专用）。
func (p Service) writeMetaBlob(ctx context.Context, owner string, root *storage.Root, mrel string, fm *meta.FileMeta) error {
	// **写入前校验**（2026-12 用户强制要求「确保校验成功后再 rename」）：非法 meta 绝不落盘
	// —— 与外部卷 `writeExternalMetaSidecar` 同口径，保证两条通道都"只提交可验证的数据"。
	if verr := meta.Validate(fm); verr != nil {
		return fmt.Errorf("meta: 校验失败，拒绝写入（保留旧 sidecar）: %w", verr)
	}
	data, merr := meta.Marshal(fm)
	if merr != nil {
		return fmt.Errorf("meta: 序列化失败: %w", merr)
	}
	if dirErr := p.prepareMetaDir(root, mrel); dirErr != nil {
		return dirErr
	}
	prev := int64(0)
	if fi, serr := root.Stat(mrel); serr == nil && fi != nil {
		prev = fi.Size()
	}
	scope, reservation, rerr := p.reserveMetaQuota(owner, mrel, int64(len(data)))
	if rerr != nil {
		return rerr
	}
	if reservation != nil {
		defer reservation.Release() // 幂等：Commit 后为 no-op
	}
	if werr := p.atomicWriteMeta(root, mrel, data); werr != nil {
		_ = p.removeMetaAfterWriteFailure(root, scope, mrel, prev)
		return werr
	}
	if reservation != nil {
		reservation.Commit(int64(len(data)))
	}
	if scope != nil && prev > 0 {
		scope.ReleaseUsage(prev)
	}
	return nil
}

// removeMetaAfterWriteFailure 在 meta 写失败后清理目标 sidecar；只有删除成功（或本来
// 不存在）才释放旧配额。删除失败时 sidecar 仍在盘上，释放会让账本少算。
func (p Service) removeMetaAfterWriteFailure(root *storage.Root, scope *quota.Scope, mrel string, prev int64) error {
	if rerr := root.Remove(mrel); rerr != nil && !os.IsNotExist(rerr) {
		p.log().Warn("meta 写失败后清理旧 sidecar 失败（配额保留）", "meta", mrel, "error", rerr)
		return rerr
	}
	if scope != nil && prev > 0 {
		scope.ReleaseUsage(prev)
	}
	return nil
}

// seekEndSize 探测流的内容长度（SeekEnd 后复原到起点）；不支持 Seek 时返回错误（调用方跳过判据）。
func seekEndSize(r io.Seeker) (int64, error) {
	end, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	if _, serr := r.Seek(0, io.SeekStart); serr != nil {
		return 0, serr
	}
	return end, nil
}

// warnStaleMeta 记录「陈旧 sidecar」专用告警：与普通降级告警可区分（可作告警规则），
// 并在文案里给出可操作修复（重建 sidecar），避免运维只看到「下载失败」而无从下手。
func (p Service) warnStaleMeta(rel string, contentSize, metaSize int64) {
	p.log().Warn("可信卷 sidecar 陈旧（内容长度与 FileMeta.Size 不一致）：已拒绝下发未校验内容；重建 sidecar 可恢复（重写该文件或调用 WriteMeta）",
		"path", rel, "content_bytes", contentSize, "meta_bytes", metaSize,
		"cause", "主文件/sidecar 两次独立原子写之间的崩溃窗口（或内容被截断/追加）")
}

// warnDegrade 记录「读侧校验被跳过」的可观测信号（与显式 skip_verify 可区分）。
func (p Service) warnDegrade(reason, rel string, err error) {
	p.log().Warn("可信卷读校验降级为直通", "reason", reason, "path", rel, "error", err)
}

// warnDegradeDebug 同 warnDegrade，但用 Debug 级别（仅用于「sidecar 缺失」这类升级
// 后对所有存量文件都成立、按 Warn 会刷屏的预期状态）。
func (p Service) warnDegradeDebug(reason, rel string, err error) {
	p.log().Debug("可信卷读校验降级为直通", "reason", reason, "path", rel, "error", err)
}

// WriteMeta 计算并写入配套 .meta（本地卷上传到达即建；失败返回错误由调用方 Warn 兜底，
// 读路径下发不依赖 meta（长度取 Stat），但 sidecar 缺失时不做校验）。
// 配额记账（C1 修复：覆盖写做 Adjust 差分、不重复累计）：
//   - 写前 stat 旧 sidecar 大小 prev——覆盖写（rename 替换旧 inode）时先释放旧 committed，
//     再 Commit 新字节（net = new - prev，杜绝 owner meta 桶 Scope 随覆盖次数通胀）；
//   - 删除联动处（deleteQuarantinedFile）按 sidecar 实际大小 ReleaseUsage（见 write_ops.go）。
func (p Service) WriteMeta(ctx context.Context, owner string, root *storage.Root, rel string, extra map[string]any) error {
	mrel := meta.MetaPath(rel)
	if err := p.writeMetaCore(ctx, owner, root, rel, mrel, extra); err != nil {
		// 统一补偿（对抗评审 P2）：任何失败分支都失效旧 sidecar——主文件已换新内容而
		// sidecar 仍描述旧内容会使读路径按旧分块校验恒失配（硬失败固化不可读，幂等重传
		// 不自愈）；删后退化为 missing → 读侧不校验（安全）。
		_ = root.Remove(mrel)
		return err
	}
	return nil
}

// writeMetaCore 是 WriteMeta 主体（计算 FileMeta → 配额预留 → 原子落盘）。
func (p Service) writeMetaCore(ctx context.Context, owner string, root *storage.Root, rel, mrel string, extra map[string]any) error {
	// 计算 FileMeta：从已落盘文件（root 相对 rel）读取计算总 sha256+md5 + 分块。
	fm, err := p.computeMeta(ctx, root, rel)
	if err != nil {
		return err
	}
	// 覆盖写场景保留既有 extra（用户裁定 2026-10-26：默认**新增而非覆盖**）。
	inheritOldExtra(ctx, p, root, mrel, fm)
	// 随上传写入的自定义元数据（A/B/C 档；nil = 不写，零回归）。字段白名单与类型
	// 校验由调用方（upload handler）执行；此处直接落盘（不重复校验）。
	ApplyExtra(fm, extra)
	data, err := meta.Marshal(fm)
	if err != nil {
		return err
	}
	// sidecar 落 meta 功能桶（`meta/<rel>.meta`）：与用户文件命名空间隔离。
	if dirErr := p.prepareMetaDir(root, mrel); dirErr != nil {
		return dirErr
	}
	// 写前 stat 旧 sidecar（覆盖写差分：prev 是旧 committed，先释放再落新）。
	prev := int64(0)
	if fi, serr := root.Stat(mrel); serr == nil && fi != nil {
		prev = fi.Size()
	}
	// 配额预留（owner 的 meta 桶 Scope）：不足 fail-closed（调用方 Warn 兜底，不落盘不超配额）。
	scope, reservation, err := p.reserveMetaQuota(owner, mrel, int64(len(data)))
	if err != nil {
		return err
	}
	defer func() {
		if reservation != nil {
			reservation.Release() // 仅未 Commit 时生效（Reservation 原子至多一次）
		}
	}()
	if err := p.atomicWriteMeta(root, mrel, data); err != nil {
		// C1 修复：覆盖写 meta 落盘失败 → 删旧 sidecar（best-effort）——残留描述旧
		// 内容的陈旧 meta 会使读路径按旧分块校验新内容恒失配（硬失败固化）；删后
		// 退化为 missing（读侧不校验）。
		// E-MAJOR 修复：**删旧 sidecar 时对称释放其已提交配额**（prev）——删除即释放
		// 磁盘字节，prev 仍占 meta 桶 Scope；否则磁盘释放但配额虚高（假 507），下次
		// 成功 WriteMeta prev=0 只 Commit 新字节，泄漏的 prev 永不复位（仅 reconcile 自愈）。
		_ = p.removeMetaAfterWriteFailure(root, scope, mrel, prev)
		return err
	}
	// 配额落地：覆盖写先释放旧 committed（rename 替换旧 inode，旧字节不再占盘），
	// 再 Commit 新字节——差分 Adjust，防 owner meta 桶 Scope 随覆盖次数永久通胀。
	if scope != nil && prev > 0 {
		scope.ReleaseUsage(prev)
	}
	if reservation != nil {
		reservation.Commit(int64(len(data)))
		reservation = nil // 防止 defer Release 双放（Commit/Release 二选一）
	}
	return nil
}

// prepareMetaDir 确保 sidecar 目标父目录存在。
func (p Service) prepareMetaDir(root *storage.Root, mrel string) error {
	dir := path.Dir(mrel)
	if dir == "." || dir == "" {
		return nil
	}
	return root.MkdirAll(dir, 0o755)
}

// reserveMetaQuota 在 owner 的 meta 桶 Scope 预留 sidecar 字节（不足 fail-closed）。
// 返回 (scope, reservation)：scope 供覆盖写差分（ReleaseUsage(prev)），reservation 供 Commit。
func (p Service) reserveMetaQuota(owner, mrel string, size int64) (*quota.Scope, *quota.Reservation, error) {
	scope := p.scopeFor(owner, mrel)
	if scope == nil {
		return nil, nil, nil // 无配额能力：不记账（与既有无配额部署一致）
	}
	res, rerr := scope.TryReserve(size)
	if rerr != nil {
		return nil, nil, rerr
	}
	return scope, res, nil
}

// atomicWriteMeta 复用存储层原子写（root 相对 + fsync + rename）：与主文件同语义。
// tmp 名带纳秒后缀防同 rel 并发写撞 O_EXCL（MINOR-2 修复）。
// m8 修复：写前清扫同 rel 旧 `.tmp.*` 孤儿（此前崩溃在 rename 前残留的 tmp 会常驻
// meta 桶占磁盘；下次 WriteMeta 自愈清理，防孤儿累积）。
func (p Service) atomicWriteMeta(root *storage.Root, mrel string, data []byte) error {
	p.SweepMetaTmp(root, mrel)
	// **写前先删旧 sidecar**（评审 P2：崩溃窗口）。主文件与 sidecar 是两次独立原子写：覆盖写
	// 在两次写之间崩溃会留下「旧 sidecar + 新主文件」——读路径按旧分块恒失配 ⇒ 该文件**永久
	// fail-closed 500**（不自愈）。先删使该窗口退化为「无 sidecar」（读侧不校验/按 missing
	// 语义降级），宁可缺证据也不留**错证据**。删除失败不阻断（best-effort：后续 rename 会覆盖）。
	_ = root.Remove(mrel)
	tmpRel := mrel + fmt.Sprintf(".tmp.%d", time.Now().UnixNano())
	f, ferr := root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if ferr != nil {
		return ferr
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		_ = root.Remove(tmpRel)
		return werr
	}
	if cerr != nil {
		_ = root.Remove(tmpRel)
		return cerr
	}
	if rerr := root.Rename(tmpRel, mrel); rerr != nil {
		_ = root.Remove(tmpRel)
		return rerr
	}
	return nil
}

// sweepMetaTmp 清理 mrel 同目录的旧 meta tmp 孤儿（崩溃残留）。best-effort：删除失败仅
// 日志语义（下次写再试）。
//
// 兼容三种真实命名（全部由代码生成，逐一核对）：
//   - `.tmp.<nano>`：本文件 atomicWriteMeta 的 tmp 名（`<base>.tmp.<unixNano>`）；
//   - `.<base>.tmp-*`：**LocalFS.writeFileAtomic** 经 `os.CreateTemp` 以 pattern
//     `"."+base+".tmp-*"` 生成的真实名（**带前导点**）——此前只匹配无前导点变体，导致这类孤儿实际**从未**被清理
//     （我的 m9 首版修复即此错：判据与生成端不一致 + fixture 用了假名 ⇒ 假绿）。
//
// **刻意不匹配** `<base>.tmp-*`（无前导点）：全仓无该命名的生成端，而它会误删合法 sidecar
// （如用户文件 `x.meta.tmp-abc` 的 sidecar `x.meta.tmp-abc.meta`）——宁漏不误删。

// metaTmpSweepLast 是上次清扫时刻（unix nano；0 = 从未清扫）。进程级共享，
// 并发下可能两个 goroutine 同时扫（无害：Remove 幂等）。
//
// 测试**不得**直接改写它（见 metaTmpSweepDeps 的说明）：2026-12 实测该写法造成
// flake——`TestFilesMetaPolicy_SweepMetaTmp`（t.Parallel）与其它用例互相 Store 时间戳 ⇒
// 清扫被节流跳过 ⇒ 偶发「孤儿应被清扫」红（CI Test Heavy Server 命中）。
var metaTmpSweepLast atomic.Int64

// metaTmpSweepDeps 是 sweepMetaTmp 的可注入依赖：节流状态、窗口与目录枚举入口。
//
// 为什么参数化（AGENTS「全局能力可测试化」三件套）：
//   - 生产路径用 metaTmpSweepDefault（包级唯一实例，进程级节流语义不变）；
//   - 测试用**本地实例**（自持 last/readDir）⇒ 不触碰包级可变状态 ⇒ 用例可 t.Parallel()
//     且互不干扰。
//
// 历史：此前 `metaTmpReadDir` 与 `metaTmpSweepThrottle` 是包级可变量，测试在运行期替换并用
// t.Cleanup 恢复——那是并发不安全且会干扰其它读同一 seam 的用例（本仓明令禁止的形态）。
type metaTmpSweepDeps struct {
	last     *atomic.Int64
	throttle time.Duration
	readDir  func(*storage.Root, string) ([]os.DirEntry, error)
}

// metaTmpSweepDefault 是生产路径的 sweep 依赖（进程级节流窗口 1 分钟）。
var metaTmpSweepDefault = metaTmpSweepDeps{
	last:     &metaTmpSweepLast,
	throttle: time.Minute,
	readDir:  func(root *storage.Root, dir string) ([]os.DirEntry, error) { return root.ReadDir(dir) },
}

// sweepMetaTmp 清理同目录内 .meta 写的 `.tmp` 孤儿（best-effort；失败静默——孤儿只占少量
// meta 桶配额，不阻断读写）。**节流**：同一进程内至多每窗口时长枚举一次目录，
// 防写路径全量大目录 O(n²)（第 5 轮评审 ⑥）；孤儿多存活一个窗口属可接受降级。
func (p Service) SweepMetaTmp(root *storage.Root, mrel string) {
	p.sweepMetaTmpWith(metaTmpSweepDefault, root, mrel)
}

// sweepMetaTmpWith 是 sweepMetaTmp 的**依赖注入形式**（测试用本地 deps，生产经 sweepMetaTmp）。
func (p Service) sweepMetaTmpWith(d metaTmpSweepDeps, root *storage.Root, mrel string) {
	now := time.Now()
	if prev := d.last.Load(); prev != 0 && now.Sub(time.Unix(0, prev)) < d.throttle {
		return
	}
	d.last.Store(now.UnixNano())
	dir := path.Dir(mrel)
	bn := path.Base(mrel)
	prefixes := []string{bn + ".tmp.", "." + bn + ".tmp-"}
	es, err := d.readDir(root, dir)
	if err != nil {
		return // 目录不存在/不可读：无孤儿可清
	}
	for _, e := range es {
		if files.HasAnyPrefix(e.Name(), prefixes) {
			_ = root.Remove(path.Join(dir, e.Name()))
		}
	}
}

// computeMeta 从 root 相对 rel 的文件计算完整 FileMeta（流式读一遍，双算法 + 分块）。
func (p Service) computeMeta(ctx context.Context, root *storage.Root, rel string) (*meta.FileMeta, error) {
	// 用户可见语义：加密卷算**明文**分块/哈希（与读面同口径；否则 sidecar 存密文哈希
	// 在加密卷上无意义——读面按明文流无法用它校验，且跨面语义不一致）。
	rc, err := rootfs.OpenUserVisibleRead(root, rel)
	if err != nil {
		return nil, fmt.Errorf("可信卷 meta 打开文件 %s: %w", rel, err)
	}
	defer rc.Close()
	stater, ok := rc.(interface{ Stat() (os.FileInfo, error) })
	if !ok {
		return nil, fmt.Errorf("可信卷 meta 打开句柄不支持 Stat: %T", rc)
	}
	fi, serr := stater.Stat()
	if serr != nil {
		return nil, fmt.Errorf("可信卷 meta stat %s: %w", rel, serr)
	}
	// G3 修复：本地卷 sidecar 分块大小也接线 trusted_volume.chunk_size（此前硬编码 0
	// 自适应，同一文件在本地/外部卷得到不同 ChunkSize）。
	chunkSize := int64(0)
	if cfg := p.cfg(); cfg != nil {
		chunkSize = int64(cfg.TrustedVolume.ChunkSize)
	}
	c, cerr := meta.NewCalculator(fi.Size(), meta.ResolveChunkSize(chunkSize, fi.Size()))
	if cerr != nil {
		return nil, cerr
	}
	if _, cerr := c.ReadFrom(rc); cerr != nil {
		return nil, fmt.Errorf("可信卷 meta 计算 %s: %w", rel, cerr)
	}
	fm := c.Finish()
	fm.Name = path.Base(strings.ReplaceAll(rel, "\\", "/"))
	// 原始文件时间由 sproxy 统一保存（download-manager 等客户端读取的“真实数据”）。
	// 本地卷从已落盘文件取；外部卷由 trusted.Wrap 写面在 FileMeta 中记录。
	fm.MTime = fi.ModTime().UTC().Format(time.RFC3339)
	fm.CTime = time.Now().UTC().Format(time.RFC3339)
	return fm, nil
}

// ApplyExtra 把 extra 合并进 FileMeta.Extra（空 extra 不改）。
//
// 唯一实现：装配根与 `pkg/files` 的覆盖写路径都经此（用户裁定 2026-10-26「默认新增」：
// 覆盖写保留旧 KV 并合并本次新增，绝不整体替换）。
func ApplyExtra(fm *meta.FileMeta, extra map[string]any) {
	if len(extra) == 0 {
		return
	}
	if fm.Extra == nil {
		fm.Extra = make(map[string]any, len(extra))
	}
	maps.Copy(fm.Extra, extra)
}
