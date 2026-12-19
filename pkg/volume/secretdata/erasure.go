// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// XOR 奇偶纠错（k-of-k+1，纯 XOR、纯 stdlib；任务 9d）。Options.Erasure=true 时写路径为
// ≥2 个数据分块生成奇偶校验段（meta.Parity 记录映射）；读路径某分块缺失（底层读失败）
// → 用 parity ^ 其余分块恢复其明文再解密。数学：parity = XOR 全部数据分块明文（按 max
// 长补零对齐）；任一分块丢失 = parity ^ 其余分块（XOR 恒等式），按该分块真实长度截断。
// parity 段自身按统一 blob 格式加密落盘（独立分块文件），有 secret 即可独立解密。

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"

	"github.com/cocomhub/sproxy/pkg/errtext"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// writeErasureParity 在写路径为 out 的 ≥2 个数据分块生成 XOR parity 段：
//  1. 从整文件明文按 meta 分块偏移切出各分块明文；
//  2. 各分块按 max 长补零对齐 → XORParity 得 parity 明文（maxLen 长）；
//  3. 单块加密 parity 明文 → 独立分块 blob（落在调用方给定的 tmp 目录），经既有暂存复用机制
//     上传到底层数据目录（见 uploadLocalChunk）；
//  4. 记录 meta.Parity（FileName/PlainLen/EncSize/ChunkCount），并把上传路径追加到 uploaded。
//
// 须在 encryptMetaBlob 之前调用（meta 需含 parity 引用）。非纠错 / 单分块文件跳过。
//
// 段类型偏差（审查 Minor-3）：parity blob 的 blocklet 用 **Data 类型**而非
// BlockletTypeParity(0x13)——validateBlocklets 拒绝与已用区间重叠的非数据段，单个 0x13
// 段会与非空数据区间冲突；parity 语义由 meta.Parity 承载（等价、不误读），0x13 常量保持
// 预留槽位供未来演化。
func (s *SecretdataFS) writeErasureParity(ctx context.Context, container, tmp string, out *shardseal.EncryptionResult, data []byte, mtime int64, uploaded *[]string) error {
	plains, err := chunkPlainTexts(data, out.Meta.Chunks)
	if err != nil {
		return err
	}
	parity, maxLen, perr := parityPlainOf(plains)
	if perr != nil {
		return fmt.Errorf("secretdata: parity 计算失败: %w", perr)
	}
	enc, local, berr := s.encryptContentSingle(parity, "parity", tmp)
	if berr != nil {
		return fmt.Errorf("secretdata: parity 分块加密失败: %w", berr)
	}
	// 与数据分块同口径：以**本地分块文件**为源上传，并经 `WithStagedLocalPath` 交内层复用
	// （内层跨其上传/重试/秒传刷新复用同一路径；源 ∈ 本地文件 ⇒ 零二次拷贝、秒传零重算）。
	if werr := s.uploadLocalChunk(ctx, container, enc.ChunkNames[0], local, s.blobMTime(mtime), chunkHash{}, uploaded); werr != nil {
		return fmt.Errorf("secretdata: 上传 parity %s 失败: %w", enc.ChunkNames[0], werr)
	}
	out.Meta.Parity = &shardseal.ParityInfo{
		FileName:   enc.ChunkNames[0],
		PlainLen:   maxLen,
		EncSize:    enc.Meta.Chunks[0].EncSize,
		ChunkCount: len(out.Meta.Chunks),
	}
	return nil
}

// chunkPlaintexts 从整文件明文按 meta 各分块 Offset/OrigSize 切出分块明文（顺序与
// meta.Chunks 一致）。越界 fail-closed。
func chunkPlainTexts(data []byte, chunks []shardseal.ChunkInfo) ([][]byte, error) {
	out := make([][]byte, 0, len(chunks))
	for _, c := range chunks {
		if c.Offset < 0 || c.Offset+c.OrigSize > int64(len(data)) {
			return nil, fmt.Errorf("secretdata: 分块 %s 区间 [%d,%d) 越出明文 %d",
				c.FileName, c.Offset, c.Offset+c.OrigSize, len(data))
		}
		out = append(out, data[c.Offset:c.Offset+c.OrigSize])
	}
	return out, nil
}

// parityPlainOf 计算 k 个数据分块明文的 XOR parity（k-of-k+1）。各块按 max 长左对齐补零
// 对齐后 XOR → parity（maxLen 长）。len(blocks)<2 不做纠错。返回 (parity, maxLen)。
func parityPlainOf(blocks [][]byte) ([]byte, int64, error) {
	if len(blocks) < 2 {
		return nil, 0, fmt.Errorf("secretdata: 需 ≥2 个数据分块才可生成 parity（got %d）", len(blocks))
	}
	maxL := 0
	for _, b := range blocks {
		if len(b) > maxL {
			maxL = len(b)
		}
	}
	if maxL == 0 {
		return nil, 0, fmt.Errorf("secretdata: 数据分块为空，无法生成 parity")
	}
	padded := make([][]byte, len(blocks))
	for i, b := range blocks {
		p := make([]byte, maxL)
		copy(p, b)
		padded[i] = p
	}
	parity, err := shardseal.XORParity(padded...)
	if err != nil {
		return nil, 0, err
	}
	return parity, int64(maxL), nil
}

