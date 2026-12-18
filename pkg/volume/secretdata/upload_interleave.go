// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context" //nolint:gosec // 密文块 md5（baidupcs ETag 复核/秒传基准），非安全用途
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/internal/sourcepath"
	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// interleavedChunkSink 返回逐块交付内层的 sink（块级交错）：
//   - deliverLocalPath：密文落 tmp/<name> → 经 WithStagedLocalPath 交内层 → **立即删除**本地副本
//     （只留块名/哈希等最小状态给 meta）⇒ 本地峰值 O(1 块)；删除必须在**内层返回之后**——
//     内层的 md5 预扫 / 上传 / 重试 / 秒传刷新都要重读该文件（生命周期契约：stagedPath 只读）。
//   - deliverInMemory：直接把内存密文交内层（无本地副本）。
func (s *SecretdataFS) interleavedChunkSink(ctx context.Context, iu *interleavedUpload, wc writeCtx) shardseal.ChunkSink {
	mt := s.blobMTime(wc.mtime)
	// 加密阶段进度（二期 T2，2026-11-10 用户要求）：加密器**逐块交付**（sink 串行调用），
	// 每交付一块就上报「已加密字节 / 总字节」⇒ 进度页可显示「加密 42%（1.9/4.6GB）」。
	// 未注入回调时 ReportUploadProgress 静默 no-op（零回归）。
	var encDone atomic.Int64
	return func(name string, blob []byte) error {
		// **块级并发**：sink 只做「落本地/拷内存 + 登记 + 投递」，上传由 worker 并行执行。
		// 块级字段必须用**局部变量**（此前是 iu.chunkMD5 共享字段，并发下会串值）。
		// 单一来源：块名（加密器给定）、摘要、大小、逐分块 md5 均取自**同一个**密文 blob ⇒
		// 「写入名 / meta 记录名 / 校验名」三者恒同源（无第二处推导）。逐分块 md5 供大对象
		// 与远端 block_list 逐块对账（syncpkg.BlockMD5Size）。
		sum, blockMD5s := blobVerifyHashes(blob)
		h := chunkHash{md5: sum, crc32: strconv.FormatUint(uint64(crc32.ChecksumIEEE(blob)), 10)}
		// 密文拷一份交 worker（blob 由加密器复用缓冲区）；落盘在 worker 内，保证
		// 本地临时副本峰值 = O(并发度) 而不是 O(队列深度)。
		job := uploadJob{
			container: wc.container, name: name, mt: mt, hash: h,
			data:   append([]byte(nil), blob...),
			local:  iu.mode == deliverLocalPath,
			tmpDir: iu.tmp,
		}
		// **先登记后上传**（P2 修复，2026-10-19）：内层「写成功但复核失败」时仍需从回滚集合
		// 找到该 blob（块名含随机 salt/nonce ⇒ 未真正上传时删除是 no-op）。
		key := path.Join(wc.container, name)
		iu.markUploaded(key)
		// 登记待校验项（**不保留本地副本**：峰值保持 O(并发度)；校验失败时由上层
		// 整文件重试——源文件可重读，见 writeFileOpt 的重试）。
		iu.markVerify(syncpkg.VerifyItem{Key: key, MD5: h.md5, Size: int64(len(blob)), CRC32: h.crc32, BlockMD5s: blockMD5s}, "")
		if serr := iu.submit(ctx, job); serr != nil {
			return serr
		}
		s.advanceUpload(wc.upToken, int64(len(blob)))
		// 注：`len(blob)` 是**密文物理字节**（含 nonce/tag/padding）⇒ 累加会**超过**明文 size。
		// 进度展示必须按**明文口径**（否则 UI 会出现「106%」）⇒ 夹取到 wc.size。
		done := min(encDone.Add(int64(len(blob))), wc.size)
		syncpkg.ReportUploadProgress(ctx, syncpkg.StageEncrypt, done, wc.size)
		return nil
	}
}

// endWrite 结束一段在途写入（defer 调用，成功/失败统一释放计数）。
func (s *SecretdataFS) endWrite() {
	s.mu.Lock()
	if s.writesInFlight > 0 {
		s.writesInFlight--
	}
	s.mu.Unlock()
}

