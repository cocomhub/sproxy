// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context"
	"crypto/md5" //nolint:gosec // 密文块 md5（baidupcs ETag 复核/秒传基准），非安全用途
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/tempclean"
)

// ---- 本地 staging 配额自管（StagingQuotaCapable，2026-10-18）----
//
// 为什么自管而非让装配层的 StagingQuotaGateFS 代理记账：
//   - gate 只能看见**经本卷 FS 的 WriteFile**，按「逻辑上传量」代理预留——而本卷真正的本地
//     临时物是 temp 目录里的**加密分块目录**（≈ 明文大小）**加每个文件的 meta blob pad**
//     （1–2MiB），gate 既看不到 meta pad、也无法与实际并发临时占用对齐；
//   - 本卷写入目标卷（内层 FS）的字节是**最终数据**、不是 staging——由内层卷自己的容量/配额
//     记账 ⇒ 由本卷自管可避免与内层卷**双计**。
//
// 复用同一套机制（同一个 `syncpkg.StagingQuotaTracker` + 装配层独立 staging Scope），
// 仅把记账点从「gate 代理」改为「本卷在真正写 temp 前后预留/释放」。
var _ syncpkg.StagingQuotaCapable = (*SecretdataFS)(nil)

// WithStagingQuota 注入本地 staging 配额句柄（装配层调用；nil = 不记账）。
func (s *SecretdataFS) WithStagingQuota(q syncpkg.StagingQuotaTracker) {
	s.stagingMu.Lock()
	s.stagingQuota = q
	s.stagingMu.Unlock()
}

// stagingTracker 读取当前配额句柄（未注入 ⇒ nil）。
func (s *SecretdataFS) stagingTracker() syncpkg.StagingQuotaTracker {
	s.stagingMu.RLock()
	defer s.stagingMu.RUnlock()
	return s.stagingQuota
}

// stagingReserve 为一次写路径的**本地临时物**预留 staging 配额，返回幂等释放函数。
// 记账口径 = 明文大小的**密文近似上界**（`cipherPeak`：本地分块目录装的是密文块 > 明文；
// 「近似」= video-keyframe 密集关键帧可超出该比值，见 cipherPeak 注释）
// + **2×metaPadTarget**（每文件一个 meta blob 的 pad 上界）。预留失败（配额不足/ctx 取消）
// ⇒ 调用方必须 fail-closed（不落临时物）。未装配配额（nil）⇒ 直通（返回 no-op 释放），
// 与 gate 的零回归口径一致。
func (s *SecretdataFS) stagingReserve(ctx context.Context, size int64) (func(), error) {
	// 密文块总量上界 + 纠错卷 parity 段上界 + meta pad 上界。后者**不是**多余余量：本路径
	// （内存写路径 / 去重）经 `EncryptShardsBytes` 的落盘形态产出 meta ⇒ temp 内确有 1 份
	// meta blob（大小 ≈ metaPadTarget）⇒ 记 2×（1× 实际 + 1× 抖动/实现余量）。
	// （块级交错路径的 meta 才是内存态直传，见 stagingReserveInterleaved。）
	need := cipherPeak(max(size, 0)) + s.erasureParityPeak() + 2*int64(s.metaPadTargetMax())
	return s.stagingReserveBytes(ctx, need)
}

// cipherPeak 返回**明文大小 ≤ plainBytes 的单块密文长度近似上界**（staging 预留口径，P2 修复
// 2026-10-19）：本地分块副本是**密文块**（sink 形态直接落加密后的 blob），其长度 > 明文——
// 密文 = [blob 头 R128 + 8B 长度 + 32B salt] + boot 段 + 段序列（每段 12B nonce + 明文 +
// 16B tag）+ 段间随机间隙（<64B each）+ 索引块（每段一条 JSON 条目）。按明文预留会**低估**
// 实际落盘量（多段/多间隙时尤甚），故统一按含头/tag/索引的近似上界预留。
//
// 近似口径取 plain + plain/32 + 512：plain/32（≈3.1%）覆盖每段 nonce/tag/间隙/索引开销——
// fixed 段规划实测 <0.2%（4MB 段）；**但 video-keyframe 的密集关键帧**会产生远超 plain/32 的
// 极小段（段头/索引开销占比放大）⇒ 本值是**工程近似、非形式化最坏界**（staging 是本卷自管的
// 软门，超预留不损坏数据，仅可能触发内存降级）。512B 覆盖 blob 固定头 + boot 段 + 索引块头 + 抖动余量。
func cipherPeak(plainBytes int64) int64 {
	if plainBytes <= 0 {
		return 0
	}
	return plainBytes + plainBytes/32 + 512
}

