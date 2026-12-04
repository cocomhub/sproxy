// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context"
	"crypto/md5" //nolint:gosec // 密文块 md5（baidupcs ETag 复核/秒传基准），非安全用途
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path"
	"strconv"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// copyContentBlobs 把条目的**内容分块 + parity** 物理复制到目标容器（不复制 meta——
// 改名路径的 meta 由 renameFileLocked 单独按新名写入）。内容零改动（纯字节复制，保 blob
// mtime）；去重文件分块在池容器 ⇒ 无需搬移，直接返回。失败回滚已复制项。
func (s *SecretdataFS) copyContentBlobs(ctx context.Context, e *metaEntry, targetContainer string) ([]string, error) {
	if e.dataDir != "" {
		return nil, nil // 去重文件：分块在池容器（全卷共享）⇒ 不拷贝（副本保留 dataDir 指向池）
	}
	// **staging 预留（对齐写路径）**：跨容器复制落本地 tmp 再上传，必须与写面同口径预留
	// staging 配额（2026-10-27，用户「继续优化 secretdata/baidupcs 场景」）——否则本地磁盘
	// 打满上限时复制绕过配额直接落盘（口径漂移 + 打满风险）。预测量 = Σ 各 blob 密文峰值
	// （每 blob 一份 tmp），与写路径 stagingReserve 同型。预留失败 fail-closed（不动数据）。
	need := int64(0)
	for _, ci := range e.meta.Chunks {
		need += cipherPeak(ci.EncSize)
	}
	if p := e.meta.Parity; p != nil {
		need += cipherPeak(p.EncSize)
	}
	if _, rerr := s.stagingReserveBytes(ctx, need); rerr != nil {
		return nil, rerr
	}
	var uploaded []string
	rollback := func() { s.rollbackWrite(ctx, uploaded, nil) } // 有界且不被调用方取消打断（P2 修复 2026-10-19）
	for _, ci := range e.meta.Chunks {
		dst := path.Join(targetContainer, ci.FileName)
		// **先登记后拷贝**（P2 修复，2026-10-19）：内层「写成功但复核失败」时目标 blob 已落远端，
		// 登记在后即漏 ⇒ 孤儿。
		uploaded = append(uploaded, dst)
		if cerr := s.copyBlob(ctx, path.Join(e.dirSeg, ci.FileName), dst, e.mtime); cerr != nil {
			rollback()
			return nil, cerr
		}
	}
	// Erasure parity：随文件一并搬移（目标保留 XOR 冗余、源 parity 不再孤立）。
	if p := e.meta.Parity; p != nil {
		dst := path.Join(targetContainer, p.FileName)
		uploaded = append(uploaded, dst)
		if cerr := s.copyBlob(ctx, path.Join(e.dirSeg, p.FileName), dst, e.mtime); cerr != nil {
			rollback()
			return nil, cerr
		}
	}
	return uploaded, nil
}

// deleteContentBlobs 删条目在源容器的**内容分块 + parity**（**不动 meta**）：跨容器移动的
// 收尾步（目标已自洽后才调用）。去重引用条目的分块在池容器（共享）⇒ 不删（归 unrefPoolEntry
// 裁决）。best-effort：失败残留孤儿，交可选 GC 上收。
func (s *SecretdataFS) deleteContentBlobs(ctx context.Context, e *metaEntry) {
	if e.dataDir != "" {
		return
	}
	// 调用方持 s.mu（移动/删除收尾）⇒ 远端删除必须**有界**（挂起即持锁拖死整卷，P2 修复 2026-10-19）。
	cctx, cancel := boundedCleanupCtx(ctx)
	defer cancel()
	for _, ci := range e.meta.Chunks {
		s.deleteBlobOrReport(cctx, path.Join(e.dirSeg, ci.FileName))
	}
	if p := e.meta.Parity; p != nil && p.FileName != "" {
		s.deleteBlobOrReport(cctx, path.Join(e.dirSeg, p.FileName))
	}
}

