// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context" //nolint:gosec // 密文块 md5（baidupcs ETag 复核/秒传基准），非安全用途
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// ---- 内部实现 ----

// writeCtx 是一次写路径的共享执行上下文（S107 收敛）：常规（writeFileEncrypted）与去重
// （writeFileDedup*/commitDedupEntry）写路径共用的入参组，避免逐参数传递（与 fileOp /
// backupWorker 的 Go S107 收敛范式一致）。字段语义见 writeFile：sv 为 CAS 起始卷版本、
// newVer 为写内锁内一次性分配的乐观锁版本（== sv+1）并在写路径全程固定；expected 为
// 调用方期望卷版本（<0 不校验）。data 为明文（内存变体）；流式路径 data 为 nil、改用
// reader 流式加密（size 为文件大小，commit 的 usage/审计用 size）。
type writeCtx struct {
	rel       string        // 逻辑相对路径（索引键）
	data      []byte        // 明文（Imp 内存明文变体；流式路径 nil）
	size      int64         // 文件大小（流式路径使用；内存变体 = len(data)）
	reader    io.Reader     // 流式明文源（内存变体 nil；可 seek 时走 EncryptShardsReader）
	container string        // 文件 meta 所在容器名
	created   []dirCreation // 本次新建容器（失败回滚删新留旧）
	mtime     int64         // 逻辑 mtime（原始值；底层 blob 写入经 blobMTime 打散）
	sv        int64         // 起始卷版本（CAS 起始校验）
	newVer    int64         // 本次写路径分配的乐观锁版本 == sv+1
	expected  int64         // 乐观锁期望版本（<0 不校验）
	ifAbsent  bool          // WriteIfAbsent 语义：仅目标不存在才提交（commit 持锁时判定）
	// upToken 是本次写入的在途上传令牌（可观测性；nil = 未登记）。块级 sink 用它累加进度。
	upToken *uploadRecord
	// sourcePath 是**本地可重读源路径**（本地文件 / 调用方已暂存路径；"" = 不可重读，如管道 /
	// 内存 reader）。块级交错丢弃本地产物后仍需能从源重算 ⇒ 回退链（docs/roadmap.md ①-附 §2）
	// 以它判定能否降级为内存交付。
	sourcePath string
}

// writeFile：全程登记在途写（GC 以 writesInFlight 判定无在途写才清理）→ 乐观锁 CAS
// （起始 expected 校验 + 提交前再校验，原子推进版本）→ 去重或常规分块加密 → 上传
// → 全部成功后才原子切换索引（覆盖写中途失败删新留旧，F-2）。mtime 打散仅在底层
// blob 写入应用，逻辑层 entry.mtime 恒为原始 mtime。
func (s *SecretdataFS) writeFile(ctx context.Context, rel string, r io.Reader, size, mtime, expected int64) error {
	return s.writeFileOpt(ctx, rel, r, size, mtime, expected, false)
}

// writeFileIfAbsent 仅目标不存在才提交（WriteIfAbsent 语义）的写路径。
func (s *SecretdataFS) writeFileIfAbsent(ctx context.Context, rel string, r io.Reader, size, mtime int64) error {
	return s.writeFileOpt(ctx, rel, r, size, mtime, -1, true)
}

// writeFileOpt 是 writeFile 的实现体；ifAbsent=true 时在 commit 持锁时刻判定目标不存在
// 才提交（原子，无 TOCTOU），目标已存在则回滚本次上传并返回 errEntryExists。
func (s *SecretdataFS) writeFileOpt(ctx context.Context, rel string, r io.Reader, size, mtime, expected int64, ifAbsent bool) error {
	err := s.writeFileOptImpl(ctx, rel, r, size, mtime, expected, ifAbsent)
	if err == nil {
		s.clearMissingFile(rel)
	}
	return err
}