// erasureParityPeak 返回纠错卷额外写入本地 temp 的 parity 段上界：parity 明文 ≤ 单分块明文
// 上界（policy.Max）⇒ 其密文上界 = cipherPeak(policy.Max)。此前 staging 预留漏计 parity，
// 使纠错卷本地临时物被低估（P2 修复，2026-10-19）。非纠错卷 / 无有效块上界 ⇒ 0。
// 注：parity 仅在分块数 ≥2 时生成；单分块文件会多预留一个块上界（保守，不误拒大文件）。
func (s *SecretdataFS) erasureParityPeak() int64 {
	if !s.opts.Erasure || s.opts.Block.Max <= 0 {
		return 0
	}
	return cipherPeak(int64(s.opts.Block.Max))
}

// stagingReserveInterleaved 为**块级交错**写路径预留本地 staging 配额：本地峰值 = 单个分块密文
// 上界（≤ policy.Max）+ meta pad 上界，而**不是整份文件** ⇒ 不再随文件大小线性增长
// （docs/roadmap.md ①-附：「空间不足」在多数场景自然消失）。
func (s *SecretdataFS) stagingReserveInterleaved(ctx context.Context, size int64, policy shardseal.BlockPolicy) (func(), error) {
	peak := max(size, 0)
	if policy.Max > 0 && int64(policy.Max) < peak {
		peak = int64(policy.Max)
	}
	// 本地副本是**密文块**（> 明文）⇒ 按密文上界预留（cipherPeak），避免低估导致实际落盘
	// 超出预留（P2 修复，2026-10-19）。**不再叠加 meta pad**：本路径 meta 走内存态直传、
	// 不落 temp（P2 修复，2026-10-19）——此前叠加 2×metaPad（默认 1–2MiB）使小块文件预留
	// 3–5× 实际 temp，触发不必要的内存降级。纠错不走本路径（流式与 Erasure 互斥），故无 parity 项。
	return s.stagingReserveBytes(ctx, cipherPeak(peak))
}

// stagingReserveBytes 按**显式字节数**预留 staging 配额（口径见 stagingReserve 注释）。
func (s *SecretdataFS) stagingReserveBytes(ctx context.Context, need int64) (func(), error) {
	q := s.stagingTracker()
	if q == nil {
		return func() {}, nil
	}
	if need <= 0 {
		return func() {}, nil
	}
	if err := q.ReserveUsage(ctx, need); err != nil {
		// 包**哨兵**（%w 链首）：上层按 errors.Is 判定降级原因，不匹配文案子串（P2 修复，2026-10-19）。
		return nil, fmt.Errorf("secretdata: %w（防本地磁盘打满）: %w", syncpkg.ErrStagingQuotaExceeded, err)
	}
	var once sync.Once
	return func() { once.Do(func() { q.ReleaseUsage(need) }) }, nil
}

// parentDirOf 返回逻辑文件 rel 所在逻辑目录（根为 ""）。
func parentDirOf(rel string) string {
	d := path.Dir(rel)
	if d == "." || d == "/" {
		return ""
	}
	return strings.Trim(d, "/")
}

// addDirKeysLocked 登记 rel 的全部祖先目录（不含 rel 自身）到 dirs 集合。
// 调用方需持有 s.mu。
func addDirKeysLocked(dirs map[string]struct{}, rel string) {
	p := strings.Trim(rel, "/")
	for i := range p {
		if p[i] != '/' {
			continue
		}
		parent := strings.TrimSuffix(p[:i], "/")
		if parent != "" {
			dirs[parent] = struct{}{}
		}
	}
}