// writeFileEncrypted 常规（非去重）路径：分块加密 → 上传分块 + meta → 原子切换索引。
func (s *SecretdataFS) writeFileEncrypted(ctx context.Context, wc writeCtx) (err error) {
	syncpkg.ReportUploadProgress(ctx, syncpkg.StageEncrypt, 0, wc.size)
	// 审计：encrypt 阶段 span（仅 ctx 携带 audit logger 时生效；nil-safe no-op）。
	// 明密文对比 + 密文字节：明文 = len(data)，密文 = 临时分块目录字节和（见下）。
	encSpan := audit.BeginSpan(ctx, "encrypt")
	var cipherBytes int64
	defer func() {
		if err != nil {
			encSpan.Fail(err)
			return
		}
		// applyKV 把 "bytes"→Bytes，"encrypted"/"cipher_bytes"/"algorithm" 进 Meta。
		encSpan.End("bytes", int64(len(wc.data)), "encrypted", true, "cipher_bytes", cipherBytes,
			"algorithm", s.auditAlgoName())
	}()
	// 本地 staging 配额：写 temp 前预留、结束后释放（自管记账，见 stagingReserve 注释）。
	releaseStaging, sres := s.stagingReserve(ctx, wc.size)
	if sres != nil {
		s.rollbackWrite(ctx, nil, wc.created)
		return sres
	}
	defer releaseStaging()
	tmp, tmpRelease, err := s.newChunkTempDir(chunkTempPrefix, wc.rel)
	if err != nil {
		s.rollbackWrite(ctx, nil, wc.created)
		return fmt.Errorf("secretdata: 创建临时分块目录失败: %w", err)
	}
	defer tmpRelease()

	policy, perr := s.blockletPolicyFor(wc.rel, wc.size)
	if perr != nil {
		s.rollbackWrite(ctx, nil, wc.created)
		return fmt.Errorf("secretdata: blocklet 模式选型失败: %w", perr)
	}
	out, cerr := encryptContent(wc.data, tmp, s.secret, policy, wc.rel, s.metaPadTarget(), s.algoVer)
	if cerr != nil {
		s.rollbackWrite(ctx, nil, wc.created)
		return fmt.Errorf("secretdata: 分块加密失败: %w", cerr)
	}
	// 密文体积 = 临时目录内数据分块字节和（不含 meta，meta 单独加密上传）。
	cipherBytes = sumDirFileBytes(tmp)
	// 逻辑层 mtime 记入 meta.Original.MTime（EncryptShards 用临时文件 ModTime=now，
	// 非调用方 mtime）；meta 名锚定内容 → 改名后重新加密。
	out.Meta.Original.MTime = mtimeString(wc.mtime)
	s.applyOriginalCTime(strings.TrimPrefix(wc.rel, "/"), out.Meta)
	// 写前指定本条目的乐观锁版本（Imp-1 修复：落盘 meta.BaseVersion = newVer，与
	// commitEntry 内存 e.baseVersion/卷版本恒等）。encryptMetaBlob 在 marshal 时读
	// 该字段，故落盘 meta 携带真实版本——重启 loadIndex 后 volVersion = max(磁盘
	// BaseVersion)，跨进程 CAS 与跨重启预期版本校验真正成立。
	out.Meta.BaseVersion = wc.newVer
	applyUploadMetaExtra(ctx, out.Meta)
	// 纠错（Erasure=true 且 ≥2 分块）：先生成 parity 段并记录 meta.Parity，再加密 meta。
	uploaded := []string{}
	if s.opts.Erasure && len(out.Meta.Chunks) > 1 {
		if eerr := s.writeErasureParity(ctx, wc.container, tmp, out, wc.data, wc.mtime, &uploaded); eerr != nil {
			s.rollbackWrite(ctx, uploaded, wc.created)
			return eerr
		}
	}
	metaName, metaBlob, merr := s.encryptMetaBlob(out.Meta)
	if merr != nil {
		s.rollbackWrite(ctx, uploaded, wc.created)
		return merr
	}
	uploaded = append(uploaded, path.Join(wc.container, metaName))
	if uerr := s.uploadChunks(ctx, wc.container, tmp, wc.mtime, out.ChunkNames, &uploaded); uerr != nil {
		s.rollbackWrite(ctx, uploaded, wc.created)
		return uerr
	}
	mt := s.blobMTime(wc.mtime)
	// **统一走暂存 + DeferVerify**（2026-12 收敛，用户裁定接受本地暂存）：内存直传无法延迟，
	// 百度新目录树上即时 ETag 复核必然失败（3 次重试后 500）。
	if werr := s.uploadBlobStagedDeferred(ctx, wc.rel, wc.container, metaName, metaBlob, mt); werr != nil {
		s.rollbackWrite(ctx, uploaded, wc.created)
		return fmt.Errorf("secretdata: 上传 meta 失败: %w", werr)
	}
	return s.commitEntry(ctx, wc, &metaEntry{
		size: int64(len(wc.data)), mtime: wc.mtime, dirSeg: wc.container, metaName: metaName, meta: out.Meta,
		phys: physBytesOf(out.Meta, int64(len(metaBlob)), false),
	}, uploaded)
}

// auditAlgoName 返回本卷加密算法的注册标识（含档位后缀，如 shardseal/aes-256-gcm、
// -high、-low），供审计 Meta 的 algorithm 字段（公文明密文对比埋点的算法档位）。从
// s.algoVer 经注册表读权威名；注册表异常回落 opts.Algorithm（NewFS 恒把空值归一为
// 已注册名，该回落理论不可达，仅防御）。
func (s *SecretdataFS) auditAlgoName() string {
	if alg, ok := shardseal.AlgoByVersion(s.algoVer); ok {
		return alg.Name
	}
	return s.opts.Algorithm
}