// copyBlob 物理复制底层 blob 到目标路径（保持源 blob mtime，移动不改物理时间戳；
// 内容零改动 → 哈希不变）。
//
// 2026-10-27 流式化（用户「继续优化 secretdata/baidupcs 场景」）：旧实现 `readBlob` 整
// blob 读入内存 + `uploadBlob(bytes.Reader)` ⇒ ① 大 blob 复制内存峰值 2×；② 无 staging
// 路径复用（baidupcs 场景二次落盘 + 整块重扫）。本实现改为：`OpenRead(src)` 流式写本地
// tmp（内存 O(1)，落盘已由调用方 staging 预留约束）→ 顺带算整块 md5/crc32 → 经
// `syncpkg.WithStagedLocalPath` + UploadHints 交内层（baidupcs 识别 staged 路径 ⇒
// `PutFromStagedPath` 零二次落盘、免整块重扫）→ 删除 tmp（生命周期契约：stagedPath
// 只读，内层返回后才能删）。
func (s *SecretdataFS) copyBlob(ctx context.Context, src, dst string, mtime int64) error {
	rc, oerr := s.inner.OpenRead(ctx, src)
	if oerr != nil {
		return fmt.Errorf("secretdata: 读源 blob %s 失败: %w", src, oerr)
	}
	defer rc.Close()
	mt := mtime
	if e, serr := s.inner.Stat(ctx, src); serr == nil && e != nil && e.MTime > 0 {
		mt = e.MTime
	}
	// 流式写本地 tmp（同时算整块 md5/crc32/size），内存 O(1)。
	tmpPath, size, hashes, terr := s.stageBlobCopy(ctx, rc, src)
	if terr != nil {
		return terr
	}
	defer func() { _ = os.Remove(tmpPath) }() // stagedPath 只读：内层返回后才可删

	// 经 staged 路径 + 上传提示交内层（baidupcs 复用该路径零二次落盘、免整块重扫）。
	// reader 传 tmp 文件句柄：内层支持 staged 复用（baidupcs `StagedPathReuse`）时忽略它、
	// 直接消费该路径；不支持的内层（LocalFS 等）则从该句柄流式读（内存 O(1)）。
	src2, oerr2 := os.Open(tmpPath)
	if oerr2 != nil {
		return fmt.Errorf("secretdata: 重开本地 blob 临时文件失败: %w", oerr2)
	}
	defer src2.Close()
	wctx := syncpkg.WithStagedLocalPath(ctx, tmpPath)
	if size > 0 {
		wctx = syncpkg.WithUploadHints(wctx, &syncpkg.UploadHints{
			RandomContent: true,
			Size:          size,
			MD5:           hashes.md5,
			CRC32:         hashes.crc32,
		})
	}
	if werr := deliverStaged(wctx, s.inner, dst, tmpPath, src2, size, mt); werr != nil {
		return fmt.Errorf("secretdata: 写入目标 blob %s 失败: %w", dst, werr)
	}
	return nil
}

// blobCopyHashes 是 stageBlobCopy 顺带算出的整块校验和（上传提示用）。
type blobCopyHashes struct {
	md5   string
	crc32 string
}

// stageBlobCopy 把 rc 流式拷到本地 tmp（同时算 md5/crc32/size），返回 tmp 路径/大小/哈希。
// 失败时清理 tmp；reader 错误如实上抛（调用方不做部分回滚——tmp 已删）。
func (s *SecretdataFS) stageBlobCopy(ctx context.Context, rc io.Reader, src string) (string, int64, blobCopyHashes, error) {
	tmp, terr := os.CreateTemp(s.temp, "cp-blob-*")
	if terr != nil {
		return "", 0, blobCopyHashes{}, fmt.Errorf("secretdata: 复制 blob 创建临时文件失败: %w", terr)
	}
	tmpPath := tmp.Name()
	h := md5.New() //nolint:gosec // 密文随机内容，非安全用途（同 uploadBlob）
	crc := crc32.NewIEEE()
	size := int64(0)
	buf := make([]byte, 128*1024)
	for {
		n, rerr := rc.Read(buf)
		if n > 0 {
			if _, werr := tmp.Write(buf[:n]); werr != nil {
				tmp.Close()
				os.Remove(tmpPath)
				return "", 0, blobCopyHashes{}, fmt.Errorf("secretdata: 写本地 blob 临时文件失败: %w", werr)
			}
			_, _ = h.Write(buf[:n])
			_, _ = crc.Write(buf[:n])
			size += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			tmp.Close()
			os.Remove(tmpPath)
			return "", 0, blobCopyHashes{}, fmt.Errorf("secretdata: 读源 blob %s 中断: %w", src, rerr)
		}
	}
	if cerr := tmp.Close(); cerr != nil {
		os.Remove(tmpPath)
		return "", 0, blobCopyHashes{}, fmt.Errorf("secretdata: 关闭本地 blob 临时文件失败: %w", cerr)
	}
	return tmpPath, size, blobCopyHashes{
		md5:   hex.EncodeToString(h.Sum(nil)),
		crc32: strconv.FormatUint(uint64(crc.Sum32()), 10),
	}, nil
}