// recoverMissingPlaintext 用 XOR parity 恢复缺失分块 ci 的明文（长度 == ci.OrigSize）。
// 过程：解密 parity 明文（maxLen 长）→ 读其余分块 blob 并解出明文（各左对齐补零到
// maxLen）→ RecoverFromParity(parity ^ 其余) → 按 ci.OrigSize 截断。其余分块任一缺失
// （k-of-k+1 只容忍 1 块丢失）或解密失败即 fail-closed。
func (s *SecretdataFS) recoverMissingPlaintext(ctx context.Context, e *metaEntry, ci shardseal.ChunkInfo) ([]byte, error) {
	p := e.meta.Parity
	if p == nil {
		return nil, fmt.Errorf("secretdata: 文件 %q 无 parity 记录，无法恢复分块 %s", e.meta.Original.Name, ci.FileName)
	}
	if int64(ci.OrigSize) > p.PlainLen {
		return nil, fmt.Errorf("secretdata: 分块 %s OrigSize=%d 越出 parity PlainLen=%d", ci.FileName, ci.OrigSize, p.PlainLen)
	}
	parBlob, err := readBlob(ctx, s.inner, path.Join(s.dataSeg(e), p.FileName))
	if err != nil {
		return nil, fmt.Errorf("secretdata: 读 parity %s 失败: %w", p.FileName, err)
	}
	parPlain, derr := shardseal.DecryptChunkStandalone(s.secret, parBlob)
	if derr != nil {
		return nil, fmt.Errorf("secretdata: 解密 parity %s 失败: %w", p.FileName, derr)
	}
	others := make([][]byte, 0, len(e.meta.Chunks)-1)
	for _, oci := range e.meta.Chunks {
		if oci.Index == ci.Index {
			continue
		}
		b, oerr := s.readChunkBlob(ctx, e, oci)
		if oerr != nil {
			return nil, fmt.Errorf("secretdata: 恢复需其余分块齐全（%s 缺失）: %w", oci.FileName, oerr)
		}
		opl, perr := shardseal.DecryptChunkStandalone(s.secret, b)
		if perr != nil {
			return nil, fmt.Errorf("secretdata: 解密分块 %s 失败: %w", oci.FileName, perr)
		}
		padded := make([]byte, p.PlainLen)
		copy(padded, opl)
		others = append(others, padded)
	}
	rec, rerr := shardseal.RecoverFromParity(parPlain, others, ci.Index)
	if rerr != nil {
		return nil, rerr
	}
	plain := rec[:ci.OrigSize]
	if verr := verifyRecoveredChunk(ci, plain); verr != nil {
		return nil, verr
	}
	return plain, nil
}

// readChunkBlobOrErase 读取分块 ci 的 blob；底层缺失且纠错启用 → 恢复明文后用**文件级
// key/salt** 重加密为单 blocklet blob（DecryptFile 走统一 blob 解密，blob 内 salt==meta.Salt
// verifyRecoveredChunk 校验 parity 恢复出的分块明文与 meta 记录一致（fail-closed）。
//
// 为什么必须有：k-of-k+1 的 XOR parity **只能恢复一块**——缺失多于一块时 RecoverFromParity 仍会
// 「成功」返回**垃圾**（XOR 组合无自校验）。旧读路径靠「服务首字节之前」的整文件 SHA-256 兜底；
// 读路径流式化后（2026-10-18 Step 2）该校验移到 EOF ⇒ 恢复路径必须**自己**按 ci.OrigSHA256
// 校验，否则会把垃圾当明文返回（静默错内容 ✗）。无 OrigSHA256 时**拒绝**（恢复结果无从校验）。
func verifyRecoveredChunk(ci shardseal.ChunkInfo, plain []byte) error {
	if ci.OrigSHA256 == "" {
		return fmt.Errorf("secretdata: 分块 %s 无 OrigSHA256，恢复结果无法校验（fail-closed）", ci.FileName)
	}
	sum := sha256.Sum256(plain)
	if hex.EncodeToString(sum[:]) != ci.OrigSHA256 {
		return fmt.Errorf("%w: 分块 %s 由 parity 恢复的内容与 meta 记录不符（缺失块数超过 parity 能力）",
			shardseal.ErrIntegrityMismatch, ci.FileName)
	}
	return nil
}

// fileLevelKey 返回条目的文件级派生 key 与盐（meta.Salt base64 解码 + DeriveKey）。
//
// **2026-10-25 性能修复：派生结果走 keyCache**。此前每次调用都全量 scrypt——
// `OpenRangeRead` 每个读窗口（4MiB）调一次 ⇒ 8MiB chunk 就付 2×scrypt（standard 档
// 实测 26.5ms/次，占热路径单 chunk 178ms 的 ~30%）。同一文件 salt 恒定 ⇒ 派生 key
// 完全可复用（keyCache 已存在，decryptBlob 早已在用，本函数是遗漏点）。
//
// 缓存 key 带 `file|<saltHex>|<algoVersion>` 前缀：与 decryptBlob 的纯 saltHex 键
// 隔离（后者恒用本 FS 的 s.algoVer，而本函数用 meta 自带版本，跨算法卷需区分）。
func (s *SecretdataFS) fileLevelKey(e *metaEntry) ([]byte, []byte, error) {
	if e == nil || e.meta == nil {
		return nil, nil, fmt.Errorf("secretdata: 无效条目，无法派生文件密钥")
	}
	sb, serr := base64.StdEncoding.DecodeString(e.meta.Salt)
	if serr != nil || len(sb) != shardseal.SaltLen {
		return nil, nil, fmt.Errorf("secretdata: 文件 meta salt 解码失败: %v", serr)
	}
	cacheKey := fmt.Sprintf("file|%s|%d", hex.EncodeToString(sb), e.meta.AlgoVersion)
	if key, ok := s.keyCache.get(cacheKey); ok {
		return key, sb, nil
	}
	key, kerr := shardseal.DeriveKey(s.secret, sb, e.meta.AlgoVersion)
	if kerr != nil {
		return nil, nil, fmt.Errorf("secretdata: 派生文件密钥失败: %w", kerr)
	}
	s.keyCache.put(cacheKey, key)
	return key, sb, nil
}