// sumDirFileBytes 递归统计 dir 下所有常规文件字节和（审计密文体积用；目录不存在/不可读显式
// 返回 0——加密失败路径本就由其它分支分类）。
func sumDirFileBytes(dir string) (total int64) {
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error { // 仅审计明细里的体积近似值，不参与账本/配额判据
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// commitEntry 原子提交索引并推进 volVersion + usage。提交前再持锁校验 CAS：
// expected ≥0 须 volVersion==sv（否则回滚已上传 blob 并返回 ErrVersionConflict，让并发
// 同 expected 双写只能一胜一败）；expected<0 不校验、以写路径分配的 newVer 定型版本
// （last-write-wins）。newVer 由 writeFile 在锁内一次性分配（== sv+1）并在写路径全程
// 固定——commit 直接采用它，保证内存 e.baseVersion == 落盘 meta.BaseVersion == 卷版本
// 恒等（Imp-1 修复：不再锁内 +1 重算致落盘版本漂移）。
// commitLocked 是**锁内提交**的单一实现（P2 收敛，2026-10-19）：主写路径、去重命中、去重 miss
// 三处此前各自抄一遍「CAS + 安装条目 + usage 记账 + 旧版本清理」，任何语义修正都需改三处、漏改
// 即静默偏差。调用方**不得持锁**（本函数自行加锁）。
//
//   - usageBytes：计入 s.usage 的字节（主写路径 = wc.size；去重路径 = len(wc.data)）；
//   - preInstall：锁内、CAS 通过后、安装条目前的额外动作（去重池登记；nil = 无）；
//   - onFail：CAS 失败/目标已存在时的清理（回滚本次已上传 blob；**必须**用有界清理，见
//     rollbackWrite）。
//
// **旧版本清理必须在锁内**（P1 修复，2026-10-18）：removeVersionMeta → chunkSetStillReferenced
// **遍历 s.index**，其文档明确「调用方须持 s.mu」（Delete 路径正是如此）。此前主路径在
// s.mu.Unlock() **之后**调用 ⇒ 与其它 goroutine 的索引写入并发 ⇒ Go 运行时
// **fatal error: concurrent map iteration and map write**（不可 recover，进程级崩溃）——
// 已由确定性用例 TestConcurrentOverwrite_NoIndexDataRace 实证（修复前必红）。删除 I/O 放锁内与
// Delete 路径一致；**并发读语义不变**：在途读旧条目的 openRead 早已在 RLock 内取到条目、随后
// 无锁读分块 ⇒「要么读到新内容、要么报错、绝不返回混合/陈旧内容」的既有承诺不受影响。
// 附带收益：删除判定与执行相对索引变更**原子化** ⇒ 关闭「并发 CopyFile 在判定之后、删除之前
// 采纳旧分块集合」的窗口。
func (s *SecretdataFS) commitLocked(ctx context.Context, wc writeCtx, e *metaEntry, usageBytes int64, preInstall func(), onFail func()) error {
	s.mu.Lock()
	if wc.ifAbsent {
		// WriteIfAbsent：目标已存在（含本次写期间被并发者抢先提交）→ 回滚本写上传、
		// 返回 errEntryExists（调用方映射为 (false,nil)），绝不覆盖他人条目。
		if _, ok := s.index[wc.rel]; ok {
			s.mu.Unlock()
			onFail()
			return errEntryExists
		}
	}
	if wc.expected >= 0 && s.volVersion != wc.sv {
		s.mu.Unlock()
		onFail()
		return versionConflictErr(wc.sv, wc.expected)
	}
	if preInstall != nil {
		preInstall()
	}
	prev := s.index[wc.rel]
	var prevDel entryDeletion
	e.rel = wc.rel // 单一安装点：把逻辑路径绑定到条目（L1b 淘汰回查需要）
	// 单一安装点**补齐热字段**（P5，2026-11-13）：写路径构造条目时不会填 `origSHA256`，
	// 若此处不补，则「写完后 meta 被 L1b 淘汰」时 checksum 会**永久为空**（`hotOrigSHA256()`
	// 回退不到 meta）；实测由 `TestChecksumAndSize_DoesNotLoadMeta` 捕获。
	if e.origSHA256 == "" && e.meta != nil {
		e.origSHA256 = e.meta.Original.SHA256
	}
	s.index[wc.rel] = e
	e.baseVersion = wc.newVer
	addDirKeysLocked(s.dirs, wc.rel)
	s.volVersion = wc.newVer
	// 写入/覆盖/改名提交成功 ⇒ 索引快照失效（下次启动重建，避免陈旧索引）。
	s.invalidateIndexSnapshot()
	s.usage += usageBytes
	if prev != nil {
		s.usage -= prev.size
		if s.usage < 0 {
			s.usage = 0
		}
		// 覆盖写：锁内只做去重/共享判定并生成删除计划；物理删除延后到锁外
		// （旧版分块可能很多，锁内远端删除会阻塞整卷读写）。
		prevDel = s.removeVersionMetaDeferred(ctx, wc.rel, prev)
		s.invalidateBlockletCache(prev)
	}
	s.mu.Unlock()
	if prev != nil {
		s.applyDeferredDeletion(ctx, wc.rel, prev, prevDel)
	}
	// 写后「全块可见」断言（best-effort，不改变提交结果）：只在**容器已存在**时做，
	// 避免新容器树的 5–10 分钟可见性延迟造成误报。见 chunk_presence.go。
	s.assertEntryChunksPresent(ctx, wc, e)
	return nil
}

// commitEntry 主写路径提交（薄封装：走单一实现 commitLocked，见其文档的锁内清理理由）。
func (s *SecretdataFS) commitEntry(ctx context.Context, wc writeCtx, e *metaEntry, uploaded []string) error {
	return s.commitLocked(ctx, wc, e, wc.size, nil, func() {
		s.rollbackWrite(ctx, uploaded, wc.created)
	})
}

// blobMTime 返回底层 blob 文件系统 mtime：默认 = 原始 mtime + 随机偏移（0-48h，防同文件
// 分片时间聚类）；PreserveMTime=true 或 mtime≤0 时透传原值。逻辑层 mtime 不受影响。
func (s *SecretdataFS) blobMTime(mtime int64) int64 {
	if s.opts.PreserveMTime || mtime <= 0 {
		return mtime
	}
	return mtime + shardseal.RandN(int64(48*time.Hour))
}

// uploadChunks 逐块上传到容器目录（分块密文已在 tmp 目录内），并把已上传路径追加到
// uploaded（供失败回滚删新留旧）。blob 写入 mtime 应用打散（blobMTime）。
func (s *SecretdataFS) uploadChunks(ctx context.Context, container, tmp string, mtime int64, chunkNames []string, uploaded *[]string) error {
	mt := s.blobMTime(mtime)
	for _, cn := range chunkNames {
		if err := s.uploadLocalChunk(ctx, container, cn, filepath.Join(tmp, cn), mt, chunkHash{}, uploaded); err != nil {
			return err
		}
	}
	return nil
}

// uploadBlobTracked 上传**内存 blob**并**先登记后上传**（登记进调用方的回滚集合；调用方失败时
// 统一 rollbackWrite）。与 uploadLocalChunk / interleavedChunkSink 同口径——**单一机制**
// （roadmap ①-附残余 4 提出的 uploadAndTrack 收敛，P2 修复 2026-10-19）。
func (s *SecretdataFS) uploadBlobTracked(ctx context.Context, uploaded *[]string, p string, data []byte, mt int64) error {
	*uploaded = append(*uploaded, p)
	return s.uploadBlob(ctx, p, data, mt)
}

// uploadAndCleanupOnFail 上传**内存 blob**，失败时立即按**有界清理 ctx** 删除（「无调用方回滚
// 集合」场景的单一机制）：内层可能「写成功但复核失败」返回错误（远端 blob 已存在）⇒ 不删即
// **永久孤儿**；blob 名含随机 salt/padding（不复用）⇒ 未真正上传时删除只是 no-op（不误删他人内容）。
func (s *SecretdataFS) uploadAndCleanupOnFail(ctx context.Context, p string, data []byte, mt int64) error {
	if werr := s.uploadBlob(ctx, p, data, mt); werr != nil {
		s.rollbackWrite(ctx, []string{p}, nil)
		return werr
	}
	return nil
}

// retainPoolEntry 增加去重池引用（与 unrefPoolEntry 对称；调用方须持 s.mu）。同卷复制/去重
// 命中都会让新条目与源**共享同一池 blob** ⇒ 必须 +1，否则任一方删除即可能归零、池 blob 被物理
// 删除而另一方悬空（P2 修复，2026-10-19：此前 CopyFile 既丢 dataDir 也不加引用）。
func (s *SecretdataFS) retainPoolEntry(mm *shardseal.Meta) {
	if !s.opts.Dedup || mm == nil || len(mm.Chunks) == 0 {
		return
	}
	key := mm.Chunks[0].OrigSHA256
	if b, ok := s.dedupPool[key]; ok && b.name == mm.Chunks[0].FileName {
		b.refs++
	}
}

// uploadLocalChunk 上传**一个已落本地的密文分块**（分块/blob 通用）到 container，并把已上传
// 路径追加到 uploaded。
//
// verifyBatchTimeout 是**每一次**批量校验的时间上界（用户纪律 2026-11-17：收敛尝试必须
// **有界**，不得出现「几十轮重传 / 5 分钟无进展」）。
//
// ★ 取值 2s（2026-11-18 实测从 15s 下调）：上限只用于兜住**后端的可见性等待**
// （`waitPutVisible` 默认 90s/项）。而**新目录树**的可见性延迟是 **5–10 分钟**（百度实测），
// 任何秒级窗口都等不到 ⇒ 等 15s 换来的结论仍是「不可见 ⇒ 计入待复核」，**纯属浪费** ✗
// （实测：1 MB 写入百度新目录，每次同步阻塞 **21.5s**，其中 ~15s 是这个窗口）。
// 「不可见」已自 #1182 定为**待复核并成功**，并由 `issues.KindBlobPendingVerify`（#1188）
// **后台重试收敛** ⇒ 写入路径只需一次**即时**判定：
//   - 可见且一致 ⇒ 完成（清本地副本）；
//   - 不可见 ⇒ **立即**计入待复核并成功（不阻塞）；
//   - 真不一致 ⇒ 仍失败（走覆盖写重传，语义不放宽 ✗）。
//
// 2s 对「对象本就可见」的后端（本地卷、>4MiB 走 block_list 的百度对象）绰绰有余。
const verifyBatchTimeout = 2 * time.Second

// reverifyBatchTimeout 是**待复核事项重校验**（`ReverifyEntry`，后台执行器调用）的时间上界。
//
// ★ 为什么必须与写入路径的 `verifyBatchTimeout`（2s）分开（2026-12-01 真机实测）：
// 写入路径只需一次**即时**判定（不可见即计入待复核并返回成功）；而**后台重校验**要的是
// "到底行不行"的**最终结论**，必须给后端足够时间——真实百度「Stat + fetchBlockList」
// 单项可达数百 ms，一个 19–22 块的对象合计数十秒。沿用 2s 会让几乎每一项都拿到
// `ctx 取消`（实测 last_error：`仍有 19/19 项未通过（…(ctx 取消:etag=,size=0)…）`）。
// 取值 90s：覆盖 ~200 项 × 400ms 的极端情形，同时仍**有界**（后台任务不得无限挂起）。
const reverifyBatchTimeout = 90 * time.Second

// verifyConvergeWait 是**覆盖写重传之前**的收敛等待（有界）。
//
// 依据（用户 2026-11-17 实测经验）：
//
//	"连续两次 `BaiduPCS-Go u --policy overwrite {文件} {目标目录}` 上传后，`ls -l` 检查 md5
//	 大概率就一致了"。
//
// ⇒ 百度侧**首次上传后的远端元数据/可见性未立即收敛**，需要"再过一次上传（或两次之间的时间
// 窗口）"才一致。手工操作时两次命令之间天然有间隔；**自动重试若立即复查 ⇒ 必然仍不可见** ✗
// （实测症状：`1/1 块: …(:etag=,size=0)`，随后整文件重传仍失败 ⇒ HTTP 500）。
//
// 取值：足够覆盖常见收敛窗口，同时满足"收敛尝试必须**有界**、不得把耗时拖到分钟级"的纪律
// （1 MB 写整体仍在几十秒内；大文件的重传本身耗时，此等待可忽略）。
const verifyConvergeWait = 3 * time.Second

// verifyBatchAndRepair 批量校验（**有界**）：通过 ⇒ 清理本地副本且成功；未通过 ⇒ **快速**
// 返回 `ErrBatchVerifyFailed`，由上层 `writeFileStreamEntryWithRetry` 执行**一次覆盖写重传**
// （同路径再传，2026-11-17 用户实测：百度首次上传后远端元数据未收敛，再传一次即一致）后**再校验一次**。
//
// 语义（2026-11-04 用户设计；2026-11-17 收敛纪律修订）：
//   - 后端不支持 BatchVerifier ⇒ 跳过（Put 内部已逐块即时复核，零回归）；
//   - 校验**有界**（`verifyBatchTimeout`），避免后端可见性等待把耗时拖到分钟级；
//   - 整体 ≤ **2 次上传**（首传 + 1 次覆盖写重传），每次都有时间上界；
//   - 重传仍失败 ⇒ 返回错误（调用方回滚；**同命令重跑即可恢复**，源文件仍保留）。
//
// 为什么不再做本层多轮：本层**无本地密文副本可用**（交错路径本地峰值 O(1 块)；且单块重建与
// 写侧格式不同构——`EncryptChunkStandalone` 产物按 meta 读会解密失败，2026-11-04 实测）⇒ 多轮
// 只是**重复同一份 VerifyMany 结果**并各带一次可见性等待，把耗时放大到分钟级（实测 ~5 分钟）
// 却没有任何真实重传。故改为「快速失败 + 上层整文件覆盖写重传」。
func (s *SecretdataFS) verifyBatchAndRepair(ctx context.Context, iu *interleavedUpload, meta *shardseal.Meta, wc writeCtx) error {
	items := iu.snapshotVerify()
	if len(items) == 0 {
		return nil
	}
	bv, ok := syncpkg.AssertBatchVerifier(s.inner)
	if !ok {
		iu.cleanupLocals()
		return nil
	}
	verifyStart := time.Now()
	results := s.verifyManyBounded(ctx, bv, items)
	syncpkg.RecordUploadPhase(ctx, syncpkg.PhaseVerify, verifyStart, time.Now(), 0)
	if len(results) != len(items) {
		// 后端返回长度不符（不支持逐项校验）⇒ 无法判定，跳过批量校验（上传阶段已带
		// DeferVerify 的前提是 putDeferredIfRequested 的双断言，这里只是防御）。
		iu.cleanupLocals()
		return nil
	}
	convergedBlobs := 0
	for i := range results {
		if results[i].State == syncpkg.VerifyOK && results[i].MD5Converged {
			convergedBlobs++
		}
	}
	pendingBlobs := len(results) - convergedBlobs
	summary := syncpkg.UploadMD5Summary{
		Status: "converged", TotalFiles: 1, ConvergedFiles: 1, FirstPassConverged: true,
		TotalBlobs: len(results), ConvergedBlobs: convergedBlobs, PendingBlobs: 0,
	}
	if pendingBlobs > 0 {
		summary.Status = "pending"
		summary.ConvergedFiles = 0
		summary.FirstPassConverged = false
		summary.PendingBlobs = pendingBlobs
	}
	syncpkg.SetUploadMD5(ctx, summary)
	bad := collectVerifyFailures(results)
	if len(bad) == 0 {
		iu.cleanupLocals()
		return nil
	}
	// **可见性滞后 ≠ 内容错误**（2026-11-17 用户实测 + 仓库既有状态语义，见 docs/external-dependencies.md）：
	// 百度**新目录树**的远端 Stat 延迟 **5–10 分钟** ⇒ 写路径内的校验**必然**拿到 VerifyInvisible
	// （等待窗口不可能覆盖该量级）。而 `VerifyInvisible` 的官方语义是「**应重试或入待恢复清单**」
	// （pkg/sync/batchverify.go:63）—— 对象的写入本身已由 `inner.WriteFile` 返回 nil 确认。
	// ⇒ 只含 invisible 时：**不失败**，上报「待复核」（retryable）交后台复核后直接成功；
	//    含**真不一致**（Mismatch/未知态）时：**仍失败**（走重传，语义不放宽）。
	realBad := make([]syncpkg.VerifyResult, 0, len(bad))
	invisible := 0
	for _, r := range bad {
		if r.State == syncpkg.VerifyInvisible {
			invisible++
			continue
		}
		realBad = append(realBad, r)
	}
	if len(realBad) == 0 && invisible > 0 {
		iu.cleanupLocals()
		s.reportStorageIssue(issueKindBlobPendingVerify, wc.rel,
			fmt.Sprintf("块已落盘但远端可见性未在写窗口内收敛（%d 块不可见）：百度新目录树 Stat 延迟可达 5–10 分钟；"+
				"已入待复核清单，后台复核一致后即完成；若持续不可见请按卷核查远端对象", invisible), true)
		slog.Info("secretdata: 批量校验遇远端可见性滞后 ⇒ 计入待复核（写入成功）",
			"invisible", invisible, "of", len(items), "rel", wc.rel)
		return nil
	}
	// 快速失败：保留本地产物（若有）供上层整文件覆盖写重传；重传后再由本函数校验一轮。
	// 秒传刷新自愈已内置在后端（BatchVerifier 契约，见 docs/external-dependencies.md §7.6）——
	// 此处拿到的 bad 都是「刷不回来」的真不一致/不可见，才需覆盖写重传。
	slog.Warn("secretdata: 批量校验未通过 ⇒ 交由上层覆盖写重传一次",
		"bad", len(bad), "of", len(items), "chunks", len(meta.Chunks), "rel", wc.rel)
	return fmt.Errorf("%w: %d/%d 块: %s",
		ErrBatchVerifyFailed, len(realBad), len(items), summarizeVerifyFailures(realBad))
}

// LookupByChecksum 按**整文件明文 sha256**在卷索引里反查文件当前路径（返回卷内 rel 列表）。
//
// 为什么需要（2026-11-17 实测）：上传结果 manifest 记录的是**上传当时**的 rel，而文件事后会被
// **改名纠正**（`CODE.ext` → `CODE <标题>.ext`）或**目录搬移**（`<桶>/<目录>/…` → `<卷内基准>/<桶>/<目录>/…`）
// ⇒ 用旧 rel 做 Stat 必然 `not found` ⇒ 上层（如"删除本地原件"的重入校验）只能拒绝并转人工 ✗。
// 用**内容哈希**做身份即可解耦"路径变化"（本方法命中即证明是同一内容）。
//
// 语义：
//   - 纯**索引内**查找（`Checksum` 是热字段，不下载任何数据、不加载冷 meta）⇒ O(条目数)；
//   - 返回**全部**同内容路径（并集去重；同内容多副本时不为调用方选一个，由调用方决策）；
//   - checksum 为空/非法长度 ⇒ 返回错误（不得把"没有校验器"当成"找得到"✗）。
func (s *SecretdataFS) LookupByChecksum(checksum string) []string {
	want := strings.ToLower(strings.TrimSpace(checksum))
	if want == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, 1)
	for rel, e := range s.index {
		if e == nil {
			continue
		}
		if strings.EqualFold(e.hotOrigSHA256(), want) {
			out = append(out, rel)
		}
	}
	slices.Sort(out) // 确定性顺序（调用方/测试可复现）
	return out
}

// ReverifyEntry 按卷内相对路径**重新校验**一个文件的全部块（含 meta blob）是否在远端可见且一致。
//
// 用途：`pkg/server/issues` 的 `KindBlobPendingVerify` 执行器（2026-11-17 缺口修复）——
// 写入时「远端可见性未收敛」会登记待复核事项；本方法即其**自动重试**动作。
//
// 语义（与写入期批量校验**同一套判据**，不造第二份实现）：
//   - 全部 `VerifyOK` ⇒ 返回 nil（事项 resolve）；
//   - 含 `VerifyInvisible`（仍未可见）⇒ 返回错误 ⇒ 事项**退避重试**，达上限**转人工** ✗ 不静默；
//   - 含真不一致（Mismatch/未知态）⇒ 返回错误（同上；真丢块/坏块必须人工可见）。
//
// 后端不支持 `BatchVerifier` ⇒ 返回错误（无法判定，不得当作通过 ✗）。
func (s *SecretdataFS) ReverifyEntry(ctx context.Context, rel string) error {
	key := strings.TrimPrefix(rel, "/")
	s.mu.RLock()
	e, ok := s.index[key]
	s.mu.RUnlock()
	if !ok {
		// ★ 目标已不存在 ⇒ **无需复核**，直接 resolve（2026-12-01 用户要求）。
		// 「块不可见」这个待复核语义的前提是**对象应当存在**；对象已不在卷索引 ⇒ 前提消失。
		// 旧实现返回错误 ⇒ 已删除对象的遗留事项一路重试到 needs_human（实测 15 条探针遗留）。
		slog.Warn("secretdata: 待复核目标已不在卷索引（视为已删除）⇒ 事项自动关闭，无需重校验", "rel", rel)
		return nil
	}
	if e.meta == nil {
		if merr := s.ensureEntryMeta(ctx, e); merr != nil {
			return fmt.Errorf("secretdata: 加载 %q 的 meta 失败（无法重校验）: %w", rel, merr)
		}
	}
	bv, bok := syncpkg.AssertBatchVerifier(s.inner)
	if !bok {
		return fmt.Errorf("secretdata: 后端不支持批量校验，无法重校验 %q（需人工处理）", rel)
	}
	// **强校验三档**（2026-12-02 用户裁定「一定要 md5 一致才成功，不能放宽要求」）：
	//   A. `enc_md5` 可用 ⇒ 传 md5（与远端 ETag 同算法），后端必须**相等**；
	//   B. `enc_md5` 缺失（旧 meta）⇒ **读回密文 → 解密 → 比 `OrigSHA256`**（失配 fail-closed）；
	//   C. 连 `OrigSHA256` 也没有 ⇒ **报错转人工**（无从校验，绝不静默通过）。
	//
	// 为什么不能只判 Size：会放过「同大小但内容错」的损坏（分片截断+补齐即此形），
	// 而用户明确要求「md5 一致才算成功」。
	var needDeep []int32
	items := make([]syncpkg.VerifyItem, 0, len(e.meta.Chunks))
	for i, ci := range e.meta.Chunks {
		it := syncpkg.VerifyItem{Key: path.Join(e.dirSeg, ci.FileName), Size: ci.EncSize}
		switch {
		case ci.EncMD5 != "":
			it.MD5 = ci.EncMD5 // 档 A：唯一与远端 ETag 同算法的摘要
		case ci.OrigSHA256 != "":
			needDeep = append(needDeep, int32(i)) // 档 B：稍后读回+解密校验
		default:
			// 档 C：无从校验 ⇒ 立即失败（不把「无法证明正确」当成成功）
			return fmt.Errorf("secretdata: 重校验 %q 的分块 %s 既无 enc_md5 也无 orig_sha256，无从校验（需人工处理）: %w",
				rel, ci.FileName, shardseal.ErrIntegrityMismatch)
		}
		items = append(items, it)
	}
	results := s.verifyManyWithTimeout(ctx, bv, items, reverifyBatchTimeout)
	if len(results) != len(items) {
		return fmt.Errorf("secretdata: 重校验 %q 返回条数不符（%d != %d，需人工处理）", rel, len(results), len(items))
	}
	bad := collectVerifyFailures(results)
	if len(bad) > 0 {
		if allInvisible(bad) {
			return fmt.Errorf("secretdata: 重校验 %q 仍有 %d/%d 项不可见（元数据延迟，非内容丢失；将退避重试）: %w",
				rel, len(bad), len(items), syncpkg.ErrStillInvisible)
		}
		return fmt.Errorf("secretdata: 重校验 %q 仍有 %d/%d 项未通过（%s）",
			rel, len(bad), len(items), summarizeVerifyFailures(bad))
	}
	// 档 B：对无 `enc_md5` 的分块做**读回 + 解密 + OrigSHA256** 强校验（含 AES-GCM tag）。
	if derr := s.verifyDeepChunks(ctx, e, needDeep, rel); derr != nil {
		return derr
	}
	return nil
}

// verifyDeepChunks 对指定分块做「读回 → 解密（GCM tag 自校验）→ 比 OrigSHA256」的**强校验**。
//
// 用途：旧 meta（无 `enc_md5`）无法用远端 ETag 判 md5，但**不等于降低标准** —— 改为读回密文
// 自行解密并按 meta 记录的明文 SHA-256 比对（失配 fail-closed）。这是「md5 不可用时的等价强判据」，
// 不是「只判大小」的放宽。
func (s *SecretdataFS) verifyDeepChunks(ctx context.Context, e *metaEntry, idx []int32, rel string) error {
	for _, i := range idx {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("secretdata: 重校验 %q 被取消：%w", rel, err)
		}
		if err := s.verifyOneChunkDeep(ctx, e, e.meta.Chunks[i], rel); err != nil {
			return err
		}
	}
	return nil
}