// removeVersionMeta 删除旧版本条目的底层分块与文件 meta（覆盖写清理 / Delete 即时物理删，
// best-effort）。
//
// **删除顺序：先数据文件（分块/parity/去重池 blob），最后 meta**（用户 2026-12-08 裁定）。
// meta 是重启重建锚点，但它必须最后删：若先删 meta 而数据删除失败，条目已从索引/重启视图消失、
// 数据文件却残留（无人引用、只能靠 GC 上收）。数据删失败 ⇒ **保留 meta** 并上报，给下一次重试
// 留下锚点；数据全删成功后才删 meta（meta 删失败只留无引用的 meta blob，不再产生数据孤儿）。
func (s *SecretdataFS) removeVersionMeta(ctx context.Context, ownerKey string, e *metaEntry) {
	s.removeVersionMetaPaths(ctx, ownerKey, e, false)
}

// removeVersionMetaDeferred 是 removeVersionMeta 的**分片删除延后**变体：去重/共享判定
// 仍在调用方锁内完成，返回待删数据路径 + 最后才删的 meta 路径，由调用方在释放 s.mu 后
// 先并行删数据、成功后再删 meta（避免物理删分块期间阻塞整卷）。
func (s *SecretdataFS) removeVersionMetaDeferred(ctx context.Context, ownerKey string, e *metaEntry) entryDeletion {
	return s.removeVersionMetaPaths(ctx, ownerKey, e, true)
}

// entryDeletion 是一次条目删除的计划：先删 blobs（数据文件），全部成功后才删 meta。
// dataOK=false 表示去重池数据删除失败 ⇒ meta 必须保留（不得提前清锚点）。
type entryDeletion struct {
	blobs  []string
	meta   string
	dataOK bool
}

func (s *SecretdataFS) removeVersionMetaPaths(ctx context.Context, ownerKey string, e *metaEntry, deferBlobs bool) entryDeletion {
	if e == nil || e.meta == nil {
		return entryDeletion{dataOK: true}
	}
	// 远端删除一律走**有界且不被调用方取消打断**的清理 ctx（P2 修复，2026-10-19）：本函数
	// 在 s.mu **写锁内**被调用（commitEntry / deleteFile / dedup 提交），远端 Delete 挂起会
	// 持锁拖死整卷；裸 context.Background() 则完全没有上限。与 rollbackWrite 同一机制。
	cctx, cancel := boundedCleanupCtx(ctx)
	defer cancel()
	// 去重池引用是**数据**：必须在 meta 之前释放/物理删（失败则 dataOK=false，meta 保留）。
	dataOK := true
	if e.dataDir != "" {
		dataOK = s.unrefPoolEntry(cctx, e)
	}
	// **共享分块（同卷复制）的「存在即引用」裁决**：仍有其他条目引用同一
	// (数据容器, 分块名集合) ⇒ 不删数据（源与副本谁先删都安全），只删 meta。
	var blobs []string
	if !s.chunkSetStillReferenced(ownerKey, e) {
		dir := s.dataSeg(e)
		blobs = make([]string, 0, len(e.meta.Chunks)+1)
		for _, ci := range e.meta.Chunks {
			blobs = append(blobs, path.Join(dir, ci.FileName))
		}
		if p := e.meta.Parity; p != nil && p.FileName != "" {
			blobs = append(blobs, path.Join(dir, p.FileName))
		}
	}
	metaPath := path.Join(e.dirSeg, e.metaName)
	if deferBlobs {
		return entryDeletion{blobs: blobs, meta: metaPath, dataOK: dataOK}
	}
	if dataOK {
		dataOK = s.deleteBlobsReport(cctx, blobs)
	}
	if dataOK {
		s.deleteMetaPath(cctx, ownerKey, e)
	}
	return entryDeletion{}
}

// deleteBlobsReport 并行删除数据文件；返回**全部成功**（失败已逐个上报，不再重复报）。
func (s *SecretdataFS) deleteBlobsReport(ctx context.Context, paths []string) bool {
	var failed atomic.Bool
	deletePathsParallel(paths, deleteBlobConcurrency, func(p string) {
		if !s.deleteBlobOrReport(ctx, p) {
			failed.Store(true)
		}
	})
	return !failed.Load()
}

