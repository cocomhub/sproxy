// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// storage_put_verify.go 承载**上传后校验**：存在性预检、block_list 对账、
// md5 收敛判定、权威 md5 续期与不可靠 md5 的尺寸校验。
package baidupcs

import (
	"context" //nolint:gosec // 百度网盘 API 需要 md5（秒传/ETag），非安全用途
	"errors"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

func (s *Storage) putCheckExisting(ctx context.Context, key, localMD5 string, attempt int) (*ObjectMeta, bool, error) {
	// **用精确列举做预检**（2026-11-08 实测 P7）：不调用可能**阻塞且不响应 ctx** 的库 `Meta`
	// （给不可中断的调用加 `context.WithTimeout` 实测无效：仍 90s 超时）；列举实测 0.33–0.38s 稳定。
	// 预检只是"省一次上传"的优化，**不是正确性依赖**；正确性由上传后 md5 复核保证（不放宽校验）。
	if err := ctx.Err(); err != nil {
		return nil, true, mapPCSError(err) // 调用方已取消 ⇒ 如实上报
	}
	if meta, ok := s.metaByExactList(ctx, key); ok && meta != nil {
		if md5Authoritative(meta.ETag, localMD5) {
			s.log.Info("put: 目标已存在且 ETag 与本地 md5 一致（列举判据），直接返回",
				"key", key, "attempt", attempt)
			return meta, false, nil // 秒传命中：内容一致，无需上传
		}
		return meta, true, nil // 已存在但 ETag 不一致（内容变/分片组合）：重传刷新 meta
	}
	return nil, true, nil // 列举未见（或列举失败）⇒ 直接上传
}

// putCheckAfterUpload 上传后的 ETag 复核（md5 刷新）：远端 ETag 与本地 md5 一致 →
// (meta, done=true) 完成；Stat 未见（瞬时最终一致性）→ (nil, false) 重试；Stat 错误
// fail-closed。返回 done=false 且 meta 非 nil = 复核不匹配（调用方重传）。
func (s *Storage) putCheckAfterUpload(ctx context.Context, key string, st *stagedUpload, attempt int) (*ObjectMeta, bool, error) {
	// **延迟校验**：调用方已声明随后用 `VerifyMany` 统一确认（`PutHints.DeferVerify`）。
	// 新目录树远端可见性延迟 5–10 分钟 ⇒ 即时复核必然拿不到 ETag；这里直接按「已上传」
	// 返回，正确性由调用方的批量校验 + 读路径解密校验 + 卷级巡检共同保证。
	if st != nil && st.deferVerify {
		return &ObjectMeta{Key: key, Size: st.size, ETag: st.md5}, true, nil
	}
	localMD5 := st.md5
	// **列举优先**（2026-11-08 实测 P7）：`Meta` 可能阻塞且不响应 ctx ⇒ 不得放在阻塞路径首位。
	// 列举含 md5（adapter.go:488-490）⇒ 仍可做 ETag==本地 md5 断言，**校验强度不变**。
	if m, ok := s.metaByExactList(ctx, key); ok && m != nil {
		return s.verifyAfterUpload(ctx, key, localMD5, m, st, attempt)
	}
	meta, statErr := s.Stat(ctx, key)
	if statErr != nil && errors.Is(statErr, ErrNotFound) {
		// 百度对刚上传的**大对象**有元数据可见性延迟（实测 4.6GB 文件可达数十秒）。此前
		// 仅 3 轮 attempt（退避 300ms/1.2s，总窗口 ~1.5s）必然超时 ⇒ 整文件重传仍失败。
		// 这里改为**在本次 attempt 内轮询等待**（指数退避，上限 statVisibleMaxWait），
		// 不消耗 attempt 的重传预算。
		var visible bool
		meta, visible = s.waitPutVisible(ctx, key)
		if !visible {
			s.log.Warn("上传后 Stat 等待超时仍不可见（交由上层重传）",
				"key", key, "attempt", attempt, "max_wait", s.statVisibleWaitOrDefault().String())
			return nil, false, nil
		}
		statErr = nil
	}
	if statErr != nil {
		return nil, false, mapPCSError(statErr)
	}
	return s.verifyAfterUpload(ctx, key, localMD5, meta, st, attempt)
}

// verifyAfterUpload 是上传后的 **md5/ETag 复核**（语义与原 putCheckAfterUpload 完全一致；
// 抽出以便"列举命中"与"可见性等待命中"两条入口共用——**校验强度保持不变**）。
// afterUploadByBlockList 用远端 `block_list` 与本地分块 md5 **逐块对账**（§7.8.5）。
//
// 返回 (done, decided)：
//   - decided=true & done=true   ⇒ 内容已确认在云端（视为上传成功）；
//   - decided=true & done=false  ⇒ **已判定不一致** ⇒ 调用方应重传，不得再做弱判据兜底；
//   - decided=false              ⇒ **不可判定**（无 block_list / 长度不符 / 含非法值）
//     ⇒ 必须回落既有弱判据 —— **绝不可把“不可判定”当成通过**。
//
// 注意：`meta.BlockList` 仅库 `FilesDirectoriesMeta` 路径有值（binary/列举路径为空）
// ⇒ 空列表时恒返回 (false,false)，**行为与接入前完全一致**（零回归）。
func (s *Storage) afterUploadByBlockList(ctx context.Context, key string, meta *ObjectMeta, st *stagedUpload) (done, decided bool) {
	if meta == nil || st == nil {
		return false, false
	}
	remoteBlocks := meta.BlockList
	if len(remoteBlocks) == 0 {
		// 生产为 binary 优先，而 CLI `meta` **不含 block_list** ⇒ 此处按需从**库**取一次
		// （`blockListOf` 会沿 binary→库兜底下探）。仅出现在退化分支，不增加快路径开销。
		remoteBlocks = s.fetchBlockList(ctx, key)
	}
	equal, decidable := reconcileBlockList(remoteBlocks, st.blockMD5s)
	if !decidable {
		return false, false
	}
	if equal {
		s.log.Info("上传后 block_list 逐块一致（内容已在云端）",
			"key", key, "blocks", len(remoteBlocks))
		// **抽样读回（P0-1 缓解）**：block_list 是**远端声明**，理论上可能过期/缓存 ⇒ 对于
		// **无法用 md5 自证**的情形（md5 未权威），额外读回第 0 块比对本地分块 md5。
		// 仅在此时采样 ⇒ 快路径（md5 已权威）零成本。
		if !md5Converged(meta, st) {
			if ok, decidable := s.sampleReadback(ctx, key, st); decidable && !ok {
				return false, true // 抽样不一致 ⇒ 已判定需重传
			}
			// ★ 内容一致但**远端 md5 未权威**（百度分片上传后标「(可能不正确)」）：
			// 必须**保留本地副本 + 上报待复查**（`finishStaged` → `ReportBlobMD5Pending`
			// → issues `blob_md5_unconverged`），由后台「连续上传 2 次」触发秒传刷新使 md5 变权威。
			// **不得**只因为"内容看起来对"就当作上传完成——否则 md5 永远停在不可信状态
			// （实测：267 个 blob、291 条事项 attempts=0；用户明确要求「必须一致才算完成」）。
			// `markReconcileIfNeeded` 内部对已收敛者 no-op ⇒ 零回归。
			s.markReconcileIfNeeded(key, meta, st)
		}
		return true, true
	}
	s.log.Warn("上传后 block_list 逐块不一致（重传）",
		"key", key, "remote_blocks", len(remoteBlocks), "local_blocks", len(st.blockMD5s))
	return false, true
}

// md5Converged 判断远端 md5 是否**已权威**（可据以清理保留副本）：
// 非「可能不正确」标注 **且** ETag 与本地整文件 md5 相等。
func md5Converged(meta *ObjectMeta, st *stagedUpload) bool {
	return meta != nil && st != nil && !meta.MD5Unreliable && md5Authoritative(meta.ETag, st.md5)
}

// markReconcileIfNeeded 在「内容已确认在云端（block_list 逐块对账通过）**但**远端 md5 仍未权威」时
// 标记**保留本地副本**（由 `Put` 侧 `finishStaged` 移入 pending 目录并上报事项，供后续
// 「连续上传 2 次 + 复查」收敛 md5）。
//
// 为什么必须在这里标记（实测踩到，2026-11-13）：block_list 对账命中时会**提前 return**，
// 若不在该分支标记，就永远走不到"md5 非权威"那段 ⇒ 副本被删 ⇒ **重试任务无源可传**（功能空转）。
//
// 语义对齐（用户明示）：`block_list` 一致 ⇒ **对客户端即成功**；但 sproxy **内部**仍需
// md5 权威才清理自己的副本 ⇒ 两条判据分层，互不阻塞。
func (s *Storage) markReconcileIfNeeded(key string, meta *ObjectMeta, st *stagedUpload) {
	if st == nil || md5Converged(meta, st) {
		return
	}
	st.retainForReconcile = true
	// **Warn**（2026-12-01 用户要求）：这是「上传已完成但未达到一致」的中间状态，必须显眼可查。
	s.log.Warn("上传已完成但远端 md5 未权威（未达到一致）⇒ 保留本地副本 + 登记待复查，将由后台重试收敛",
		"key", key, "remote_md5", meta.ETag, "md5_unreliable", meta != nil && meta.MD5Unreliable)
}

func (s *Storage) verifyAfterUpload(ctx context.Context, key, localMD5 string,
	meta *ObjectMeta, st *stagedUpload, attempt int) (*ObjectMeta, bool, error) {
	if meta.MD5Unreliable {
		return s.checkAfterUploadUnreliableMD5(ctx, key, st, meta, attempt)
	}
	// **ETag 未提供**（百度新目录树的一致性延迟，实测 2026-11-04：`ls` 立即可见但 `meta`
	// 报 31066 达 5-10 分钟 ⇒ ETag 拿不到）：退化为 **size 校验**，理由与 MD5Unreliable 同源——
	// 「无校验能力 ≠ 接受任意内容」，且 secretdata 的块名含内容哈希 + AES-GCM tag 在读取时
	// 仍会 fail-closed，上传后复核是额外防线而非唯一防线。ETag 一旦可用仍走严格相等。
	if meta.ETag == "" {
		// **0 字节文件**见 verifyZeroByteAfterUpload（单独成函数控复杂度）。
		if st.size == 0 {
			return s.verifyZeroByteAfterUpload(key, meta, attempt)
		}
		// ★ 先用**远端 block_list 逐块对账**（§7.8.5 实测：与本地 4 MiB 分块同构、**T+0 可用**）
		// 替代“size 容差”这一弱判据；仅当**不可判定**（无 block_list/长度不符/非法值）才回落。
		// 性能：快路径（ETag 相等）不受影响；本分支原本在多轮失败后会走**整文件重传**
		// ⇒ 对账命中反而**减少重传**。
		if done, decided := s.afterUploadByBlockList(ctx, key, meta, st); decided {
			if done {
				// 内容已确认在云端 ⇒ 对客户端成功；但若 md5 尚未权威 ⇒ **保留副本待复查**
				// （分片上传的 md5 由百度在异步刷新；此刻删副本会让重试无源可传）。
				s.markReconcileIfNeeded(key, meta, st)
			}
			return meta, done, nil
		}
		// 列举（`ls`）返回的 size 对大文件是**近似值**（实测 87.3MiB 文件差 312B：want=91593425
		// got=91593113）⇒ 不能要求精确相等，改用**相对容差**（max(4KiB, 0.1%)）判定「同一个
		// 对象且大小量级一致」。内容完整性仍由 secretdata 的块名（内容哈希）+ AES-GCM tag 在
		// 读取时保证；上传后复核是额外防线。
		if st.size > 0 && sizeNear(st.size, meta.Size, meta.SizeSlack) {
			s.log.Warn("上传后远端 ETag 暂不可用（新目录一致性延迟），按列举 size 容差通过",
				"key", key, "want_size", st.size, "got_size", meta.Size, "attempt", attempt)
			return meta, true, nil
		}
		s.log.Warn("上传后远端 ETag 不可用且 size 超出容差（重传）",
			"key", key, "want_size", st.size, "got_size", meta.Size, "attempt", attempt)
		return meta, false, nil
	}
	if md5Authoritative(meta.ETag, localMD5) {
		return meta, true, nil
	}
	s.log.Warn("上传后 ETag 与本地 md5 不一致（重传刷新 meta）",
		"key", key, "local_md5", localMD5, "remote_etag", meta.ETag, "attempt", attempt)
	return meta, false, nil
}

// checkAfterUploadUnreliableMD5 处理「远端 md5 **非权威**」的上传后复核（抽 helper，
// 2026-10-19：避免 putCheckAfterUpload 认知复杂度超 gocognit 门禁）：
//   - 先经 **rapidupload 刷新**（秒传命中会把远端 md5 刷为权威整文件 md5）；
//   - 刷新后**权威** ⇒ 做 ETag 相等断言（不等 ⇒ 返回 ok=false 让上层重传刷新 meta）；
//   - 仍**非权威** ⇒ 按「无校验能力 ≠ 接受任意内容」以 **size** 兜底（见 verifyUnreliableMD5Size）。
func (s *Storage) checkAfterUploadUnreliableMD5(ctx context.Context, key string, st *stagedUpload, meta *ObjectMeta, attempt int) (*ObjectMeta, bool, error) {
	if renewed, rok := s.renewAuthoritativeMD5(ctx, key, st, attempt); rok {
		meta = renewed
	}
	// ★ 主判据：**远端 block_list 逐块对账**（§7.8.5：与本地 4 MiB 分块同构、**T+0 可用**），
	// **不依赖**远端 md5 字段是否权威。已判定即返回；**不可判定**（binary/列举路径 BlockList 恒空）
	// ⇒ 回落下方既有逻辑 ⇒ **零回归**。
	if done, decided := s.afterUploadByBlockList(ctx, key, meta, st); decided {
		return meta, done, nil
	}
	if !meta.MD5Unreliable {
		if md5Authoritative(meta.ETag, st.md5) {
			return meta, true, nil
		}
		s.log.Warn("上传后 ETag 与本地 md5 不一致（rapidupload 刷新后仍不同，重传刷新 meta）",
			"key", key, "local_md5", st.md5, "remote_etag", meta.ETag, "attempt", attempt)
		return meta, false, nil
	}
	// ★ 该状态（内容一致/已上传，但远端 md5 仍非权威）**需要保留本地副本**以便后续
	// 「连续上传 2 次 + 复查」收敛 md5 —— 置位后由 `Put` 侧的 `finishStaged` 负责移入
	// pending 目录并上报事项（不在此处删除）。判据与 block_list 命中分支**同源**
	// （`markReconcileIfNeeded`），避免两处漂移。
	s.markReconcileIfNeeded(key, meta, st)
	s.log.Warn("远端 md5 非权威（rapidupload 刷新后仍非权威），md5 复核跳过；已标记保留本地副本待复查",
		"key", key, "remote_etag", meta.ETag, "attempt", attempt)
	if verr := s.verifyUnreliableMD5Size(key, st, meta, attempt); verr != nil {
		if errors.Is(verr, errSizeMismatchRetry) {
			s.log.Warn("上传后远端 size 与本地不一致（md5 非权威）⇒ 交有界重试复核",
				"key", key, "local_size", st.size, "remote_size", meta.Size, "attempt", attempt)
			return meta, false, nil // ok=false ⇒ putRetryLoop 下一轮（退避 + rapidupload 刷新）
		}
		return nil, false, verr
	}
	return meta, true, nil
}

// verifyUnreliableMD5Size 在远端 md5 **非权威**（无校验能力）时按 **size** 兜底校验：
// 远端未给出大小（Size<=0）⇒ 仅**显式告警**并接受（无法校验，不改行为）；给出且与本地不符
// ⇒ **fail-closed 拒绝**（写少/写坏不得被静默接受，P2 修复 2026-10-19）。
func (s *Storage) verifyUnreliableMD5Size(key string, st *stagedUpload, meta *ObjectMeta, attempt int) error {
	if st.size > 0 && meta.Size <= 0 {
		s.log.Warn("上传后远端未给出 size（md5 非权威 ⇒ 本对象 size 未校验，仅告警接受）",
			"key", key, "local_size", st.size, "remote_etag", meta.ETag, "attempt", attempt)
		return nil
	}
	// size 不符 ⇒ **不**直接致命失败，而是返回 ok=false 走 putRetryLoop 的**有界重试**
	// （P2 修复，2026-10-19）：上传后存在最终一致窗口，窗口内远端可能先报未刷新的元数据；
	// 直接 fail-closed 会误判合法上传（且绕过既有退避重试）。重试耗尽仍不符 ⇒ putRetryLoop
	// 返回 ErrTransient（**仍然 fail-closed，绝不静默接受错误内容**）。
	if meta.Size > 0 && !sizeMatches(st.size, meta) {
		return errSizeMismatchRetry
	}
	return nil
}

// errSizeMismatchRetry 是「远端 size 与本地不符」的内部信号（**不**外泄为致命错误）：由
// checkAfterUploadUnreliableMD5 转为 (meta, ok=false) 交给 putRetryLoop 有界重试。
var errSizeMismatchRetry = errors.New("baidupcs: 上传后远端 size 与本地不一致（待重试复核）")

// rapidUploaderOf 返回本 Storage 的秒传能力适配器：适配器**直接实现**优先；binaryAdapter
// （生产默认装配）时**透传 Fallback 的库秒传能力**（与 metadata() 同构）。无能力返回 (nil,false)。
// 抽成单一入口（2026-10-19 P2 修复）：此前 refreshByRapidUpload 与 renewAuthoritativeMD5
// 各自实现——后者**漏了 Fallback 透传** ⇒ 默认装配下「远端 md5 非权威」时永远刷不出权威 md5，
// 只能按 size/存在性接受。
func (s *Storage) rapidUploaderOf() (rapidUploader, bool) {
	if ru, ok := s.adapter.(rapidUploader); ok {
		return ru, true
	}
	if ba, ok := s.adapter.(*binaryAdapter); ok && ba.cfg.Fallback != nil {
		if ru, ok := ba.cfg.Fallback.(rapidUploader); ok {
			return ru, true
		}
	}
	return nil, false
}

// renewAuthoritativeMD5 在远端 md5 非权威时经 rapidupload 刷新远端元数据（秒传命中会把
// md5 写为权威整文件 md5，M4 实测）；返回刷新后的 meta（ok=true）或 (nil,false)
// （无秒传能力/刷新失败/Stat 不可见——调用方按原语义接受并告警）。
func (s *Storage) renewAuthoritativeMD5(ctx context.Context, key string, st *stagedUpload, attempt int) (*ObjectMeta, bool) {
	ru, ok := s.rapidUploaderOf()
	if !ok || st == nil || len(st.blockMD5s) == 0 {
		return nil, false // 无秒传能力（binary-only 无库兜底）：无法刷新
	}
	// P1 修复（2026-10-19）：rapidupload 的第二个参数是 **remote 路径**（含 root 前缀 +
	// 前导 `/`，见 adapter.go RapidUpload 契约与同文件 refreshByRapidUpload 传 remote），
	// 此前误传裸 key ⇒ 生产 `key != remote`（remotePath 会加前缀）时刷新打到错误路径，
	// 秒传刷新实际不生效。
	remote, rerr := s.remotePath(key)
	if rerr != nil {
		s.log.Warn("远端 md5 非权威：rapidupload 刷新路径解析失败（按 size/存在性接受）",
			"key", key, "attempt", attempt, "error", rerr)
		return nil, false
	}
	if _, err := ru.RapidUpload(ctx, remote, st); err != nil {
		s.log.Warn("远端 md5 非权威：rapidupload 刷新失败（按 size/存在性接受）",
			"key", key, "attempt", attempt, "error", err)
		return nil, false
	}
	m, serr := s.Stat(ctx, key)
	if serr != nil || m == nil {
		return nil, false
	}
	return m, true
}

// stageUpload 把上传流落本地临时文件并计算 md5/sliceMD5/crc32/分块 md5 列表（上传前
// 一次性完成）——供 Upload 与 ETag 复核，以及 rapidupload 秒传刷新（内容已在网盘时秒传
// 命中 → 远端 md5 刷新为权威整文件 md5，M4 实测：分片上传后 md5 为片组合/服务端"可能
// 不正确"，仅秒传刷新或小文件单传得到权威 md5）。
// C-C1 修复：分块 md5 列表（blockMD5s）——百度秒传索引按**块 md5 列表**匹配（非整文件
// md5），>4MB 文件用整文件 md5 秒传恒 miss。blockMD5s 按上传分块大小（4MB）从 tmp 读回
// 计算，供 RapidUpload 完整版（blockListMD5 参数）命中秒传。
type stagedUpload struct {
	tmpPath string
	// retainForReconcile 由上传后校验置位：表示「内容已确认在云端（block_list 逐块对账通过）
	// 但远端 md5 仍未权威」⇒ **不得删除本地副本**（后续"连续上传 2 次 + 复查"的重传源），
	// 由 `finishStaged` 移入 pending 目录并上报事项（见 KindBlobMD5Unconverged）。
	retainForReconcile bool
	md5                string   // 整文件 md5（ETag 复核基准）
	sliceMD5           string   // 前 256KB md5（rapidupload 秒传参数）
	crc32              string   // 整文件 CRC32 IEEE（rapidupload 秒传参数）
	size               int64    // 文件大小（rapidupload length 参数）
	blockMD5s          []string // 按 uploadBlockSize 分块的 md5 列表（秒传 blockListMD5 参数，C-C1）
	// deferVerify 来自 `PutHints.DeferVerify`：**跳过上传后的即时 ETag/Stat 复核**。
	// 此前该 hint 只在「暂存路径 + PutDeferred」组合下生效（`putDeferredIfRequested` 双断言），
	// 内存直传即使设了也不生效 ⇒ 静默退化为即时复核（新目录树必然 `远端 ETag=` 空 ⇒ 500）。
	// 现直接在复核点判定：调用方**必须**随后 `VerifyMany` 统一校验（契约见 PutHints 注释）。
	deferVerify bool
}

// uploadBlockSize 是分片上传的块大小（与 multiupload.go 的 MultiUploader BlockSize
// 4MiB 对齐——秒传 block 列表须与上传块一致才能命中索引）。
const uploadBlockSize = 4 * 1024 * 1024

// 编译期断言：上传分块大小必须等于 `syncpkg.BlockMD5Size`（`VerifyItem.BlockMD5s` 的对账分块）
// ——否则生产方按 BlockMD5Size 切出的本地分块列表与远端 `block_list` 不同构，逐块对账会全量不等
// 或不可判定（假失败/空转）。比值必须为 1 ⇒ 索引 0 合法；不等则编译报错。
var _ = [1]struct{}{}[uploadBlockSize/syncpkg.BlockMD5Size-1]

// md5ReliableMaxSize 是「远端 `md5` 字段可作为**通过判据**」的对象大小上限（= BlockMD5Size）。
// 百度对 ≥4 MiB 的分片上传，`md5` 字段是分片组合值或标注「可能不正确」⇒ 不得据以判定一致。
const md5ReliableMaxSize = int64(syncpkg.BlockMD5Size)

// verifyZeroByteAfterUpload 是 0 字节文件的上传后复核兜底：
// 专用空文件创建链路（empty_file.go，2026-12-19）的远端 meta 正常返回 ETag=空内容 MD5，
// 走上方 md5 相等分支；若某些元信息路径缺 ETag（空对象无 ETag/block_list），
// 「size 容差」分支因 `size > 0` 不成立会被跳过 ⇒ 需此处按空文件唯一确定的语义判定：
// 远端大小 0 即一致，非 0 才是真不一致。
func (s *Storage) verifyZeroByteAfterUpload(key string, meta *ObjectMeta, attempt int) (*ObjectMeta, bool, error) {
	if meta.Size == 0 {
		return meta, true, nil
	}
	s.log.Warn("上传后远端对象大小非 0（空文件上传不一致，重传）",
		"key", key, "got_size", meta.Size, "attempt", attempt)
	return meta, false, nil
}