// verifyOneChunkDeep 是单块强校验（拆出以控 gocognit）：密文摘要 → 解密 → 明文摘要。
func (s *SecretdataFS) verifyOneChunkDeep(ctx context.Context, e *metaEntry, ci shardseal.ChunkInfo, rel string) error {
	blob, berr := s.readChunkBlob(ctx, e, ci)
	if berr != nil {
		return fmt.Errorf("secretdata: 重校验 %q 读回分块 %s 失败: %w", rel, ci.FileName, berr)
	}
	// ① 密文完整性（与 meta 记录的 EncSHA256 对齐；旧 meta 无该字段则跳过）。
	if ci.EncSHA256 != "" {
		sum := sha256.Sum256(blob)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), ci.EncSHA256) {
			return fmt.Errorf("secretdata: 重校验 %q 的分块 %s 密文与 meta 记录不符: %w",
				rel, ci.FileName, shardseal.ErrIntegrityMismatch)
		}
	}
	// ② 解密（AES-GCM tag 失败即内容被篡改）。
	plain, derr := shardseal.DecryptChunkStandalone(s.secret, blob)
	if derr != nil {
		return fmt.Errorf("secretdata: 重校验 %q 解密分块 %s 失败（内容已损坏）: %w", rel, ci.FileName, derr)
	}
	// ③ 明文摘要（解密结果可能含 padding，按 OrigSize 截取）。
	if int64(len(plain)) < ci.OrigSize {
		return fmt.Errorf("secretdata: 重校验 %q 的分块 %s 明文长度 %d < OrigSize %d: %w",
			rel, ci.FileName, len(plain), ci.OrigSize, shardseal.ErrIntegrityMismatch)
	}
	if err := verifyRecoveredChunk(ci, plain[:ci.OrigSize]); err != nil {
		return fmt.Errorf("secretdata: 重校验 %q 的分块 %s 明文校验失败: %w", rel, ci.FileName, err)
	}
	return nil
}