func (s *SecretdataFS) writeFileOptImpl(ctx context.Context, rel string, r io.Reader, size, mtime, expected int64, ifAbsent bool) error {
	// 单文件上限拦截（读取全文前，按调用方 size 判定；0=不限制）。Imp-2 写路径为
	// 内存明文变体（峰值 1× 文件），大文件用上限兜底，避免把任意大小文件整读进内存。
	if s.opts.MaxFileBytes > 0 && size > int64(s.opts.MaxFileBytes) {
		return fmt.Errorf("%w: 大小 %d，上限 %d", ErrMaxFileBytes, size, int64(s.opts.MaxFileBytes))
	}
	// 零字节文件：仅 meta 落盘（无数据分块）；不进入加密分块规划器。
	if size == 0 {
		warnStreamSizeMismatch(rel, r, 0)
		return s.writeEmptyFileEntry(ctx, rel, mtime, expected, ifAbsent)
	}
	// 流式优先：可 seek（io.Seeker/io.ReaderAt）且非 dedup/erasure（这两者需全文内存）→
	// 流式加密（逐块 ReadAt + 流式哈希，内存峰值 O(单块上限)）；否则读全文走现状内存变体。
	if canStream(r) && !s.opts.Dedup && !s.opts.Erasure {
		// U1 fail-closed（2026-10-19）：流式路径按调用方声明的 size 规划分块（Plan 要求 size>0），
		// size<0（chunked/未知长度）会被规划器以「空文件不可分块（size=-1）」拒绝 ⇒ 文案误导。
		// 此处提前拒绝并给出准确指引（未知长度源请走内存路径：非 seek 源或先确定长度）。
		if size < 0 {
			return fmt.Errorf("%w（size=%d；可 seek 源未知长度 ⇒ 无法规划分块）："+
				"请提供确定长度，或让源不可 seek 以走内存路径", ErrUnknownSourceSize, size)
		}
		warnStreamSizeMismatch(rel, r, size)
		return s.writeFileStreamEntryWithRetry(ctx, rel, r, size, mtime, expected, ifAbsent)
	}
	// 上限兜底（P2 修复，2026-10-19）：上面的预检按**声明 size** 判定，`size<0`（chunked / 未知
	// 长度）时它**无法生效** ⇒ 内存路径的 ReadAll 会随流无界增长（大文件整读 ⇒ OOM）。
	// 配置了 MaxFileBytes（>0）时按**上限 +1** 读，超限即 fail-closed（与流式路径对未知长度
	// 的拒绝同一口径）；未配置（0=不限）时保持既有「读全」语义
	// （TestWriteFile_NonSeekableReadsAll 显式锁定，不得回归）。
	data, err := readAllBounded(r, size, int64(s.opts.MaxFileBytes))
	if err != nil {
		return err
	}
	// **size 不匹配告警**（2026-10-18 用户裁定；零行为变更）：内存路径按设计「读全」（非 seek 源
	// 回退 ReadAll，忽略调用方声明 size，见 TestWriteFile_NonSeekableReadsAll 锁定），而流式路径
	// 按声明 size 读。两条路径各自对**自己的调用方类别**安全（HTTP 上传 = 客户端声明 size + 非 seek
	// ⇒ 走本路径；服务端侧来源 = 可 seek + size 精确 ⇒ 走流式），但调用方**谎报/算错** size 时
	// 两条路径结果不同 ⇒ 记录显著日志 + 指标，便于定位（尤其配额预留是按声明 size 做的）。
	if size >= 0 && int64(len(data)) != size {
		slog.Warn("secretdata: 明文实际长度与调用方声明 size 不一致（内存写路径按实际长度落盘；"+
			"配额预留按声明 size 记账，随后按实测足迹结算）",
			"rel", rel, "declared_size", size, "actual_size", len(data))
	}
	// 登记在途写入 + 起始 CAS（expected ≥ 0 须匹配卷当前版本）+ **一次性分配本条目的
	// 乐观锁版本 newVer = sv+1**（Imp-1 修复：写前在锁内就定版本，注意它在写路径全程
	// 固定，落盘 meta.BaseVersion 与内存 e.baseVersion/卷版本三者恒等——跨进程 CAS 与
	// 重启后 loadIndex 恢复的卷版本以此为准；不再由 commitEntry 锁内重算 +1，避免
	// 「落盘 meta 恒 0」导致的跨重启 CAS 空心化）。
	sv, newVer, unlock, cerr := s.beginWrite(expected)
	if cerr != nil {
		return cerr
	}
	defer unlock()

	parent := parentDirOf(rel)
	container, created, err := s.ensureContainer(ctx, parent, mtime)
	if err != nil {
		return err
	}
	// 在途上传登记（仅内存态可观测性）：让审查能力在上传窗口内给出准确状态，
	// 而不是 404 / 「疑似孤儿」。
	upToken := s.beginUpload(rel, container, size)
	defer s.endUpload(upToken)
	// 注（2026-10-18 审核）：两条写路径对「调用方声明 size」的口径**有意不同**——流式路径按 size
	// 读（多余内容丢弃），内存路径**读全**（`TestWriteFile_NonSeekableReadsAll` 显式锁定：非 seek
	// 源回退 io.ReadAll ⇒ 忽略声明 size）。曾尝试统一为「按 size 截断」⇒ 该用例红 ⇒ 按「不回归既有
	// 锁定场景」回滚，改列为**已知残余**（见 docs/secret-volume.md §9.1）。
	wc := writeCtx{
		rel: rel, data: data,
		// size 必须显式填：commitEntry/覆盖写清理用 wc.size 记账（s.usage += wc.size、覆盖写
		// 再 -= prev.size）。此前内存路径漏填 ⇒ 每次内存写都 +0（Usage() 少计、覆盖写还会把
		// 已计入的部分减掉）✗（P2 修复，2026-10-18；流式路径一直有填）。
		size:      int64(len(data)),
		container: container, created: created,
		mtime: mtime, sv: sv, newVer: newVer, expected: expected, ifAbsent: ifAbsent,
		upToken: upToken,
	}
	if s.opts.Dedup && len(data) > 0 {
		return s.writeFileDedup(ctx, wc)
	}
	return s.writeFileEncrypted(ctx, wc)
}