// pruneEmptyDirsLocked 从 from 起向上回收空目录（Imp-1：删干净、重启不复现）：目录无文件
// 且无子目录 → 删除其容器残留（目录 meta + 遗留/孤儿分块）并注销映射；遇到非空目录或根
// 停止。调用方持有 s.mu（deleteFile 在 Lock 下调用）。
func (s *SecretdataFS) pruneEmptyDirsLocked(ctx context.Context, from string) {
	// **有在途写时不回收容器**（P0 修复，2026-10-21）：写路径在 ensureContainer 与 commitLocked
	// **之间不持锁**上传分块/meta；此刻 dirHasContentLocked 只看 s.index（新条目尚未提交）⇒
	// 会判「空目录」并 removeEmptyContainerLocked 把在途写**已上传的分块与 meta 全部删掉**
	// （随后 commit 仍返回成功 ⇒ 幽灵条目；若底层重建容器目录则留下无目录 meta 的容器，
	// 重启后整容器 fail-closed 跳过 ⇒ 已确认的上传永久消失）。
	// 判据与 GC 一致（GC 亦有 writesInFlight>0 即放弃本轮的门禁）：代价只是空容器延后回收
	// ——下一次删除/GC 会再收。
	if s.writesInFlight > 0 {
		return
	}
	d := from
	for d != "" {
		if s.dirHasContentLocked(d) {
			return
		}
		container, ok := s.dirSegs[d]
		if !ok {
			return // 无容器（虚拟/已删）
		}
		s.removeEmptyContainerLocked(ctx, container, d)
		d = parentDirOf(d)
	}
}

// findDirMetaBlob 定位容器内的目录 meta（q 标记）并读回其加密 blob。
func findDirMetaBlob(ctx context.Context, inner syncpkg.FS, container string) (string, []byte, error) {
	entries, err := inner.ListDir(ctx, container)
	if err != nil {
		return "", nil, fmt.Errorf("secretdata: 列容器 %s 失败: %w", container, err)
	}
	for _, f := range entries {
		if f.IsDir || shardseal.ClassifyName(f.Name) != shardseal.KindDirMeta {
			continue
		}
		b, rerr := readBlob(ctx, inner, path.Join(container, f.Name))
		if rerr != nil {
			continue
		}
		return f.Name, b, nil
	}
	return "", nil, fmt.Errorf("secretdata: 容器 %s 无目录 meta，无法更新目录引用", container)
}

// writeDirMetaLocked 加密落盘目录 meta（盐确定性派生自 meta 明文 + 卷密钥 + 新 blob 名，沿用原 mtime）。
func (s *SecretdataFS) writeDirMetaLocked(ctx context.Context, container string, dm *dirMeta) (string, error) {
	dmJSON, merr := json.Marshal(dm)
	if merr != nil {
		return "", merr
	}
	// 盐派生自 meta 明文（设计 §9 第 7 项）——同明文同卷 ⇒ 同盐（不再是 RandSalt）。
	salt, serr := shardseal.DeriveBytes(s.secret, dirMetaSaltLabel, dmJSON, shardseal.SaltLen)
	if serr != nil {
		return "", serr
	}
	key, kerr := shardseal.DeriveKey(s.secret, salt, s.algoVer)
	if kerr != nil {
		return "", kerr
	}
	blob, berr := shardseal.EncryptMetaJSON(key, salt, dmJSON, s.metaPadTargetFor(dmJSON), s.convergent)
	if berr != nil {
		return "", berr
	}
	// 命名：首/末段 = 同一加密 dir-meta blob 的两窗口（offset 0/16）base62；
	// 中段 = 目录 id（base62 9 字符，与生成端一致）。
	name, nerr := dirMetaNameFor(s.convergent, blob, dm.DirID)
	if nerr != nil {
		return "", nerr
	}
	mt := dirMetaMTime(dm.MTime)
	// **失败即清理**（P2 修复，2026-10-19）：内层「写成功但复核失败」时 dir meta blob 已落远端，
	// 不删即永久孤儿（此前是「写后登记」族漏点之一）。
	if werr := s.uploadAndCleanupOnFail(ctx, path.Join(container, name), blob, s.blobMTime(mt)); werr != nil {
		return "", fmt.Errorf("secretdata: 写目录 meta %s 失败: %w", name, werr)
	}
	return name, nil
}