// readChunkRangeBytes 读取分块 ci 在 [offset, end) 内的明文（块级 blocklet 合并解密）。
// **2026-10-22 缺陷修复：blocklet 级明文 LRU 缓存**（见 blocklet_cache.go）——RangeSeeker
// 外部卷窗口 256KiB 远小于视频 GOP blocklet（可达 10MB），无缓存时每个窗口都重拉整段密文
// （120 次 Range GET / 10MB，且窗口超时中断导致下载内容错位）；缓存后同一 blocklet 只取
// 一次密文、只解一次，后续窗口直接切缓存明文。
//
// 底层 blob 缺失且纠错启用 → 恢复整块明文后直接裁切 [max(offset,ci.Offset), min(end,
// ci.Offset+ci.OrigSize))（re-encrypt 的 blob 其 blocklet 布局与 meta 索引不同，故经
// 明文裁切而非 blob 合并，保证随机读取正确）。
//
// 底层支持 RangeReader 时：先走「按 blocklet 段局部读取」快速路径（只下载含目标区间的
// 段密文 + 块头部 salt 一次，逐段独立解密——视频关键帧随机访问省去整块下载）。**Range
// 段读失败时按成因三分回落/上抛**（2026-10-21 缺陷修复；不再一律回落整块——网盘场景会把
// Range 放大成整文件下载，实测 242KB MP4 的 Range 请求 47s vs 本地 0.076s）：
//
//  1. 底层不支持 Range（ErrUnsupported）⇒ 回落整块（能力回退，非 Range 后端仍可用）；
//  2. ctx 已终止（取消/超时）⇒ 立即上抛，**不回落**（取消后回落结果无人消费，只放大下载量）；
//  3. 无 Erasure（无 parity 可恢复）⇒ 段读错误上抛（可见失败优于静默数十秒放大）；
//  4. Erasure + parity ⇒ 仍回落整块 → parity 恢复（随机读路径的纠错不被短路，既有语义）。
//
// 无 RangeReader → 直接整块 io.ReadAll 回退（零回归）。
func (s *SecretdataFS) readChunkRangeBytes(ctx context.Context, e *metaEntry, keyBytes, salt []byte, ci shardseal.ChunkInfo, rel string, offset, end int64) ([]byte, error) {
	if s.chunkMarkedMissing(rel, ci.Index) {
		return nil, fmt.Errorf("secretdata: 分块 %s 已知缺失（%s 内负缓存，重传/修复后自动恢复）: %w",
			ci.FileName, missingChunkTTL, os.ErrNotExist)
	}
	out, err := s.readChunkRangeBytesImpl(ctx, e, keyBytes, salt, ci, rel, offset, end)
	if err == nil {
		s.clearChunkMissing(rel, ci.Index)
	}
	return out, err
}

func (s *SecretdataFS) readChunkRangeBytesImpl(ctx context.Context, e *metaEntry, keyBytes, salt []byte, ci shardseal.ChunkInfo, rel string, offset, end int64) ([]byte, error) {
	// **设计定稿（2026-12-19 修订：范围感知）**：
	//   ① 已缓存整块明文 → 直接裁切（零网络）；
	//   ② 请求覆盖块 ≥ 一半且块 ≤ blockCache 预算（默认 64MiB）⇒ 整块取回并缓存明文，
	//      供顺序读/后续窗口直接切（保留大范围读的收益）；
	//   ③ 小范围请求（< 半块）⇒ **只走段级 Range 读**（readChunkRangeBySegments，取相交
	//      blocklet 段 + salt），绝不整块预取：GCM 最小认证单位是 blocklet，4KiB/64KiB 孤立
	//      Range 不应拉 5–15MB 整块并污染缓存池（2026-12-19 真机实测修正）。
	//   大块（> 预算）恒走段级 Range，保持既有窗口拉取行为。
	budget := int64(defaultBlockletCacheBytes)
	if s.blockCache != nil {
		budget = s.blockCache.Budget()
	}
	prefetchWhole := prefetchWholeForRequest(ctx, ci, offset, end, budget)
	readCtx := rangeReadContext(ctx, offset, end, prefetchWhole)
	if s.blockCache == nil {
		return s.readChunkRangeBytesUncached(readCtx, e, keyBytes, salt, ci, rel, offset, end)
	}
	if syncpkg.AssertRangeReader(s.inner) == nil {
		return s.readChunkRangeBytesUncached(ctx, e, keyBytes, salt, ci, rel, offset, end)
	}
	key := s.chunkPlainCacheKey(e, ci)
	if plain, ok := s.blockCache.Get(key); ok {
		return sliceChunkPlain(plain, ci, offset, end)
	}
	if prefetchWhole {
		plain, rerr := s.readChunkRangeBytesUncached(ctx, e, keyBytes, salt, ci, rel, ci.Offset, ci.Offset+ci.OrigSize)
		if rerr != nil {
			return nil, rerr
		}
		s.blockCache.Put(key, plain)
		return sliceChunkPlain(plain, ci, offset, end)
	}
	return s.readChunkRangeBytesUncached(readCtx, e, keyBytes, salt, ci, rel, offset, end)
}

// chunkPlainCacheKey 是**块级明文**缓存的 key（文件 + 块序号）。前缀 `dirSeg|metaName|`
// 与 invalidateBlockletCache 一致（写/删该文件时整体失效）。
func (s *SecretdataFS) chunkPlainCacheKey(e *metaEntry, ci shardseal.ChunkInfo) string {
	return fmt.Sprintf("%s|%s|%d", e.dirSeg, e.metaName, ci.Index)
}