// readAllBounded 读取整份明文：声明长度已知（size>=0）或未配置上限（maxBytes<=0）时等价于
// io.ReadAll；**未知长度（size<0）且配置了上限**时按上限 +1 读，超限返回 ErrMaxFileBytes
// （与写路径按声明 size 的预检同一哨兵）——防 chunked/未知长度上传绕过 MaxFileBytes 后
// 把任意大小内容整读进内存（P2 修复，2026-10-19）。
func readAllBounded(r io.Reader, size, maxBytes int64) ([]byte, error) {
	if size >= 0 || maxBytes <= 0 {
		data, err := io.ReadAll(r)
		if err != nil {
			return nil, fmt.Errorf("secretdata: 读明文失败: %w", err)
		}
		return data, nil
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("secretdata: 读明文失败: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: 未知长度源超过上限 %d（size 未声明 ⇒ 预检不可用）", ErrMaxFileBytes, maxBytes)
	}
	return data, nil
}

// warnStreamSizeMismatch 在流式写路径前对「声明 size 与源文件实际大小不符」告警（**行为不变**，
// 仅可观测性）：流式路径按声明 size 读（多余内容丢弃）、内存路径按实际长度落盘，两条路径口径
// **有意不同**（见 writeFileOpt 注），但调用方谎报/算错 size 时此前流式路径**静默截断**且无日志
// （P2 修复，2026-10-19）。抽成函数亦降低 writeFileOpt 的认知复杂度（gocognit 门禁）。
func warnStreamSizeMismatch(rel string, r io.Reader, size int64) {
	n, ok := sourceFileSize(r)
	if !ok || n == size {
		return
	}
	slog.Warn("secretdata: 流式写路径声明 size 与源文件实际大小不一致（流式按声明 size 读、"+
		"多余内容丢弃；内存路径按实际长度落盘）",
		"rel", rel, "declared_size", size, "source_size", n)
}

// sourceFileSize 返回源的**实际字节数**（仅本地常规文件，与 replayableSourcePath 同一判据）：
// 供流式写路径对「声明 size 与实际不符」告警（内存路径按实际长度落盘，两条路径口径有意不同）。
func sourceFileSize(r io.Reader) (int64, bool) {
	f, ok := r.(*os.File)
	if !ok {
		return 0, false
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return 0, false
	}
	return st.Size(), true
}

// canStream 判定 r 是否可流式加密（io.Seeker / io.ReaderAt 之一）。
func canStream(r io.Reader) bool {
	if _, ok := r.(io.Seeker); ok {
		return true
	}
	_, ok := r.(io.ReaderAt)
	return ok
}

// writeFileStreamEntry 流式入口：登记在途 + CAS + 建容器 + 调 writeFileStream。
func (s *SecretdataFS) writeFileStreamEntry(ctx context.Context, rel string, r io.Reader, size, mtime, expected int64, ifAbsent bool) error {
	sv, newVer, unlock, cerr := s.beginWrite(expected)
	if cerr != nil {
		return cerr
	}
	defer unlock()
	parent := parentDirOf(rel)
	container, created, err := s.ensureContainer(ctx, parent, mtime)
	if err != nil {
		return err
	}
	// 在途上传登记（仅内存态可观测性）：让审查能力在上传窗口内给出准确状态，
	// 而不是 404 / 「疑似孤儿」。
	upToken := s.beginUpload(rel, container, size)
	defer s.endUpload(upToken)
	wc := writeCtx{
		rel: rel, size: size, reader: r, container: container, created: created,
		mtime: mtime, sv: sv, newVer: newVer, expected: expected, ifAbsent: ifAbsent,
		upToken:    upToken,
		sourcePath: replayableSourcePath(r),
	}
	return s.writeFileStream(ctx, wc)
}

// beginWrite 登记在途写入 + 起始 CAS（expected ≥ 0 须匹配卷当前版本）+ 一次性分配
// 乐观锁版本 newVer = sv+1（Imp-1 修复：写前锁内定版本；落盘 meta.BaseVersion 与
// 内存 e.baseVersion/卷版本恒等）。返回 (sv, newVer, unlock, err)。
func (s *SecretdataFS) beginWrite(expected int64) (int64, int64, func(), error) {
	s.mu.Lock()
	sv := s.volVersion
	if expected >= 0 && expected != sv {
		s.mu.Unlock()
		return 0, 0, nil, fmt.Errorf("secretdata: 版本冲突：卷当前 %d，调用方期望 %d: %w", sv, expected, ErrVersionConflict)
	}
	newVer := sv + 1
	s.writesInFlight++
	s.mu.Unlock()
	return sv, newVer, func() { s.endWrite() }, nil
}