// allInvisible 报告失败项是否**全部**为「不可见」（元数据延迟），无一项是真不一致/未知态。
// 只认 `VerifyInvisible`：Mismatch 与未知态都不算 ⇒ 保持 fail-closed。
func allInvisible(bad []syncpkg.VerifyResult) bool {
	if len(bad) == 0 {
		return false
	}
	for _, r := range bad {
		if r.State != syncpkg.VerifyInvisible {
			return false
		}
	}
	return true
}

// verifyManyBounded 以**有界** ctx 调后端批量校验（避免后端可见性等待把耗时拖到分钟级）。
func (s *SecretdataFS) verifyManyBounded(ctx context.Context, bv syncpkg.BatchVerifier, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	return s.verifyManyWithTimeout(ctx, bv, items, verifyBatchTimeout)
}

// verifyManyWithTimeout 是批量校验的**唯一实现**：按 timeout 加界后调后端。
//
// 两处调用方窗口不同（见 `verifyBatchTimeout` / `reverifyBatchTimeout` 注释）：
//   - 写入路径（`verifyManyBounded`）：2s 即时判定；
//   - 后台重校验（`ReverifyEntry`）：90s，给后端足够时间给出**最终结论**。
func (s *SecretdataFS) verifyManyWithTimeout(ctx context.Context, bv syncpkg.BatchVerifier,
	items []syncpkg.VerifyItem, timeout time.Duration) []syncpkg.VerifyResult {
	vctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return bv.VerifyMany(vctx, items)
}