// sliceChunkPlain 从**整块明文** plain（起点 = ci.Offset）切出 [offset,end)∩各目标 blocklet。
// 返回空切片 = 区间不落入任何段（与既有语义一致，非错误）。
func sliceChunkPlain(plain []byte, ci shardseal.ChunkInfo, offset, end int64) ([]byte, error) {
	var out []byte
	for _, bl := range ci.Blocklets {
		if !bl.Used || bl.Offset >= end || bl.Offset+bl.Size <= offset {
			continue
		}
		s := max(offset, bl.Offset) - ci.Offset
		e2 := end
		if blEnd := bl.Offset + bl.Size; e2 > blEnd {
			e2 = blEnd
		}
		e2 -= ci.Offset
		if s < 0 || e2 > int64(len(plain)) || s > e2 {
			return nil, fmt.Errorf("secretdata: 块明文裁切越界（off=%d ci=%d s=%d e=%d plain=%d）",
				bl.Offset, ci.Offset, s, e2, len(plain))
		}
		out = append(out, plain[s:e2]...)
	}
	return out, nil
}

// invalidateBlockletCache 失效条目 e 的**全部**块明文缓存（写/删后调用；前缀 =
// "<dirSeg>|<metaName>|"）。条目 nil / 无缓存时 no-op。
func (s *SecretdataFS) invalidateBlockletCache(e *metaEntry) {
	if e == nil {
		return
	}
	prefix := e.dirSeg + "|" + e.metaName + "|"
	if s.blockCache != nil {
		s.blockCache.InvalidatePrefix(prefix)
	}
	if s.stageDL != nil {
		s.stageDL.invalidate(e) // 池内该文件全部 blob 的窗口条目（精确按对象失效）
	}
}

// reportChunkMissingOnRead 在**读取时**后端明确报告「不存在」的情况下登记
// `blob_chunk_missing` 事项：把「反复 500 + 只能 grep 日志」变成可操作事项
// （真机数据：同一 baidu blob not found 在 10 分钟内出现 114 次）。
//
// 只对 `errors.Is(err, os.ErrNotExist)`（baidupcs 的 not-found 同时包装 os.ErrNotExist）
// 上报；瞬时网络/限流错误不上报（避免把抖动固化成人工事项）。
func (s *SecretdataFS) reportChunkMissingOnRead(rel, container string, chunk int, err error) {
	if s == nil || err == nil || !errors.Is(err, os.ErrNotExist) {
		return
	}
	s.markChunkMissing(rel, chunk)
	slog.Warn("secretdata: 读取发现分块缺失（后端不存在）", "rel", rel, "chunk", chunk, "container", container, "error", err)
	// detail 只留可操作事实（缺哪个分块 + 处置建议）：容器与后端原始错误在 WARN 日志里
	// （含完整远端路径，直接拼进事项会到 600+ 字符，淹没 `sclient issues` 输出）。
	// retryable 随部署能力：配置了自动修复时交给引擎自动重试（parity / meta 来源解析），
	// 否则保持 needs_human（零回归）。域内**不知道**具体修复源，只表达「能否尝试自动修复」。
	s.reportStorageIssue(issueKindBlobChunkMissing, rel, truncateIssueDetail(
		"读取时后端确认分块不存在（该文件不可读）；需从源重传或 `sclient volume repair-chunks`；chunk="+
			itoa(chunk)+"（容器与错误详情见服务端日志）"), s.opts.AutoRepairChunks)
}

// readChunkRangeBytesUncached 是 readChunkRangeBytes 的无缓存本体（原实现，零回归）。
func (s *SecretdataFS) readChunkRangeBytesUncached(ctx context.Context, e *metaEntry, keyBytes, salt []byte, ci shardseal.ChunkInfo, rel string, offset, end int64) ([]byte, error) {
	if rr := syncpkg.AssertRangeReader(s.inner); rr != nil {
		seg, ok, rerr := s.readChunkRangeBySegments(ctx, rr, chunkRangeOpts{e: e, keyBytes: keyBytes, salt: salt, ci: ci, rel: rel}, offset, end)
		if rerr == nil && ok {
			return seg, nil
		}
		// 段读失败：按成因三分（见函数头注释）。ErrUnsupported = 底层能力缺失 → 回落；
		// ctx 取消 → 上抛；无 parity → 上抛（静默放大整块是本次修复的根因）；
		// 有 parity → 回落整块走恢复（既有 Erasure 语义）。
		if errors.Is(rerr, syncpkg.ErrUnsupported) {
			// 能力缺失：回落整块（非 Range 后端随机读继续可用，零回归）。
		} else if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("secretdata: 范围读取被取消（不回落整块，避免把 Range 放大成整文件下载）: %w", ctxErr)
		} else if !s.opts.Erasure || e.meta.Parity == nil {
			s.reportChunkMissingOnRead(rel, e.dirSeg, ci.Index, rerr)
			return nil, fmt.Errorf("secretdata: 范围读取失败（无 parity 可恢复，不回落整块）: %w", rerr)
		}
		// 其余（Erasure + parity 存在）：继续走下方整块回落 → parity 恢复。
	}
	blob, berr := s.readChunkBlob(ctx, e, ci)
	if berr == nil {
		return s.decryptChunkRangeBlob(keyBytes, salt, ci, offset, end, blob)
	}
	if !s.opts.Erasure || e.meta.Parity == nil {
		s.reportChunkMissingOnRead(rel, e.dirSeg, ci.Index, berr)
		return nil, berr
	}
	plain, perr := s.recoverMissingPlaintext(ctx, e, ci)
	if perr != nil {
		return nil, perr
	}
	cl := max(offset, ci.Offset)
	cr := end
	if ofc := ci.Offset + ci.OrigSize; cr > ofc {
		cr = ofc
	}
	if cl >= cr {
		return nil, nil
	}
	return plain[cl-ci.Offset : cr-ci.Offset], nil
}