// beginInflightWrite 登记「在途写」但不做版本 CAS —— 供**锁外做多步 I/O 的非写路径**使用
// （如 CopyFile：它要上传分块/meta 但不推进卷版本、也不分配 newVer）。
//
// 为什么要单独登记（2026-12-04 反向审计）：`pruneEmptyDirsLocked` 只保证「删除那一刻目录为空」，
// 判据是 `s.index`/`s.dirs`。锁外上传期间的容器在索引里**还没有条目** ⇒ 会被并发删除当成空目录
// 回收，随后提交出「条目存在但 blob 不在」的幽灵条目。`writesInFlight > 0` 时删除/GC 一律不回收。
func (s *SecretdataFS) beginInflightWrite() {
	s.mu.Lock()
	s.writesInFlight++
	s.mu.Unlock()
}

// writeFileStream 流式写路径（可 seek 源）：逐块加密 + 流式哈希 + **块级交错上传**，内存峰值
// O(单块上限)、本地临时峰值 O(1 块)。与 writeFileEncrypted 同构（临时目录 → 加密 → 上传 →
// commit），差别在：
//   - `wc.reader` 可 seek ⇒ 走 EncryptShardsReaderToChunks（逐块产出即上传，不再先把整份分块落 temp）；
//   - meta 需要**全部分块**的信息（哈希/偏移/parity）⇒ 必须留到最后，以内存态写出（不落盘）。
//
// video-keyframe 模式由 EncryptShardsReaderToChunks 内部按 seek 判定（非 keyframe 才流式；
// keyframe 亦走流式——parseOnce 经 io.ReaderAt 扫描关键帧表，与逐块加密兼容，上层**无**
// ReadAll 回退分支，见 shardseal_stream_test.go:TestEncryptShardsReader_VideoKeyframeParity）。
func (s *SecretdataFS) writeFileStream(ctx context.Context, wc writeCtx) (retErr error) {
	syncpkg.ReportUploadProgress(ctx, syncpkg.StageEncrypt, 0, wc.size)
	// 审计：encrypt 阶段 span（与 writeFileEncrypted 对称；仅 ctx 携带 audit logger 时
	// 生效，nil-safe no-op）。明文 = wc.size，密文 = 分块物理字节（physBytesOf 同 commitEntry
	// 口径）。流式路径此前缺此埋点——转存到加密卷（WriteIfAbsent 走流式）审计无 encrypt 行。
	encSpan := audit.BeginSpan(ctx, "encrypt")
	var cipherBytes int64
	defer func() {
		if retErr != nil {
			encSpan.Fail(retErr)
			return
		}
		// applyKV 把 "bytes"→Bytes，"encrypted"/"cipher_bytes"/"algorithm" 进 Meta。
		encSpan.End("bytes", wc.size, "encrypted", true, "cipher_bytes", cipherBytes,
			"algorithm", s.auditAlgoName())
	}()
	policy, perr := s.blockletPolicyFor(wc.rel, wc.size)
	if perr != nil {
		s.rollbackWrite(ctx, nil, wc.created)
		return fmt.Errorf("secretdata: blocklet 模式选型失败: %w", perr)
	}
	// 本地 staging 配额：**只按单个分块上界**预留（交错上传 ⇒ 不再随文件大小线性增长），
	// 本地临时物不可用时按回退链评估降级（见 beginInterleavedUpload）。
	iu, ierr := s.beginInterleavedUpload(ctx, wc, policy)
	if ierr != nil {
		s.rollbackWrite(ctx, nil, wc.created)
		return ierr
	}
	defer iu.close()
	// 流式加密 + **逐块交付**（sink）：每块产出即上传并丢弃本地副本，只保留块名/哈希等最小
	// 状态给 meta（EncryptionResult.Meta）⇒ 本地峰值 O(1 块)。整文件 SHA-256、parity（本路径
	// 不可达，见下）、dedup、审计 span、staging 配额预留/释放均由本路径保持。
	out, cerr := shardseal.EncryptShardsReaderToChunks(wc.reader, wc.size, sanitizeName(wc.rel), s.secret,
		policy, s.algoVer, s.interleavedChunkSink(ctx, iu, wc))
	if cerr != nil {
		// **必须先收口再回滚**（2026-11-04）：并发 worker 可能正在上传——不等它们结束就回滚，
		// 之后完成的 worker 仍会写入远端 ⇒ 孤儿 blob（测试 TestDifferential_RapidUploadMiss_
		// FailClosed 实测残留 2 个）。finish 幂等，囊括全部已/将上传的块。
		uerr := iu.finish()
		s.rollbackWrite(ctx, iu.snapshotUploaded(), wc.created)
		// sink 的 fast-fail：块上传先于加密完成而失败时，submit 会把「其它块已失败」/「队列
		// 已中止」作为 cerr 返回（submit 返回 firstErr）——根因是**分块上传失败**，必须与
		// `iu.finish()` 路径同一归类；否则同一根因会因并发时序不同而报「流式分块加密失败」
		// （CI flake：同一用例两种文案）。uerr 与 cerr 不同则一并携带，不丢加密侧错误。
		if uerr != nil {
			if !errors.Is(cerr, uerr) {
				return fmt.Errorf("secretdata: 分块上传失败: %w", errors.Join(uerr, cerr))
			}
			return fmt.Errorf("secretdata: 分块上传失败: %w", cerr)
		}
		return fmt.Errorf("secretdata: 流式分块加密失败: %w", cerr)
	}
	// 块级并发：加密输出完毕不代表块已全部上传 ⇒ 收口并等待 worker（首个错误即失败）。
	if uerr := iu.finish(); uerr != nil {
		s.rollbackWrite(ctx, iu.snapshotUploaded(), wc.created)
		return fmt.Errorf("secretdata: 分块上传失败: %w", uerr)
	}
	// **分块暂存物先回收**（2026-11-17）：交错不变式要求「meta 上传时本地已无分块副本」
	// （本地峰值 O(1)）；分块本地物只服务内层上传读，**不参与**校验修复（交错路径
	// `markVerify` 一律不带 local 路径，见 verifyBatchAndRepair 说明）⇒ 此处提前回收安全。
	// `cleanupLocals` 幂等，随后 verifyBatchAndRepair 内的调用为 no-op。
	iu.cleanupLocals()
	// **批量延迟校验**（ctx 标记，2026-11-04 用户设计）：全部块写完后统一 Stat+md5 校验
	// （此时远端索引已建立）；不一致／不可见 ⇒ 用保留的本地副本**自动重传**（多轮），
	// 重传耗尽才失败（可重跑恢复）。
	// **次序（2026-11-17 性能修复）**：meta 的「元数据补全 → 加密 → 上传 → 登记待校验」必须
	// 排在**批量校验之前**，meta 才能与分块**共用同一次有界批量校验**（见 verifyBatchAndRepair）。
	// 此前 meta 在批量校验**之后**单独走 `uploadBlob`（内存直传）⇒ 缺「暂存路径」⇒ 延迟上传
	// 双断言不成立 ⇒ 落回 baidupcs `Put` 的即时复核 ⇒ `waitPutVisible` 90s × 3 次 = 270s ✗
	// （实测 1 MB 写入百度卷总 300.5s，其中 ~278s 全在此；数据块仅 22s ✓）。
	out.Meta.Original.MTime = mtimeString(wc.mtime)
	s.applyOriginalCTime(strings.TrimPrefix(wc.rel, "/"), out.Meta)
	out.Meta.BaseVersion = wc.newVer
	applyUploadMetaExtra(ctx, out.Meta)
	if s.opts.Erasure {
		// **流式路径不支持 Erasure**（P2 修复，2026-10-18）：parity 需要**明文分块**做 XOR，而流式
		// 路径的明文已随加密流丢弃（不驻留内存）⇒ 旧代码传 nil 会让 chunkPlainTexts 对任意非空
		// 分块报「区间越出明文 0」（错误信息误导）。当前 `writeFileOpt` 以 `!s.opts.Erasure` 为分流
		// 条件 ⇒ 本分支**不可达**；此处显式 fail-closed 是为了「将来放宽分流条件」时给出**准确**
		// 错误，而不是静默写出坏 parity。
		s.rollbackWrite(ctx, iu.snapshotUploaded(), wc.created)
		return fmt.Errorf("secretdata: 流式写路径不支持 Erasure（parity 需明文分块）；" +
			"装配层须保证 Erasure 卷走内存写路径")
	}
	metaName, metaBlob, merr := s.encryptMetaBlob(out.Meta)
	if merr != nil {
		s.rollbackWrite(ctx, iu.snapshotUploaded(), wc.created)
		return merr
	}
	// meta 为**内存态**（无本地路径，设计如此）：经**暂存文件 + DeferVerify**上传（延迟条件
	// 需 `DeferVerify` **与** ctx 暂存路径**双断言**；内存直传没有暂存路径 ⇒ 延迟不生效 ⇒
	// 落回即时复核 ⇒ 270s ✗）。
	mt := s.blobMTime(wc.mtime)
	metaPath := path.Join(wc.container, metaName)
	// **先登记后上传**（P2 修复，2026-10-19）：内层可能「写成功但复核失败」返回错误
	// （如 baidupcs 上传后 ETag 复核不匹配 ⇒ ErrTransient）⇒ 远端 blob 已存在；若成功后
	// 才登记，回滚集合漏掉它 ⇒ 远端孤儿。块名含随机 salt/nonce ⇒ 提前登记即使上传未真正
	// 发生，回滚删除也只是 no-op（不会误删他人内容）。
	iu.markUploaded(metaPath)
	// **纳入批量校验**：延迟上传**不放弃校验**——本项由随后的 `verifyBatchAndRepair` 统一确认
	// （语义与分块完全一致：不可见 ⇒ 待复核成功；真不一致 ⇒ 失败并整文件覆盖写重传）。
	iu.markVerify(syncpkg.VerifyItem{
		Key: metaPath, MD5: md5HexOf(metaBlob), Size: int64(len(metaBlob)),
	}, "")
	if werr := s.uploadBlobStagedDeferred(ctx, wc.rel, wc.container, metaName, metaBlob, mt); werr != nil {
		s.rollbackWrite(ctx, iu.snapshotUploaded(), wc.created)
		return fmt.Errorf("secretdata: 上传 meta 失败: %w", werr)
	}
	cipherBytes = physBytesOf(out.Meta, int64(len(metaBlob)), false)
	// **一次有界批量校验**覆盖「分块 + meta」（含不可见 ⇒ 待复核 / 真不一致 ⇒ 失败重传的语义）。
	if verr := s.verifyBatchAndRepair(ctx, iu, out.Meta, wc); verr != nil {
		s.rollbackWrite(ctx, iu.snapshotUploaded(), wc.created)
		return verr
	}
	return s.commitEntry(ctx, wc, &metaEntry{
		size: wc.size, mtime: wc.mtime, dirSeg: wc.container, metaName: metaName, meta: out.Meta,
		phys: cipherBytes,
	}, iu.snapshotUploaded())
}