// deleteMetaPath 删除条目 meta（**最后一步**）。失败：保留告警 + 可重试事项；
// 数据已删，重启不会再重建完整文件（meta 残留但分块缺失 = 需 GC/人工上收）。
func (s *SecretdataFS) deleteMetaPath(ctx context.Context, ownerKey string, e *metaEntry) bool {
	cctx, cancel := boundedCleanupCtx(ctx)
	defer cancel()
	err := s.inner.Delete(cctx, path.Join(e.dirSeg, e.metaName))
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return true
	}
	slog.Warn("secretdata: 删除条目 meta 失败（数据文件已删，物理 meta 残留待重试/GC 上收）",
		"key", ownerKey, "meta", e.metaName, "container", e.dirSeg, "error", err)
	s.reportStorageIssue(issueKindBlobCleanupFailed, path.Join(e.dirSeg, e.metaName),
		"删除文件时删 meta 失败（数据已删，meta 残留）：key="+ownerKey+
			" container="+e.dirSeg+" err="+err.Error(), true)
	return false
}

// chunkSetStillReferenced 判定「该条目的分块集合是否仍被**其他**条目共享引用」
// （同卷复制的**存在即引用**引用计数）：按内存索引比对同一数据容器 + 同名分块集合。
//
// 为什么不需要持久化引用计数：共享关系就是「两份 meta 引用同一批 blob」这一事实本身，
// 重启后由索引重建天然恢复；删除时按索引判定最后引用者（O(索引)），因此**源与副本谁先
// 删都安全**，且无需任何新元数据字段/标记。ownerKey 是正在删除或覆盖的条目键（覆盖时索
// 引已指向新条目），必须排除以免把自己算作引用者。调用方须持 s.mu。
func (s *SecretdataFS) chunkSetStillReferenced(ownerKey string, e *metaEntry) bool {
	if e == nil || e.meta == nil {
		return false
	}
	dir := s.dataSeg(e)
	for k, other := range s.index {
		if k == ownerKey || other == nil || other.meta == nil {
			continue
		}
		if s.dataSeg(other) != dir {
			continue
		}
		if sameChunkNames(other.meta, e.meta) {
			return true
		}
	}
	return false
}

// sameChunkNames 判定两份 meta 是否引用同一批分块 blob（同容器 + 同名集合；parity 一并比对）。
func sameChunkNames(a, b *shardseal.Meta) bool {
	if len(a.Chunks) != len(b.Chunks) {
		return false
	}
	for i := range a.Chunks {
		if a.Chunks[i].FileName != b.Chunks[i].FileName {
			return false
		}
	}
	if (a.Parity == nil) != (b.Parity == nil) {
		return false
	}
	return a.Parity == nil || a.Parity.FileName == b.Parity.FileName
}

// unrefPoolEntry 释放去重池引用：引用计数归零时物理删除池 blob。调用方须持 s.mu。
// 若池条目不存在或 blob 名与条目不符（并发 miss 的私有分块）→ 不递减，私有分块留待
// GC 清孤儿（不误删他人共享 blob）。
func (s *SecretdataFS) unrefPoolEntry(ctx context.Context, e *metaEntry) bool {
	if !s.opts.Dedup || e == nil || e.meta == nil || len(e.meta.Chunks) == 0 {
		return true
	}
	key := e.meta.Chunks[0].OrigSHA256
	fileName := e.meta.Chunks[0].FileName
	b, ok := s.dedupPool[key]
	if !ok || b.name != fileName {
		return true
	}
	b.refs--
	if b.refs <= 0 {
		deleted := true
		if s.dedupDir != "" {
			// 与其它锁内远端删除同口径：**有界且不被调用方取消打断**（P2 修复，2026-10-19）。
			cctx, cancel := boundedCleanupCtx(ctx)
			deleted = s.deleteBlobOrReport(cctx, path.Join(s.dedupDir, b.name))
			cancel()
		}
		if deleted {
			delete(s.dedupPool, key)
		}
		return deleted
	}
	return true
}

// chunkHash 是密文块的整块校验值（sink 顺带算，交给内层 UploadHints）。
type chunkHash struct{ md5, crc32 string }

// md5HexOf 计算密文块整块 md5（hex；sink 顺带算，交给内层 UploadHints.MD5——
// baidupcs 免整块重扫；密文是随机内容，md5 非安全用途，仅供百度 ETag 复核/秒传基准）。
func md5HexOf(b []byte) string {
	h := md5.Sum(b) //nolint:gosec // 见函数头注释
	return hex.EncodeToString(h[:])
}