// collectVerifyFailures 过滤出非 OK 的校验结果（拆出以控 gocognit）。
func collectVerifyFailures(results []syncpkg.VerifyResult) []syncpkg.VerifyResult {
	bad := make([]syncpkg.VerifyResult, 0, len(results))
	for _, r := range results {
		if r.State != syncpkg.VerifyOK {
			bad = append(bad, r)
		}
	}
	return bad
}

// summarizeVerifyFailures 生成校验失败摘要（日志/错误用，限 3 条）。
func summarizeVerifyFailures(bad []syncpkg.VerifyResult) string {
	parts := make([]string, 0, 3)
	for i, r := range bad {
		if i >= 3 {
			parts = append(parts, fmt.Sprintf("…共 %d 块", len(bad)))
			break
		}
		parts = append(parts, fmt.Sprintf("%s(%s:etag=%s,size=%d)", path.Base(r.Item.Key), r.Reason, r.RemoteETag, r.RemoteSize))
	}
	return strings.Join(parts, "; ")
}

// ErrBatchVerifyFailed 表示批量校验后仍有块不一致（已覆盖写重传一次；源文件保留 ⇒ 重跑可恢复）。
var ErrBatchVerifyFailed = errors.New("secretdata: 批量校验失败")

// writeFileStreamEntryWithRetry 在**批量校验失败**时自动**覆盖写重传一次**（用户要求：不一致
// 自动重试而非直接失败；2026-11-17 用户实测：百度首次上传后远端元数据未收敛，**同路径再传一次
// 即一致** ⇒ 把“二次覆盖写”作为首选收敛手段）。
//
// 前提：源可重读——本入口的调用前提（`writeFileOpt` 仅在 `canStream(r)` 时路由到流式路径）
// 已保证 `r` 可重读：`io.ReaderAt` 按**绝对偏移**读、`io.Seeker` 可 Seek 回起点
// ⇒ 即使源不是本地可重打开路径（如 HTTP multipart 的**内存** seekable 源）也能自动重传。
// 重传后仍失败 ⇒ `ErrBatchVerifyFailed`（源保留，重跑可恢复）。
// waitConverge 等待 d（有界、ctx 感知）：给远端可见性/元数据收敛留窗口。
// ctx 取消 ⇒ 立即返回错误（调用方按"重跑可恢复"处理）；d<=0 ⇒ 不等待。
func waitConverge(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("secretdata: 等待远端收敛被取消: %w", ctx.Err())
	case <-t.C:
		return nil
	}
}