// chunkRangeOpts 是 Range 段读的块上下文（S107 收敛：8 参数 → 结构体，评审 Sonar 修复）。
type chunkRangeOpts struct {
	e        *metaEntry
	keyBytes []byte
	salt     []byte
	ci       shardseal.ChunkInfo
	// rel 是逻辑文件路径（窗口缓存按原始目录组织；由 OpenRangeRead 传入）。
	rel string
}

// readChunkRangeBySegments 用 RangeReader 按 blocklet 段局部读取：只拉含目标区间的段的
// 密文 [EncOffset, EncOffset+EncSize) + 块头部 salt 一次（防块被替换），逐段独立解密。
// 任一 Range 读取失败 → 返回 (nil, true, err)（fail-closed，不静默回退整块——底层明确
// 支持 Range 却失败应暴露）；底层不实现 RangeReader 时调用方已前置断言，此处恒 ok=true。
func (s *SecretdataFS) readChunkRangeBySegments(ctx context.Context, rr syncpkg.RangeReader, o chunkRangeOpts, offset, end int64) ([]byte, bool, error) {
	segPath := path.Join(s.dataSeg(o.e), o.ci.FileName)
	// **窗口缓存快路径（2026-10-23；2026-11-27 落盘改缓存池 Part 条目）**：stageDL 已把
	// 目标窗口（按 blocklet 聚合、≤4MiB）下到池里——直接从本地密文解密，零远端 Range 请求。
	// 未装配/未就绪/下载失败 → 回源走既有 blocklet 段读路径（fail-open 不阻塞）。
	if out, ok := s.stageChunkRead(ctx, o, offset, end); ok {
		return out, true, nil
	}
	// **salt + 目标段单次合并请求（2026-10-21）**：块 blob 布局为
	// `[R 128B][8B 密文流长][salt 32B][boot 段 40B][数据段…]`，boot 后各段间仅 0-63B
	// 随机间隙 ⇒ salt 末尾到首段起点仅 40-103B。故一次 Range 从 **salt 起点**覆盖到
	// 末段末，再从返回的连续字节中按已知偏移切出 salt 与各段。
	// 旧实现：salt 一次 + 每段一次 = 每块 1+N 次往返（网盘每往返 ~0.1-0.3s，是随机读慢的主因）。
	targets := selectRangeBlocklets(o.ci.Blocklets, offset, end)
	if len(targets) == 0 {
		return nil, true, nil
	}
	fr, ok, err := s.segmentSpanFetch(ctx, rr, segPath, o, offset, end, targets)
	if err != nil {
		return nil, true, err
	}
	if !ok {
		// 防御（调用方已 AssertRangeReader 保证 rr 非 nil，理论不可达）：返回显式哨兵，
		// 避免下游 `fmt.Errorf("…: %w", nil)` 生成畸形错误（评审 P3 修复，2026-10-21）。
		return nil, true, syncpkg.ErrUnsupported
	}
	// 窗口缓存命中 ⇒ fr.plain 是**已解密明文**，直接返回（**不得**再当密文切段解密）。
	if fr.hit {
		return fr.plain, true, nil
	}
	out, derr := decryptSegmentWindows(o, fr.span, fr.spanOff, offset, end, targets)
	if derr == nil {
		return out, true, nil
	}
	// 解密失败 ⇒ 让下游缓存失效并重试一次（2026-12-03）：缓存是加速层，其密文窗口损坏
	// 应表现为 miss（回源重取），而不是让读永久失败。判定权在卷层（它知道密文边界）。
	return s.withCacheInvalidateRetry(ctx, segPath, syncpkg.AssertCacheInvalidator(s.inner),
		func() ([]byte, error) {
			fr2, ok2, err2 := s.segmentSpanFetch(ctx, rr, segPath, o, offset, end, targets)
			if err2 != nil || !ok2 {
				return nil, errCacheRetryUnavailable
			}
			if fr2.hit {
				return fr2.plain, nil
			}
			return decryptSegmentWindows(o, fr2.span, fr2.spanOff, offset, end, targets)
		}, derr)
}

// errCacheRetryUnavailable 表示「重试不可用」（拉取失败），调用方沿用原错误。
var errCacheRetryUnavailable = errors.New("secretdata: 缓存失效后重试不可用")