// applyUploadMetaExtra 把 ctx 携带的随上传 extra 合并进 shardseal.Meta.Extra
// （片 3：UploadSink.WriteFile 无 extra 参数，经 ctx 透传；未携带 = 零回归）。
// 合并而非覆盖（用户裁定 2026-10-26），供二次上传保留旧 KV。
func applyUploadMetaExtra(ctx context.Context, m *shardseal.Meta) {
	extra := syncpkg.UploadMetaExtraFrom(ctx)
	if len(extra) == 0 {
		return
	}
	if m.Extra == nil {
		m.Extra = make(map[string]any, len(extra))
	}
	maps.Copy(m.Extra, extra)
}

// chunkDelivery 是**块级交错上传**的交付形态（回退链见 docs/roadmap.md ①-附 §2）。
type chunkDelivery int

const (
	// deliverLocalPath：密文落本地临时文件后经 WithStagedLocalPath 交内层——内层跨其 md5 预扫 /
	// 上传 / 重试 / 秒传刷新全部复用同一路径（零重算、零二次拷贝），上传后立即丢弃 ⇒ 本地峰值 O(1 块)。
	deliverLocalPath chunkDelivery = iota
	// deliverInMemory：本地临时物不可用（staging 配额不足 / 临时目录不可用）但源可重读 ⇒ 直接把
	// 内存密文交内层（不落本地产物；产物随时可由源重算）⇒ 写仍成功（「空间不足回退」）。
	deliverInMemory
)