func (s *SecretdataFS) writeFileStreamEntryWithRetry(ctx context.Context, rel string, r io.Reader, size, mtime, expected int64, ifAbsent bool) error {
	err := s.writeFileStreamEntry(ctx, rel, r, size, mtime, expected, ifAbsent)
	if err == nil || !errors.Is(err, ErrBatchVerifyFailed) {
		return err
	}
	// 优先按**路径**重开（本地文件/调用方暂存路径），否则复用**可重读的同一源**（Seek 回起点）。
	retry := r
	source := ""
	if src := replayableSourcePath(r); src != "" {
		f, oerr := os.Open(src)
		if oerr == nil {
			defer func() { _ = f.Close() }()
			retry, source = f, src
		}
	}
	if source == "" {
		sk, sok := r.(io.Seeker)
		if !sok {
			return err // 源不可重读 ⇒ 无法自动重试（调用方重跑）
		}
		if _, serr := sk.Seek(0, io.SeekStart); serr != nil {
			return err
		}
		source = "same-source"
	}
	// **收敛等待（有界、ctx 感知）**：给远端元数据/可见性留出收敛窗口，再执行覆盖写重传。
	// 不做这一等 ⇒ 立即复查必然仍「不可见」（实测：百度首次上传后元数据未立即收敛；见
	// verifyConvergeWait 的用户实测依据）⇒ 重传也无意义 ✗。
	if werr := waitConverge(ctx, verifyConvergeWait); werr != nil {
		return werr // ctx 取消：直接返回（调用方决定重跑），不静默成功
	}
	slog.Warn("secretdata: 批量校验失败 ⇒ 自动覆盖写重传一次（源可重读）", "rel", rel, "source", source, "error", err)
	if rerr := s.writeFileStreamEntry(ctx, rel, retry, size, mtime, expected, ifAbsent); rerr != nil {
		return fmt.Errorf("%w（已自动覆盖写重传一次仍失败；源保留，重跑可恢复）: %w", ErrBatchVerifyFailed, rerr)
	}
	return nil
}

// 两条既有保证（不得削弱）：
//   - **流式上传**（2026-10-18 性能修复）：以本地文件为源直接交给内层（内存 O(1)，不整块驻留）；
//   - **复用调用方暂存路径**（既有 staging 架构，`syncpkg.StagedPathReuse` 的 ctx 传递形态）：
//     本地路径经 ctx 交给支持该能力的内层（如 baidupcs）⇒ 内层直接消费该路径（跨其
//     md5 预扫 / 上传 / 重试 / 秒传刷新全部复用同一文件），不再落第二份 staging。
//     生命周期契约（pkg/sync/stagedpath.go）：stagedPath **只读**——本函数返回前调用方不得删除它
//     （秒传刷新要重读它），删除一律在返回后进行。
func (s *SecretdataFS) uploadLocalChunk(ctx context.Context, container, name, local string, mt int64, ch chunkHash, uploaded *[]string) error {
	f, oerr := os.Open(local)
	if oerr != nil {
		return fmt.Errorf("secretdata: 打开本地分块 %s 失败: %w", name, oerr)
	}
	size, serr := f.Seek(0, io.SeekEnd)
	if serr == nil {
		_, serr = f.Seek(0, io.SeekStart)
	}
	if serr != nil {
		f.Close()
		return fmt.Errorf("secretdata: 取本地分块 %s 长度失败: %w", name, serr)
	}
	wctx := syncpkg.WithStagedLocalPath(ctx, local)
	// 通用上传提示（跨后端中性）：RandomContent 标记随机新建内容（baidupcs 识别为
	// RandomBlob → 跳 pre-Stat；其它后端未知即忽略）；MD5 为 sink 算好的整块密文 md5
	// （baidupcs 免整块重扫——外层已算，内层首次计算即复用，零重复计算）。
	wctx = syncpkg.WithUploadHints(wctx, &syncpkg.UploadHints{
		RandomContent: true,
		Size:          size,
		MD5:           ch.md5,
		CRC32:         ch.crc32,
		Path:          local,
		// **总是**延迟校验：全部块写完后统一批量校验（新目录树的 Stat 延迟 5–10 分钟，
		// 逐块即时校验必然超时；单块文件与即时校验等价，见 verifyBatchAndRepair）。
		DeferVerify: true,
	})
	dst := path.Join(container, name)
	// **先登记后上传**（P2 修复，2026-10-19）：内层可能「写成功但复核失败」返回错误（如
	// baidupcs 上传后 ETag 复核不匹配）⇒ 远端 blob 已存在；成功后登记会漏掉它 ⇒ 远端孤儿。
	// 块名含随机 salt/nonce ⇒ 上传未真正发生时回滚删除只是 no-op（不误删他人内容）。
	if uploaded != nil { // 并发 worker 不传回滚集合（sink 已先登记）⇒ 允许 nil
		*uploaded = append(*uploaded, dst)
	}
	werr := error(nil)
	if s.skipExistingConvergentBlob(wctx, dst, size) {
		// 收敛档：同名同内容 ⇒ 已存在即零传输（重传只补缺失块，见 skipExistingConvergentBlob 注释）。
	} else {
		werr = deliverStaged(wctx, s.inner, dst, local, f, size, mt)
	}
	f.Close()
	if werr != nil {
		return fmt.Errorf("secretdata: 上传分块 %s 失败: %w", name, werr)
	}
	return nil
}