// withCacheInvalidateRetry 是「解密/校验失败 ⇒ 失效缓存 ⇒ 重试一次」的唯一实现。
//
// 语义（逐条可测）：
//   - inv == nil（无缓存层）⇒ 直接返回原错误（不重试，避免无谓拉取）；
//   - inv 失效失败 ⇒ 返回原错误（不重试：重试必然再命中同一坏条目）；
//   - inv 失效成功 ⇒ 重试一次；成功即返回；失败返回重试的错误（真损坏）；
//   - 重试不可用（拉取失败）⇒ 返回原错误。
func (s *SecretdataFS) withCacheInvalidateRetry(ctx context.Context, rel string,
	inv syncpkg.CacheInvalidator, retry func() ([]byte, error), origErr error) ([]byte, bool, error) {
	if inv == nil {
		// 无缓存层 ⇒ 失败直接来自存储数据（确定性 MAC 失败）⇒ 同样必须登记。
		s.reportReadFailure(rel, origErr)
		return nil, true, origErr
	}
	if ierr := inv.InvalidateCachedObject(ctx, rel); ierr != nil {
		slog.Warn("secretdata: 解密失败后失效缓存未成功（不重试，避免再命中同一坏条目）",
			"rel", rel, "error", ierr)
		return nil, true, origErr
	}
	// 可观测性（2026-12-03）：这是「缓存损坏 → 自愈」的关键动作，必须能在日志里看到
	// 发生了（否则线上无法区分「没触发」与「触发了但重试仍失败」）。
	slog.Info("secretdata: 解密失败 ⇒ 已失效该对象缓存，回源重试一次", "rel", rel)
	out, rerr := retry()
	if rerr != nil {
		if errors.Is(rerr, errCacheRetryUnavailable) {
			return nil, true, origErr
		}
		// 失效缓存后仍解密失败 ⇒ **存储数据本身不可解密**（确定性）⇒ 登记事项。
		s.reportReadFailure(rel, rerr)
		return nil, true, rerr
	}
	return out, true, nil
}

// reportReadFailure 把「确定性读取解密失败」登记为事项（`blob_read_failed`，retryable=false）。
//
// 为什么必须登记（2026-12-04 真实数据）：WSL 部署实例 3 天日志里 `打开文件失败 … message
// authentication failed` 出现 **138 次**，其中「失效缓存后回源重试」仍失败 ⇒ 文件**永久不可读**，
// 而当时**只有一行 ERROR 日志**：用户在 `/api/issues` 看不到、也无收敛路径。本方法与
// `blob_pending_verify` 同一纪律（**绝不静默**），区别是：MAC 失败是**确定性**的，
// 自动重试必然复现同一结果 ⇒ 直接 `needs_human`（修复只能从源重传）。
func (s *SecretdataFS) reportReadFailure(rel string, err error) {
	detail := truncateIssueDetail("读取解密失败（缓存失效重试后仍失败）：" + errtext.StringOrUnknown(err) +
		" ⇒ 该文件当前不可读；确定性 MAC 失败无法靠重试修复，需从源重传（可用上传清单/本地副本定位）")
	s.reportStorageIssue(issueKindBlobReadFailed, rel, detail, false)
}

// segmentSpanFetch 校验块内 salt 并拉取目标 blocklet 覆盖的合并密文区间（含跨度对齐），
// 返回 (span, spanOff, ok, err)（readChunkRangeBySegments 抽离：salt 校验 + 跨度计算 +
// 4MiB 对齐 + 分段拉取，降 gocognit）。
//
// **2026-10-25 统一缓存口**：整流回源前**先查窗口缓存**（windowCacheRead）——命中即
// 免远端；未命中再走远端（窗口回填由 stageDL 的后台下载/同步补下负责）。
// 消除「窗口缓存命中但整流仍拉远端」的双轨浪费（实测纯热 160/268 chunk 仍整流）。
// spanFetchResult 是 segmentSpanFetch 的返回：**必须区分「已解密明文」与「密文区间」**。
//
// 历史缺陷（2026-11-26）：早先该函数用同一个 `[]byte` 返回两种语义——窗口缓存命中时返回
// **明文**，非命中时返回**密文 span**；调用方一律按密文切段解密 ⇒ 命中即双重解密，
// 报「blocklet 段 N 越出合并区间」。触发条件是时序（等待超时后窗口恰好就绪）⇒ CI 偶发。
// 用结构体 + `hit` 标记把两种语义分开，编译期就无法再混用。
type spanFetchResult struct {
	// hit 为 true 表示走了窗口缓存，`plain` 是**已解密**的请求区间内容。
	hit bool
	// plain 是 hit 时的解密结果（长度 = 请求区间长度）。
	plain []byte
	// span 是未命中时的**密文**区间（[spanOff, spanOff+len(span))）。
	span []byte
	// spanOff 是 span 在块 blob 中的密文起点。
	spanOff int64
}

func (s *SecretdataFS) segmentSpanFetch(ctx context.Context, rr syncpkg.RangeReader, segPath string, o chunkRangeOpts, offset, end int64, targets []shardseal.BlockletInfo) (spanFetchResult, bool, error) {
	// 先尝试窗口缓存（命中 ⇒ 已解密，调用方**不得**再解密）。
	// 命中但解密结果为空（窗口内容与 meta 不符 / 被篡改）⇒ 视为未命中，继续回源（fail-open）。
	if out, ok := s.windowCacheRead(o, offset, end); ok && out != nil {
		return spanFetchResult{hit: true, plain: out}, true, nil
	}
	saltBytes, saltErr := s.readBlockSalt(ctx, rr, segPath, o)
	if saltErr != nil {
		return spanFetchResult{}, false, saltErr
	}
	if verr := shardseal.VerifyBlockSalt(saltBytes, o.salt); verr != nil {
		return spanFetchResult{}, false, verr
	}
	spanOff := targets[0].EncOffset
	last := targets[len(targets)-1]
	spanEnd := last.EncOffset + last.EncSize
	if spanEnd <= spanOff {
		return spanFetchResult{}, false, fmt.Errorf("secretdata: blocklet 段区间非法（off=%d end=%d）", spanOff, spanEnd)
	}
	// 窗口命中由 stageDL 的池条目承担（读侧窗口对齐在 planCacheWindows 内完成）；
	// 未命中时这里只拉目标 blocklet 的合并密文区间，不再做 4MiB 区间对齐（对齐只为
	// 旧 span 磁盘缓存服务，已删除）。
	span, ok, err := s.readChunkRangeSpan(ctx, rr, segPath, spanOff, spanEnd)
	return spanFetchResult{span: span, spanOff: spanOff}, ok, err
}