// dirMetaMTime 把目录 meta 的 RFC3339Nano 时间串转回 UnixNano（写新 meta 沿用原时间）。
func dirMetaMTime(s string) int64 {
	if s == "" {
		return 0
	}
	if tm, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return tm.UnixNano()
	}
	return 0
}

// metaPadTarget 返回文件/目录 meta 加密 pad 目标（整块落盘总长），默认 = Block.Min
// 抖动态：[base, 2×base)，受统一格式 R 地板（8B 长度头：128+8+32+12+16=196B）约束向下钳制到 ≥196。
// MetaPadBytes 为 sizex.ByteSize，内部按 int64 计算（显式转换）。
func (s *SecretdataFS) metaPadTarget() int { return s.metaPadTargetFor(nil) }

// metaPadBase 返回 padding 的**下界基准**（= MetaPadBytes，退化到 Block.Min，最后 196）。
func (s *SecretdataFS) metaPadBase() int64 {
	base := int64(s.opts.MetaPadBytes)
	if base <= 0 {
		base = s.opts.Block.Min
	}
	if base <= 0 {
		base = 196
	}
	return base
}

// metaPadTargetFor 返回某个 meta 明文对应的 **确定性** padding 目标长度。
//
// ★ 为什么必须确定性（2026-11-18 用户裁定）：设计目标是「**同一密钥 + 同一内容 + 同一路径 ⇒
// 产物逐字节相同**」（本地卷与远端卷一致、两个独立卷一致）。此前用 `RandN(base)` 随机化 padding
// ⇒ 同一文件两次写入的 **meta 密文字节与名字都不同** ✗（实测两卷对比：chunk blob 相同，
// meta blob 大小 2.03MB vs 1.40MB ⇒ 名字随之不同）。
//
// 隐私目标不变：目标长度由**明文摘要**派生 ⇒ 不同内容仍落在 [base, 2*base) 区间内分散，
// 不暴露 meta 真实长度。
func (s *SecretdataFS) metaPadTargetFor(plain []byte) int {
	base := s.metaPadBase()
	var off int64
	if len(plain) > 0 {
		sum := sha256.Sum256(plain)
		off = int64(binary.BigEndian.Uint64(sum[:8]) % uint64(base))
	}
	return int(max(base+off, 196))
}

// metaPadTargetMax 是 padding 的**上界**（容量/预留估算用；实际值 ∈ [base, 2*base)）。
func (s *SecretdataFS) metaPadTargetMax() int {
	base := s.metaPadBase()
	return int(max(2*base, 196))
}

// mtimeString 把 UnixNano 转 RFC3339Nano（目录 meta 的 mtime 字段）。
// applyOriginalCTime 记录/保留原始文件的 **ctime**（创建时间，UTC RFC3339Nano）：
//   - 覆盖写（索引已有条目且其 meta 带 CTime）→ 保留首次创建时间（真 ctime 语义）；
//   - 新写/旧条目无 CTime → 记为当前时刻。
//
// 用户裁定 2026-10-28：加密卷产物必须能读到原始 ctime（此前 OriginalInfo.CTime 恒空）。
func (s *SecretdataFS) applyOriginalCTime(key string, m *shardseal.Meta) {
	if m == nil {
		return
	}
	if m.Original.CTime != "" {
		return // 调用方已给（如复制保留）
	}
	s.mu.RLock()
	e, ok := s.index[key]
	s.mu.RUnlock()
	if ok && e != nil && e.meta != nil && e.meta.Original.CTime != "" {
		m.Original.CTime = e.meta.Original.CTime // 覆盖写：保留创建时间
		return
	}
	// ★ 确定性（2026-11-18 用户裁定）：ctime **必须来自源文件时间**（既有规则），而调用方
	// 只提供 mtime 时就用它作创建时间（同一输入 ⇒ 同一 ctime）。**绝不写 wall clock**：
	// 否则同一内容两次写入的 meta 字节不同 ⇒ 派生不稳定 ✗（实测两卷对比 meta 名不一致）。
	// 都没给 ⇒ 留空（调用方/展示层按 mtime 回退），同样确定性。
	if m.Original.MTime != "" {
		m.Original.CTime = m.Original.MTime
	}
}

func mtimeString(mtime int64) string {
	if mtime <= 0 {
		return ""
	}
	return time.Unix(0, mtime).UTC().Format(time.RFC3339Nano)
}