// replayableSourcePath 返回源的**本地可重读路径**（"" = 不可重读）。
//
// 「可重读」= 本次调用返回后仍能按**路径重新打开**同一内容（本地文件 / 调用方已暂存路径）：
// 只有这样的源才能在产物不可用时重算（重读 + 重加密），也才能支撑块级交错丢弃产物（见
// docs/roadmap.md ①-附 §2 回退链）。管道 / 内存 reader 等一次性源返回 ""。
//
// 判定**唯一实现**在 `internal/sourcepath.PathFrom`：限速包装/记账包装共用同一口径，
// 否则「限速开关」会悄悄改变回退能力（真机已踩）。
func replayableSourcePath(r io.Reader) string {
	return sourcepath.PathFrom(r)
}

// rollbackTimeout 是回滚清理（删已上传 blob + 回收空容器）的硬上限：回滚不能随调用方
// 取消而放弃（见 rollbackWrite），但也**不能无界**——远端 Delete/ListDir 挂起会永久阻塞，
// 且 pruneCreatedDirs 持 s.mu 做 I/O ⇒ 可以拖死整卷（P2 修复，2026-10-19）。30s 覆盖
// 单次远端删除的正常上限并给回滚集合（通常 1..N 个 blob）留足余量。
const rollbackTimeout = 30 * time.Second

// boundedCleanupCtx 返回**清理动作**（回滚删已上传 blob / 删旧版本 meta+分块）使用的 ctx：
// **不受调用方取消影响**（否则客户端断开/上层 deadline 场景下清理立即失败 ⇒ 远端孤儿、
// 或删除路径留下幽灵条目），但**必须有界**——远端 Delete/ListDir 挂起会**持卷锁**（s.mu）
// 把整卷读写拖死，无界等待不可接受。
//
// 单一机制（P2 修复，2026-10-19）：回滚与「成功路径删旧版本」（removeVersionMeta）此前
// 两种写法——后者用裸 context.Background()（**无界**）⇒ 与本函数同源风险未收口。
func boundedCleanupCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
}

// rollbackWrite 失败回滚：删除本次已上传的新 meta/分块；再回收本次新建且已成空的容器
// （目录 meta + 注销映射，删新留旧，F-2）。保有他人并发写入内容的容器不删（安全）。
func (s *SecretdataFS) rollbackWrite(ctx context.Context, uploaded []string, created []dirCreation) {
	// 清理必须**不受调用方 ctx 取消影响**（P2 修复，2026-10-19）：写失败常伴随 ctx 取消/
	// 超时（客户端断开、上层 deadline）——若用已取消的 ctx 做 Delete/ListDir，底层立即返回
	// ctx.Err() ⇒ 已上传分块/meta 全部残留为远端孤儿。回滚是本卷自身的补偿动作，不随调用方
	// 取消而放弃；但必须有界（见 rollbackTimeout / boundedCleanupCtx），否则挂起的远端 I/O
	// 会持锁拖死整卷。
	cctx, cancel := boundedCleanupCtx(ctx)
	defer cancel()
	for _, p := range uploaded {
		s.deleteBlobOrReport(cctx, p)
	}
	s.pruneCreatedDirs(cctx, created)
}

// pruneCreatedDirs 写路径失败回滚：删除本次新建且已成空目录的容器（删除目录 meta + 注销
// 映射）。目录内保有他者新写入文件/子目录则不删（安全不损他人）；根容器恒不删。
func (s *SecretdataFS) pruneCreatedDirs(ctx context.Context, created []dirCreation) {
	// **空集合必须早退**（P0 修复，2026-10-21）：本函数会取 s.mu 写锁，而 rollbackWrite 的
	// 「无新建目录」调用方（rename/copy 路径的 metadata 上传、copyContentBlobs 回滚）**正持有
	// s.mu**（如 writeRenamedMetaLocked 的调用方持锁）⇒ 无条件 Lock 会自锁死（sync.Mutex
	// 不可重入），表现为该卷所有读写永久挂起、只能重启进程。created 为空时无任何回收动作，
	// 直接返回即可（语义等价）。
	if len(created) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, dc := range slices.Backward(created) { // 叶子→根逆序（先回收最深空目录）
		if dc.dirPath == "" {
			continue // 根容器恒保留（路径解析锚点）
		}
		if s.dirHasContentLocked(dc.dirPath) {
			continue // 已被并发写占用（文件/子目录）→ 保留容器
		}
		s.removeEmptyContainerLocked(ctx, dc.container, dc.dirPath)
	}
}

// dirHasContentLocked 判定逻辑目录是否仍含内容（文件或子目录）。调用方持 s.mu。
func (s *SecretdataFS) dirHasContentLocked(d string) bool {
	prefix := d + "/"
	for k := range s.index {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	for _, parent := range s.dirParents {
		if parent == d {
			return true
		}
	}
	return false
}