// decryptSegmentWindows 从合并区间 span 内按 meta blocklet 索引切出各段密文并独立解密，
// 裁切到 [offset,end)∩blocklet 后拼接（readChunkRangeBySegments 的块内循环抽离，降 gocognit）。
func decryptSegmentWindows(o chunkRangeOpts, span []byte, spanOff, offset, end int64, targets []shardseal.BlockletInfo) ([]byte, error) {
	var out []byte
	for _, bl := range targets {
		rel := bl.EncOffset - spanOff
		if rel < 0 || rel+bl.EncSize > int64(len(span)) {
			return nil, fmt.Errorf("secretdata: blocklet 段 %d 越出合并区间（rel=%d enc=%d span=%d）",
				bl.Offset, rel, bl.EncSize, len(span))
		}
		seg := span[rel : rel+bl.EncSize]
		plain, derr := shardseal.DecryptBlockletSegmentStandalone(o.keyBytes, seg, bl, o.ci.Offset)
		if derr != nil {
			return nil, fmt.Errorf("secretdata: 解密 blocklet（offset=%d）失败: %w", bl.Offset, derr)
		}
		// 裁切到 [offset, end)∩blocklet。
		segStart := max(offset, bl.Offset)
		segEnd := end
		if blEnd := bl.Offset + bl.Size; segEnd > blEnd {
			segEnd = blEnd
		}
		out = append(out, plain[segStart-bl.Offset:segEnd-bl.Offset]...)
	}
	return out, nil
}

// stageChunkRead 是**本地 staging 窗口读快路径**（2026-10-25 v2：blocklet 聚合窗口 + 独立缓存）。
// 窗口未就绪 ⇒ 触发下载 + 有界等待；超时回源走既有 blocklet 段读路径。
func (s *SecretdataFS) stageChunkRead(ctx context.Context, o chunkRangeOpts, offset, end int64) ([]byte, bool) {
	if s.stageDL == nil {
		return nil, false
	}
	blobs, ok := s.stageDL.readWindows(ctx, o, offset, end)
	if !ok {
		return nil, false // 超时回源（读永不无限阻塞）
	}
	if len(blobs) == 0 {
		return nil, true
	}
	plain := decryptWinBlobs(blobs, o, offset, end)
	// **解密失败必须回源（fail-closed）**：`decryptWinBlobs` 在「密文被篡改/与 meta 不符」时
	// 返回 nil，其注释明确要求「调用方回源重新验证」。旧实现无条件 `return ..., true`
	// ⇒ 调用方拿到 `(nil, true, nil)` 把**空数据当成功**（与 fail-closed 承诺相反，
	// 2026-12-03 真机追查确认）。
	if !stageResultIsHit(plain) {
		return nil, false // 未命中 ⇒ 走远端回源
	}
	return plain, true
}

// stageResultIsHit 判定「staging 窗口读是否命中」：**解密失败（nil）不得算命中**。
//
// 为什么单独抽一个函数：这就是本次缺陷的判定点（旧实现无条件 true），抽出来才能被
// 单测直接锁定，避免再次退化为「空数据当成功」。
func stageResultIsHit(plain []byte) bool {
	return len(plain) > 0
}

// decryptWinBlobs 逐窗内按 blocklet 段独立解密（GCM 段自描述；只解相交段）。
// 任一窗内容与 meta 不符 / 解密失败 ⇒ 返回 nil（调用方回源重新验证，fail-closed）。
func decryptWinBlobs(blobs []winBlob, o chunkRangeOpts, offset, end int64) []byte {
	var out []byte
	for _, wb := range blobs {
		for _, bIdx := range wb.Blets {
			bl := o.ci.Blocklets[bIdx]
			rel := bl.EncOffset - wb.Win.EncStart
			if rel < 0 || rel+bl.EncSize > int64(len(wb.Data)) {
				return nil // 窗口内容与 meta 不符 ⇒ 回源
			}
			seg := wb.Data[rel : rel+bl.EncSize]
			plain, derr := shardseal.DecryptBlockletSegmentStandalone(o.keyBytes, seg, bl, o.ci.Offset)
			if derr != nil {
				return nil // 解密失败（staging 被篡改）→ 回源
			}
			segStart := max(offset, bl.Offset)
			segEnd := end
			if blEnd := bl.Offset + bl.Size; segEnd > blEnd {
				segEnd = blEnd
			}
			out = append(out, plain[segStart-bl.Offset:segEnd-bl.Offset]...)
		}
	}
	return out
}

// windowCacheRead 是整流路径的**窗口缓存统一读口**（2026-10-25 双轨消除）：
// 命中窗口缓存 ⇒ 直接解密返回并**不再走远端**（窗口密文起于 blocklet EncOffset，
// 不含块头 salt；salt 用文件级盐（meta.Salt）本地构造，见 decryptWinBlobs）。
// 未命中 ⇒ false（调用方继续远端整流）。**只查已就绪缓存，不触发下载/不等待**——
// 整流路径自有等待/回源纪律（windowCacheRead 用于「热路径命中」，避免重复拉远端）。
func (s *SecretdataFS) windowCacheRead(o chunkRangeOpts, offset, end int64) ([]byte, bool) {
	if s.stageDL == nil {
		return nil, false
	}
	// 只命中「全部窗口已就绪」的缓存；未就绪 ⇒ false（不触发下载，整流继续）。
	blobs, ok := s.stageDL.readWindowsReadyOnly(o, offset, end)
	if !ok || len(blobs) == 0 {
		return nil, false
	}
	return decryptWinBlobs(blobs, o, offset, end), true
}