// interleavedUpload 是一次块级交错上传的执行句柄：交付形态 + 临时目录 + staging 配额释放 +
// 已上传路径表（失败回滚删新留旧）+ **块级并发上传池**。
//
// 并发模型（2026-11-04）：sink 只做「落本地/拷内存 + 登记 + 投递」，实际上传由 N 个 worker
// 并行执行。块间无序仅影响物理写入顺序（meta 按块名/哈希引用，与顺序无关）；任一 worker
// 失败 ⇒ 取消剩余投递并返回首个错误，由 writeFileStream 统一回滚。
type interleavedUpload struct {
	mode     chunkDelivery
	tmp      string
	release  func()
	mu       sync.Mutex
	uploaded []string
	// jobs 是有界队列（容量 = 并发数×2，背压限制内存/本地临时文件峰值）。
	jobs chan uploadJob
	wg   sync.WaitGroup
	// cancel 取消剩余投递（**不持有 ctx**：结构体只存取消函数，避免 containedctx）。
	cancel func()
	// cancelled 在首次失败时关闭：唤醒阻塞中的 submit（worker 已退出时不得永久阻塞）。
	cancelled chan struct{}
	// verifyMu/verifyItems/locals 支撑**批量延迟校验**（2026-11-04 用户设计）：
	// 上传阶段只投递（DeferVerify），全部写完后统一校验；不一致时用 locals 里的
	// 本地副本**自动重传**（重传耗尽才失败，并可重跑恢复）。
	verifyMu    sync.Mutex
	verifyItems []syncpkg.VerifyItem
	locals      map[string]string
	errOnce     sync.Once
	firstErr    error
	// finishOnce 保证 close(jobs)+Wait 只执行一次（幂等）。
	finishOnce sync.Once
}

// uploadJob 是一个待上传的密文块。data 恒为**已拷贝**的密文（不引用加密器缓冲）。
// local=true 时由 worker 落本地临时文件后经 WithStagedLocalPath 上传（内层跨 md5 预扫/
// 重试/秒传刷新复用同一路径），上传完即删 —— 落盘在 worker 内完成，本地峰值 = O(并发度)。
type uploadJob struct {
	container string
	name      string
	tmpDir    string
	local     bool
	data      []byte
	mt        int64
	hash      chunkHash
}