// blobVerifyHashes **单遍**计算密文块的（整块 md5, 逐分块 md5 列表）——分块大小 = syncpkg.BlockMD5Size。
//
// 为什么一起算：大对象批量校验时远端 `md5` 字段不可靠，改以远端 `block_list` 与本列表逐块对账
// （见 syncpkg.VerifyItem.BlockMD5s）；两个摘要来自**同一遍**扫描，避免为对账再整块重扫一遍。
func blobVerifyHashes(blob []byte) (string, []string) {
	if len(blob) == 0 {
		return md5HexOf(nil), nil
	}
	bs := syncpkg.BlockMD5Size
	full := md5.New() //nolint:gosec // 密文随机内容，非安全用途（同 md5HexOf）
	blocks := make([]string, 0, (len(blob)+bs-1)/bs)
	for off := 0; off < len(blob); off += bs {
		seg := blob[off:min(off+bs, len(blob))]
		_, _ = full.Write(seg)
		h := md5.Sum(seg) //nolint:gosec // 见上
		blocks = append(blocks, hex.EncodeToString(h[:]))
	}
	return hex.EncodeToString(full.Sum(nil)), blocks
}

// defaultBlockPolicyFor 返回未显式配置时的**默认分块策略**（按底层本地性分流，2026-10-21
// 用户裁定）：本地卷用 DefaultBlockPolicy（4MiB blocklet，零网络开销大段优）；外部/网盘卷用
// ExternalDefaultBlockPolicy（256KiB blocklet——网盘随机读实测 8 倍提速）。判据委托底层
// LocalVolume 自述（IsLocalVolume()，与 IsLocalVolume 方法同源）；未实现该接口 ⇒ 按外部
// 处理（外部卷无本地性自述是默认语义）。显式 opts.Block 由调用方覆盖，不进本函数。
func defaultBlockPolicyFor(inner syncpkg.FS) shardseal.BlockPolicy {
	if lv, ok := inner.(syncpkg.LocalVolume); ok && lv.IsLocalVolume() {
		return shardseal.DefaultBlockPolicy()
	}
	return shardseal.ExternalDefaultBlockPolicy()
}

// nameListerUnsupported 只告警一次（避免每容器刷屏）：用于确认装配期是否走了
// 轻量列举（外部卷逐条补 size 会显著拖慢启动并可能触发网盘限流）。
var nameListerUnsupported sync.Once

// tryLoadIndexSnapshot 尝试用加密索引快照恢复内存索引（外部卷启动成本主项：
// 452 次 meta blob 下载）。命中条件：快照可解密 + 容器集合一致 + 抽样 Stat 通过。
// 任一不满足 ⇒ false（调用方回退全量扫描，安全语义不变）。
func (s *SecretdataFS) tryLoadIndexSnapshot(ctx context.Context, containers []string) bool {
	snap, ok := s.loadIndexSnapshot()
	if !ok {
		return false
	}
	if !snapshotContainersMatch(snap, containers) {
		slog.Info("secretdata: 索引快照容器集合已变化（回退全量扫描）",
			"snapshot", len(snap.Containers), "current", len(containers))
		return false
	}
	if verr := s.verifySnapshotSample(ctx, snap); verr != nil {
		slog.Warn("secretdata: 索引快照抽样校验失败（回退全量扫描）", "error", verr)
		return false
	}
	s.applyIndexSnapshot(snap)
	slog.Info("secretdata: 索引快照命中（跳过全量 meta 扫描）",
		"entries", len(snap.Entries), "containers", len(snap.Containers))
	return true
}

// walkContainerChild 列举单个子容器并递归（独立方法以控制 dirContainers 的认知复杂度）。
// 信号量只覆盖**外部调用**（不持锁递归）⇒ 不会因父等子而死锁。
func (s *SecretdataFS) walkContainerChild(ctx context.Context, p string, depth int,
	sem chan struct{}, wg *sync.WaitGroup, walk func(string, []syncpkg.Entry, int),
	setErr func(error), mu *sync.Mutex, out *[]string) {
	defer wg.Done()
	sem <- struct{}{}
	sub, skip, err := s.listSubContainer(ctx, p)
	<-sem
	if err != nil {
		setErr(err)
		return
	}
	if skip {
		return
	}
	// **完全空的目录不是容器**（2026-12-04 真机）：新布局的「空容器」也含目录 meta 文件 ⇒
	// 0 条目目录只能是遗留空壳（如内部凭据存储里 2026-10-14 的 `meta/`）。若把它当容器，
	// 就会走到「卷非空但**无任何容器目录 meta 可解密**」⇒ 误报整卷密钥错误。
	if len(sub) == 0 {
		slog.Debug("secretdata: 跳过完全空的目录（非容器，遗留空壳）", "dir", p)
		return
	}
	// 登记在**确认非空之后**（此前是先登记再列举 ⇒ 空壳也会进容器集合）。
	mu.Lock()
	*out = append(*out, p)
	mu.Unlock()
	walk(p, sub, depth+1)
}