// readBlockSalt 读取块 blob 头部 salt(32B)：优先内存/磁盘缓存，未命中按 32B 精确区间
// 拉取并回填（一次极小请求，替代「把 salt 并入数据 span」的旧做法——后者使读块深处
// 必拉 [salt→目标段] 整段前缀，是大块随机读超时的根因）。
//
// **2026-10-23 实测补丁**：块内 salt 与文件级 meta.Salt 同源（写路径每块复写同一盐），
// 读路径可直接用文件级盐（fileSalt）本地构造，无需按块发 28B Range GET（顺序读时每
// blocklet 一次 ⇒ 一次 4MiB 下载发出 118 次 salt 请求）。保留旧路径仅在 fileSalt 缺失
// （不应发生；fail-closed）时兜底。
func (s *SecretdataFS) readBlockSalt(ctx context.Context, rr syncpkg.RangeReader, segPath string, o chunkRangeOpts) ([]byte, error) {
	saltOff := shardseal.BlockSaltOffset()
	key := s.saltCacheKey(o.e, o.ci)
	if s.blockCache != nil {
		if v, ok := s.blockCache.Get(key); ok {
			return v, nil
		}
	}
	raw, ok, err := syncpkg.RangeReadAll(rr, ctx, segPath, saltOff, shardseal.SaltLen)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, syncpkg.ErrUnsupported
	}
	if len(raw) != shardseal.SaltLen {
		return nil, fmt.Errorf("secretdata: salt 读取长度 %d 应为 %d", len(raw), shardseal.SaltLen)
	}
	s.putSaltInMemory(key, raw)
	return raw, nil
}

// putSaltInMemory 把 salt 回填内存缓存（nil 安全）。
func (s *SecretdataFS) putSaltInMemory(key string, salt []byte) {
	if s.blockCache != nil {
		s.blockCache.Put(key, salt)
	}
}

// saltCacheKey 是块 blob 头部 salt 的缓存 key（文件 + 块序号）。
func (s *SecretdataFS) saltCacheKey(e *metaEntry, ci shardseal.ChunkInfo) string {
	return fmt.Sprintf("%s|%s|%d|salt", e.dirSeg, e.metaName, ci.Index)
}

// maxRangeSpan 是单次底层 Range 读取的窗口上限（2026-10-22 实测：百度 CDN 单次
// Range GET > 4MiB 返回 403 sign error；4MiB 与 256KiB 均正常）。
const maxRangeSpan = 4 << 20

// readChunkRangeSpan 拉取 [spanOff, spanEnd) 的密文（含 salt + 目标 blocklet 段），
// 超 maxRangeSpan 时按窗口分段（每段 ≤ maxRangeSpan）再拼接。每段从各自起点拉取
// （段间可能有 blocklet 间隙，但都在窗口内）；salt 校验由调用方对拼接后的区间做。
//
// 磁盘缓存在 v3 已收敛到缓存池（stageDL 的窗口 Part 条目）：本函数只服务「窗口未就绪/
// 等待超时」的回源整流，恒直连底层 Range。
func (s *SecretdataFS) readChunkRangeSpan(ctx context.Context, rr syncpkg.RangeReader, segPath string, spanOff, spanEnd int64) ([]byte, bool, error) {
	raw, err := s.rangeReadSpanRaw(ctx, rr, segPath, spanOff, spanEnd)
	if err != nil {
		return nil, true, err
	}
	return raw, true, nil
}

// rangeReadSpanRaw 按 maxRangeSpan 窗口分段拉取 [spanOff, spanEnd)（每段 ≤4MiB；百度 CDN
// 单次 Range > 4MiB 返回 403 sign error，2026-10-22 实测），逐段拼接返回。
func (s *SecretdataFS) rangeReadSpanRaw(ctx context.Context, rr syncpkg.RangeReader, segPath string, spanOff, spanEnd int64) ([]byte, error) {
	var out []byte
	for cur := spanOff; cur < spanEnd; {
		win := min(spanEnd-cur, maxRangeSpan)
		seg, ok, err := syncpkg.RangeReadAll(rr, ctx, segPath, cur, win)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, syncpkg.ErrUnsupported
		}
		out = append(out, seg...)
		cur += win
	}
	return out, nil
}

// selectRangeBlocklets 返回与 [offset,end) 相交的**已使用** blocklet 段（保持 meta 顺序，
// 即块内密文顺序）——供合并请求算 [salt 起点, 末段.EncOffset+EncSize) 覆盖区间。
func selectRangeBlocklets(blocklets []shardseal.BlockletInfo, offset, end int64) []shardseal.BlockletInfo {
	out := make([]shardseal.BlockletInfo, 0, len(blocklets))
	for _, bl := range blocklets {
		if !bl.Used || bl.Offset >= end || bl.Offset+bl.Size <= offset {
			continue
		}
		out = append(out, bl)
	}
	return out
}

// decryptChunkRangeBlob 按 meta blocklet 索引合并解密分块 blob 在 [offset,end)∩块 的明文
// （原 rangeReadBytes 的 blocklet 合并逻辑，抽方法控制认知复杂度）。
func (s *SecretdataFS) decryptChunkRangeBlob(keyBytes, salt []byte, ci shardseal.ChunkInfo, offset, end int64, blob []byte) ([]byte, error) {
	var out []byte
	for _, bl := range ci.Blocklets {
		if !bl.Used || bl.Offset >= end || bl.Offset+bl.Size <= offset {
			continue
		}
		seg, derr := decryptRangeBlocklet(keyBytes, salt, blob, ci.Offset, bl, offset, end)
		if derr != nil {
			return nil, derr
		}
		out = append(out, seg...)
	}
	return out, nil
}