// DefaultUploadConcurrency / MaxUploadConcurrency 是块级并发默认值与上限。
// 外部卷 blocklet 较小（256KiB）：并发过高会放大下游限流与本地临时文件数；4-8 是实测甜点。
const (
	DefaultUploadConcurrency = 4
	MaxUploadConcurrency     = 16
)

// uploadConcurrencyFor 把配置值收敛到 [1, MaxUploadConcurrency]。
func uploadConcurrencyFor(v int) int {
	if v <= 0 {
		return DefaultUploadConcurrency
	}
	if v > MaxUploadConcurrency {
		return MaxUploadConcurrency
	}
	return v
}

// markUploaded 并发安全地登记「已发起上传的 blob」（回滚集合；先登记后上传）。
func (iu *interleavedUpload) markUploaded(p string) {
	if p == "" {
		return
	}
	iu.mu.Lock()
	iu.uploaded = append(iu.uploaded, p)
	iu.mu.Unlock()
}

// snapshotUploaded 返回回滚集合的拷贝（调用方随后可能继续追加，不能共享底层数组）。
func (iu *interleavedUpload) snapshotUploaded() []string {
	iu.mu.Lock()
	defer iu.mu.Unlock()
	out := make([]string, len(iu.uploaded))
	copy(out, iu.uploaded)
	return out
}

// fail 记录首个错误并取消剩余投递（worker 之间不互等，写路径统一回滚）。
func (iu *interleavedUpload) fail(err error) {
	if err == nil {
		return
	}
	iu.errOnce.Do(func() {
		iu.mu.Lock()
		iu.firstErr = err
		iu.mu.Unlock()
		if iu.cancelled != nil {
			close(iu.cancelled)
		}
		if iu.cancel != nil {
			iu.cancel()
		}
	})
}