// 确定性临时工作目录（设计 §9.2）：名字 = <temp>/<kind><pid>-<sha256(key)[:16]>。
//
// 为什么这样命名：
//   - key = 逻辑 rel（同一逻辑文件的写任务）⇒ 同任务重跑**复用同目录**（不再随机堆积），
//     不同任务 ⇒ 不同目录（天然并行）；
//   - 含 pid ⇒ 即便 Options.TempDir 被显式配置为多进程共享，也不会跨进程踩踏
//     （本层不可 import pkg/server/filelock；且默认 temp 根 <Temp>/sproxy-secretdata/<pid>-<rand>
//     本就按进程隔离，故**无需**跨进程锁）；
//   - kind 前缀（sd-ch- / sd-dd-）便于人工与 tempclean 识别。
const (
	chunkTempPrefix = "sd-ch-"
	dedupTempPrefix = "sd-dd-"
	// metaTempPrefix 是 **meta blob 暂存文件**的工作目录前缀（延迟上传需要真实暂存路径，
	// 见 features.go uploadBlobStagedDeferred）。
	metaTempPrefix = "sd-mt-"
)

// chunkTempDirName 返回确定性临时目录**名**（不含父路径）。key 为逻辑 rel。
func chunkTempDirName(kind, key string) string {
	return fmt.Sprintf("%s%d-%s", kind, os.Getpid(), shardseal.Hash256([]byte(key))[:16])
}

// newChunkTempDir 在卷临时根下创建/复用确定性命名的工作目录，返回目录与幂等释放函数
// （删除目录 + 释放进程内互斥）。失败返回错误（调用方按各自回退链处理）。
//
// 安全（设计 §9.2）：目录 0700；**不跟随符号链接**（先 Lstat 判定类型，symlink/非目录一律拒绝）；
// 复用已存在目录时先清空（避免上次中断残留的分块被误上传）——不放宽任何既有权限。
func (s *SecretdataFS) newChunkTempDir(kind, key string) (string, func(), error) {
	dir := filepath.Join(s.temp, chunkTempDirName(kind, key))
	unlock := s.tmpDirMu.acquire(dir)
	if err := ensureOwnedTempDir(dir); err != nil {
		unlock()
		return "", nil, err
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = os.RemoveAll(dir)
			unlock()
		})
	}
	return dir, release, nil
}