// submit 投递一个上传任务（ctx 取消/已有错误时快速失败）。ctx 由调用方传入。
func (iu *interleavedUpload) submit(ctx context.Context, job uploadJob) error {
	if iu.jobs == nil {
		return nil // 未启用并发池（兜底路径）
	}
	iu.mu.Lock()
	err := iu.firstErr
	iu.mu.Unlock()
	if err != nil {
		return err
	}
	select {
	case iu.jobs <- job:
		return nil
	case <-iu.cancelled:
		return fmt.Errorf("secretdata: 分块上传已中止（其它块失败）")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// markVerify 登记一个待校验块（key + 期望 md5/size + 本地副本路径）。
func (iu *interleavedUpload) markVerify(it syncpkg.VerifyItem, local string) {
	iu.verifyMu.Lock()
	iu.verifyItems = append(iu.verifyItems, it)
	if local != "" {
		if iu.locals == nil {
			iu.locals = map[string]string{}
		}
		iu.locals[it.Key] = local
	}
	iu.verifyMu.Unlock()
}

// snapshotVerify 返回待校验项拷贝。
func (iu *interleavedUpload) snapshotVerify() []syncpkg.VerifyItem {
	iu.verifyMu.Lock()
	defer iu.verifyMu.Unlock()
	out := make([]syncpkg.VerifyItem, len(iu.verifyItems))
	copy(out, iu.verifyItems)
	return out
}

// cleanupLocals 删除全部本地副本（校验通过或回滚后调用）。
func (iu *interleavedUpload) cleanupLocals() {
	iu.verifyMu.Lock()
	paths := make([]string, 0, len(iu.locals))
	for _, p := range iu.locals {
		paths = append(paths, p)
	}
	iu.locals = nil
	iu.verifyMu.Unlock()
	for _, p := range paths {
		_ = os.Remove(p)
	}
}

// finish 关闭队列并等待全部上传完成，返回首个错误（幂等；调用方据此决定回滚）。
func (iu *interleavedUpload) finish() error {
	iu.finishOnce.Do(func() {
		if iu.jobs != nil {
			close(iu.jobs)
		}
		iu.wg.Wait()
	})
	iu.mu.Lock()
	err := iu.firstErr
	iu.mu.Unlock()
	return err
}

// close 释放 staging 配额预留并删除本地临时目录（幂等，写路径 defer 调用）。
func (iu *interleavedUpload) close() {
	_ = iu.finish()    // 幂等；错误已由 writeFileStream 在收尾处检查
	iu.cleanupLocals() // 批量模式下保留的本地副本（成功后/失败回滚后统一清理）
	if iu.tmp != "" {
		_ = os.RemoveAll(iu.tmp)
	}
	if iu.release != nil {
		iu.release()
	}
}

// startUploadWorkers 启动 N 个上传 worker（写入结束后由 finish 收口）。
// ctx 由调用方传入并仅在 worker 生命周期内使用（不存入 iu）。
func (s *SecretdataFS) startUploadWorkers(ctx context.Context, iu *interleavedUpload, n int) {
	for range n {
		iu.wg.Go(func() {
			for job := range iu.jobs {
				if err := s.runUploadJob(ctx, job); err != nil {
					iu.fail(err)
					return
				}
			}
		})
	}
}

// runUploadJob 执行单块上传（local 形态先落临时文件，上传后即删）。
func (s *SecretdataFS) runUploadJob(ctx context.Context, job uploadJob) error {
	if job.local {
		local := filepath.Join(job.tmpDir, job.name)
		if werr := os.WriteFile(local, job.data, 0o600); werr != nil {
			return fmt.Errorf("secretdata: 落本地分块 %s 失败: %w", job.name, werr)
		}
		defer func() { _ = os.Remove(local) }()
		return s.uploadLocalChunk(ctx, job.container, job.name, local, job.mt, job.hash, nil)
	}
	return s.uploadBlob(ctx, path.Join(job.container, job.name), job.data, job.mt)
}

// beginInterleavedUpload 准备块级交错上传（含**回退链**，docs/roadmap.md ①-附 §2）：
//
//	① 产物在场（本轮加密即将产出分块密文）且本地可落 ⇒ 本地路径交付（常规形态，本地峰值 O(1 块)）；
//	② 本地产物不可用（staging 配额不足 / 临时目录不可用）但**源可重读**（本地文件 / 已暂存路径）
//	   ⇒ 内存交付（不落本地产物；该产物随时可由源重算）⇒ 写仍成功，不直接失败；
//	③ 都不可行（源不可重读：管道 / 内存 reader 等一次性源）⇒ fail-closed，返回明确错误——
//	   绝不静默降级为「不可重试且不可校验的写」。
//
// 注：staging **配额**拒绝（策略门）同样走本链（②/③）——配额拒绝在源可重读时不再等于写失败，
// 但源不可重读时仍 fail-closed（既有锁定语义：防本地磁盘打满）。
func (s *SecretdataFS) beginInterleavedUpload(ctx context.Context, wc writeCtx, policy shardseal.BlockPolicy) (*interleavedUpload, error) {
	release, rerr := s.stagingReserveInterleaved(ctx, wc.size, policy)
	tmp := ""
	var tmpRelease func()
	if rerr == nil {
		if t, rl, terr := s.newChunkTempDir(chunkTempPrefix, wc.rel); terr == nil {
			tmp, tmpRelease = t, rl
		} else {
			slog.Warn("secretdata: 本地临时分块目录不可用，按回退链评估降级", "rel", wc.rel, "error", terr)
			release()
			release, rerr = nil, terr
		}
	}
	if tmp != "" {
		// 配额释放与临时目录释放合并为一次（iu.close 调用 release 即两者都释放）。
		return s.newInterleavedUpload(ctx, deliverLocalPath, tmp, func() { release(); tmpRelease() }), nil
	}
	if !wc.sourceReplayable() {
		return nil, fmt.Errorf("secretdata: 本地临时物不可用（%s）且源不可重读（无法从源重算产物；"+
			"交错上传需要本地产物在场或源可重读）: %w", stagingDegradeReason(rerr), rerr)
	}
	// **降级必须可观测**（P2 修复，2026-10-19）：此前降级为内存交付时**无任何日志**，且
	// ctx 取消/配额拒绝被笼统描述成「配额不足」。此处显式 Warn + 区分原因。
	slog.Warn("secretdata: 本地 staging 不可用，按回退链降级为内存交付（源可重读 ⇒ 写仍成功）",
		"rel", wc.rel, "reason", stagingDegradeReason(rerr), "error", rerr)
	return s.newInterleavedUpload(ctx, deliverInMemory, "", func() {}), nil
}

// newInterleavedUpload 创建交错上传句柄并启动块级并发 worker。
func (s *SecretdataFS) newInterleavedUpload(ctx context.Context, mode chunkDelivery, tmp string, release func()) *interleavedUpload {
	wctx, cancel := context.WithCancel(ctx)
	n := uploadConcurrencyFor(s.opts.UploadConcurrency)
	iu := &interleavedUpload{
		mode: mode, tmp: tmp, release: release,
		jobs: make(chan uploadJob, n), cancel: cancel,
		cancelled: make(chan struct{}),
	}
	s.startUploadWorkers(wctx, iu, n)
	return iu
}

// stagingDegradeReason 把 staging 预留/临时目录失败归类为**准确**的原因文案（供日志/错误
// 使用）：区分「调用方 ctx 取消或超时」与「配额拒绝」，避免把 ctx 取消说成配额不足。
func stagingDegradeReason(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "调用方上下文已取消"
	case errors.Is(err, context.DeadlineExceeded):
		return "调用方上下文超时"
	case errors.Is(err, syscall.ENOSPC):
		return "本地临时目录磁盘满"
	case errors.Is(err, syncpkg.ErrStagingQuotaExceeded):
		return "staging 配额不足"
	default:
		return "本地临时目录不可用"
	}
}

// sourceReplayable 报告本写路径的源能否在产物丢失后**重读**（本地文件 / 调用方已暂存路径）。
func (wc writeCtx) sourceReplayable() bool { return wc.sourcePath != "" }