// ensureOwnedTempDir 确保 dir 是一个**本进程拥有的空目录**（0700）。
// 不跟随符号链接：叶子为 symlink 直接拒绝（防可预测路径被预置）。
func ensureOwnedTempDir(dir string) error {
	fi, err := os.Lstat(dir)
	switch {
	case err == nil && fi.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("secretdata: 临时目录被符号链接占用（拒绝跟随）: %s", dir)
	case err == nil && !fi.IsDir():
		return fmt.Errorf("secretdata: 临时路径被非目录占用: %s", dir)
	case err == nil:
		if rerr := os.RemoveAll(dir); rerr != nil {
			return fmt.Errorf("secretdata: 清理旧临时目录失败: %w", rerr)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("secretdata: 检查临时目录失败: %w", err)
	}
	if merr := os.Mkdir(dir, 0o700); merr != nil {
		// 用 Mkdir（而非 MkdirAll）：**叶子**必须新建（不复用旧目录）——只在父链缺失时补建一次。
		//
		// 背景（2026-11-16 线上回归）：原实现假定「卷临时根已存在」，但实操中**进程临时根可能不在**
		// （进程被重启后旧根已清、或根被临时清理器回收）⇒ Mkdir 恒 ENOENT ⇒ 每次都走「本地 staging
		// 不可用 ⇒ 内存交付」降级链 ⇒ 写入变慢且重读源（实测 50 MiB 写入被拖到 19 分钟）。
		// 这里**仅补建缺失的父链**（MkdirAll，0700），叶子仍用 Mkdir 新建 ⇒ 既不误复用旧目录，
		// 也不再把「临时根缺失」误判为不可用（磁盘满/不可写等真实故障仍会如实报错）。
		if !errors.Is(merr, fs.ErrNotExist) {
			return fmt.Errorf("secretdata: 创建临时目录失败: %w", merr)
		}
		if perr := os.MkdirAll(filepath.Dir(dir), 0o700); perr != nil {
			return fmt.Errorf("secretdata: 创建临时根失败: %w", perr)
		}
		if merr2 := os.Mkdir(dir, 0o700); merr2 != nil {
			return fmt.Errorf("secretdata: 创建临时目录失败: %w", merr2)
		}
	}
	return nil
}

// tmpDirLocks 是「按绝对路径串行化」的进程内互斥（refcount 归零即回收，避免 map 无界增长）。
type tmpDirLocks struct {
	mu    sync.Mutex
	locks map[string]*tmpDirLock
}

type tmpDirLock struct {
	mu   sync.Mutex
	refs int
}

// acquire 取得 key 对应的互斥，返回幂等释放函数。
func (t *tmpDirLocks) acquire(key string) func() {
	t.mu.Lock()
	if t.locks == nil {
		t.locks = map[string]*tmpDirLock{}
	}
	l := t.locks[key]
	if l == nil {
		l = &tmpDirLock{}
		t.locks[key] = l
	}
	l.refs++
	t.mu.Unlock()

	l.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Unlock()
			t.mu.Lock()
			l.refs--
			if l.refs == 0 {
				delete(t.locks, key)
			}
			t.mu.Unlock()
		})
	}
}

// tempRootName 是默认临时目录的**固定父目录**名（旧实现直接在 os.TempDir() 下散落
// `sproxy-secretdata-<rand>`，进程被杀/WSL 崩溃/装配失败时 Close 未执行 ⇒ 实测残留 208 个）。
const tempRootName = "sproxy-secretdata"

// staleTempMaxAge 是孤儿临时目录的判定阈值：超过该时长未更新即视为遗留（进程被杀残留）。
// 取 6h 以避开「长时间运行的实例但恰好空闲」的误删风险（其目录内文件仍会更新 mtime）。
const staleTempMaxAge = 6 * time.Hour

// newDefaultTempDir 创建本进程的临时目录：<TempDir>/sproxy-secretdata/<pid>-<rand>，
// 并在创建前清理**孤儿**（旧散落前缀 + 本父目录下超龄子目录）。
//
// 为什么需要清理：默认临时目录由 Close 负责删除，但进程被强杀（WSL 崩溃、taskkill）时
// 不会执行 ⇒ 每次启动每卷各留一个空目录，长期累积（实测 208 个）。
func newDefaultTempDir() (string, error) {
	parent := filepath.Join(os.TempDir(), tempRootName)
	cleanupStaleTempDirs(parent)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(parent, fmt.Sprintf("%d-", os.Getpid()))
}

// cleanupStaleTempDirs 清理孤儿临时目录（best-effort）：复用 pkg/tempclean 的**唯一实现**
// （覆盖旧散落前缀、固定父目录与客户端/multipart 残留），按 mtime 超龄判定。
func cleanupStaleTempDirs(_ string) {
	tempclean.CleanupStale(staleTempMaxAge)
}

// metaCacheBudget 把配置值规范化为 L1b 预算：**负值保持 <0（表示关闭缓存）**、零值 ⇒ 默认。
// **唯一口径**：`newMetaEntryCache` 与并发闸（`metaLoadConcurrency`）都从这里取值，
// 避免两处各写一套判断而漂移（`newMetaEntryCache` 的语义本就是 <0 ⇒ nil、0 ⇒ 默认）。
func metaCacheBudget(cfg int64) int64 {
	if cfg == 0 {
		return defaultMetaCacheBytes
	}
	return cfg // <0 原样传递 = 关闭
}

// dirNameOf 返回逻辑目录的**自身名**（容器名与 dir_id 派生的唯一输入；根目录返回 ""）。
// 只依赖自身名 ⇒ 父改名/移动无需级联，同一目录在任何父下完全一致（2026-11-18 用户裁定）。
func dirNameOf(dirPath string) string {
	p := strings.Trim(dirPath, "/")
	if p == "" {
		return ""
	}
	return path.Base(p)
}
