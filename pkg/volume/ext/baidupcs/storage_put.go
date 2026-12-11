// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// storage_put.go 承载 **Put 主链**：Put/PutFromStagedPath 入口、暂存准备、
// 重试循环与单次 attempt、秒传刷新与阶段日志。
package baidupcs

import (
	"context"
	"crypto/md5" //nolint:gosec // 百度网盘 API 需要 md5（秒传/ETag），非安全用途
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// Put 上传内容到网盘（本地临时文件 + adapter.Upload + **ETag md5 复核有界重试**）。
//
// **用户裁定 2026-10-07 + 参考 cocom**：必须**重复上传直到云端原生 meta MD5 与本地
// 一致**——每次上传后 Stat 复核远端 ETag（= 百度原生文件 MD5）与本地 md5，不一致
// 重传刷新 meta，≤maxPutAttempts 次超限才 ErrTransient（绝不静默放行未验证内容）。
// 对齐 cocom 循环结构：**每轮先 Stat**——远端已存在且 ETag 与本地 md5 一致（内容未
// 变/秒传命中）直接返回（零额外上传）；否则上传 → 再 Stat 复核。
func (s *Storage) Put(ctx context.Context, key string, r io.Reader) (*ObjectMeta, error) {
	stageStart := time.Now()
	st, err := s.stageUpload(ctx, r, key)
	s.logPhase(ctx, "stage", key, stageStart, err)
	if err != nil {
		return nil, err
	}
	// 条件清理：默认删除独立临时子目录（含 tmp 文件）；若上传后校验判定
	// 「block_list 一致但 md5 未权威」（`st.retainForReconcile`），则**保留副本**
	// 并移入 pending 目录 + 上报事项（重传源；md5 收敛后由重试任务清理）。
	meta, perr := s.putStaged(ctx, key, st)
	s.finishStaged(key, st)
	return meta, perr
}

// PutHints 是 baidupcs **后端特化**的上传提示（PutFromStagedPath 可选参数，2026-10-21）。
// 字段全是百度 API 参数（ETag 复核基准 md5 / rapidupload 秒传 sliceMD5+crc32+blockMD5s）。
// 通用跨后端提示见 `pkg/sync.UploadHints`（本类型是其后端 adapter 映射目标；
// baidupcs 不直接消费 UploadHints 的 sha256/mtime 等非协议字段）。
//
// **「首次计算一次」契约**（用户 2026-10-21）：调用方可能只给部分字段（如只有 md5 无块列表）
// 或全空——后端**不得**拒绝或重复整块重算：stageUpload 结构自建时**首次读一遍内容**补齐缺失
// 字段，此后重试/刷新/复核复用该结构。调用方提供的字段（源头值）优先级最高，只补空。
type PutHints struct {
	// Md5 是整文件 md5（hex）。非空时跳过整块 md5 扫描（校验/秒传基准）。
	Md5 string
	// Crc32 是整文件 CRC32 IEEE（**十进制字符串**，rapidupload 秒传参数；空 = 自算）。
	Crc32 string
	// Size 是文件字节数（<=0 = 未知，按 Stat 实测）。
	Size int64
	// SliceMD5 是前 256KB md5（rapidupload 分片参数；空 = 后端读回补齐）。
	SliceMD5 string
	// BlockMD5s 是按 uploadBlockSize 分块的 md5 列表（rapidupload blockList 参数；
	// 空 = 后端读回补齐）。**必补**：远端 md5 非权威时的秒传刷新依赖它（红线，2026-10-21）。
	BlockMD5s []string
	// RandomBlob 标记「内容是本次新建、随机且不可重用」（secretdata 单块密文含随机
	// salt/nonce）——**仅**用于跳过 pre-Stat（首轮存在性检查）。
	// **绝不跳过上传后的 md5 刷新/复核**（用户裁定 2026-10-21：必须按 md5 刷新成功保证
	// 文件一致性，即使内容随机新建也要确保远端 meta 为权威整文件 md5）。
	RandomBlob bool
	// DeferVerify 表示**跳过上传后的即时 ETag/Stat 复核**（批量延迟校验路径，
	// 2026-11-04 用户设计）：新目录树的 Stat 延迟 5–10 分钟，逐块复核必然超时；
	// 调用方承诺在全部写完后用 VerifyMany 统一校验（此时索引已建立）。
	// **不改变**内容一致性红线：调用方必须真的校验（VerifyMany），否则等于放弃校验。
	DeferVerify bool
}

// PutFromStagedPath 把**调用方已暂存**的本地文件上传为 key（本地 staging 路径复用：
// 不再拷第二份——本地峰值 1×size，与 staging 配额 1× 预留口径一致）。
// 契约：**只读** stagedPath（不移动/不删除；生命周期由调用方负责）。
// size<=0 = 未知，按 Stat 实测。hints 可空（nil = 全自算，现状行为）。
func (s *Storage) PutFromStagedPath(ctx context.Context, key, stagedPath string, size int64, hints *PutHints) (*ObjectMeta, error) {
	prepared, cleanup, perr := s.prepareStagedForAdapter(stagedPath, key)
	if perr != nil {
		return nil, perr
	}
	defer cleanup()
	st, err := s.stageUploadFromPath(ctx, prepared, key, size, hints)
	if err != nil {
		return nil, err
	}
	st.tmpPath = prepared
	// 前置秒传命中检查（P1）：真正随机新建的 blob（块名含随机 salt）秒传命中率理论为
	// 0，首轮 putCheckExisting 的 Stat 纯属浪费一次 API 往返——带 RandomBlob 时跳过。
	if hints != nil && hints.RandomBlob {
		return s.putStagedSkipPreCheck(ctx, key, st)
	}
	return s.putStaged(ctx, key, st)
}

// putStagedSkipPreCheck 与 putStaged 同构但**跳过首轮 pre-Stat**（RandomBlob：内容随机
// 新建，不可能秒传命中）：直接上传 → Stat 复核。省每次上传 1 次 API 往返。
func (s *Storage) putStagedSkipPreCheck(ctx context.Context, key string, st *stagedUpload) (*ObjectMeta, error) {
	remote, err := s.remotePath(key)
	if err != nil {
		return nil, err
	}
	meta, done, werr := s.putAttemptSkipPreCheck(ctx, key, remote, st, 1)
	if werr != nil {
		return nil, werr
	}
	if done {
		s.invalidateDlink(key) // 覆盖写同名旧对象 ⇒ 失效旧直链（同上）
		return meta, nil
	}
	// 上传后复核不一致/未见 → 走既有有界重试（后续轮仍带 pre-Stat 自愈）。
	return s.putRetryLoopFrom(ctx, key, remote, st, 2)
}

// putAttemptSkipPreCheck 与 putAttempt 同构但**跳过 putCheckExisting（pre-Stat）**：
// RandomBlob 内容不可能在远端已存在，pre-Stat 无意义。直接 adapter.Upload + 复核。
func (s *Storage) putAttemptSkipPreCheck(ctx context.Context, key, remote string, st *stagedUpload, attempt int) (*ObjectMeta, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, mapPCSError(err)
	}
	if upErr := s.adapter.Upload(ctx, st.tmpPath, remote, true); upErr != nil {
		return nil, false, mapPCSError(upErr)
	}
	meta, done, werr := s.putCheckAfterUpload(ctx, key, st, attempt)
	if werr != nil {
		return nil, false, werr
	}
	return meta, done, nil
}

// putRetryLoopFrom 从指定 attempt 继续有界重试（putStagedSkipPreCheck 的后段复用）。
func (s *Storage) putRetryLoopFrom(ctx context.Context, key, remote string, st *stagedUpload, from int) (*ObjectMeta, error) {
	lastRemoteETag := ""
	for attempt := from; attempt <= maxPutAttempts; attempt++ {
		if err := s.backoffBeforeRetry(ctx, attempt); err != nil {
			return nil, err
		}
		meta, remoteETag, err := s.putAttempt(ctx, key, remote, st, attempt)
		if err != nil {
			return nil, err
		}
		if meta != nil {
			s.invalidateDlink(key) // 覆盖写同名旧对象 ⇒ 失效旧直链（同上）
			return meta, nil
		}
		if remoteETag != "" {
			lastRemoteETag = remoteETag
		}
	}
	return nil, fmt.Errorf("%w: 上传后内容复核不匹配超过 %d 次（本地 md5=%s，远端 ETag=%s）", ErrTransient, maxPutAttempts, st.md5, lastRemoteETag)
}

// stageUploadFromPath 从**已存在的本地文件**构造 stagedUpload（单遍读该文件算
// md5/crc32，再读回算 sliceMD5/分块 md5 列表）——不新建副本。
// hints 非 nil 时复用其预计算的 md5/size（跳过整块重读），仅 sliceMD5/分块列表缺失时
// 按需读回补齐（兼容调用方只算了整文件 md5 的情况）。
func (s *Storage) stageUploadFromPath(ctx context.Context, path, key string, size int64, hints *PutHints) (*stagedUpload, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapPCSError(err)
	}
	// **0 字节不支持**（2026-12-11 真机）：百度上传 0 字节对象后**不会创建/不可见**
	// ⇒ 复核阶段等可见性超时 → 重传 3 次 → 500「保存文件失败」（用户/运维无从判断）。
	// 明确按「卷能力边界」上报（上层映射 400），与 secretdata 一致。
	if size == 0 {
		return nil, fmt.Errorf("baidupcs: 不支持 0 字节文件（百度网盘不创建空对象）: %w", syncpkg.ErrUnsupported)
	}
	// P1：有预计算 md5/size → 跳过整块重读（secretdata 交错路径每块上传顺带累计）。
	if hints != nil && hints.Md5 != "" && hints.Size > 0 {
		return s.stageUploadFromHints(path, hints)
	}
	st, err := s.stageUploadScan(ctx, path, size)
	if err != nil {
		return nil, err
	}
	// **块列表必须算**（用户裁定 2026-10-21）：远端 md5 非权威（MD5Unreliable）时
	// renewAuthoritativeMD5 依赖 len(st.blockMD5s)>0 才能 rapidupload 刷新；RandomBlob
	// 若跳过读回 ⇒ 刷新被跳过 ⇒ 文件一致性红线被架空（复现用例抓到）。
	if ferr := s.fillStagedLists(st); ferr != nil {
		return nil, ferr
	}
	return st, nil
}

// stageUploadFromHints 用调用方预计算 md5/size 构造 stagedUpload（不重读块文件）。
func (s *Storage) stageUploadFromHints(path string, hints *PutHints) (*stagedUpload, error) {
	st := &stagedUpload{tmpPath: path, md5: hints.Md5, crc32: hints.Crc32, size: hints.Size,
		sliceMD5: hints.SliceMD5, blockMD5s: hints.BlockMD5s, deferVerify: hints.DeferVerify}
	// **块列表必须算**（用户裁定 2026-10-21）：秒传刷新（MD5Unreliable 路径）依赖
	// blockMD5s>0；调用方未提供时必补读——RandomBlob 也不例外（否则刷新被架空，红线违反）。
	if hints.SliceMD5 == "" || len(hints.BlockMD5s) == 0 {
		if ferr := s.fillStagedLists(st); ferr != nil {
			return nil, ferr
		}
	}
	return st, nil
}

// stageUploadScan 单遍读文件算 md5/crc32。ctx 全程透传：调用方取消/超时即中断（不白扫整块）。
func (s *Storage) stageUploadScan(ctx context.Context, path string, size int64) (*stagedUpload, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	md5h := md5.New() //nolint:gosec // 百度 API 需要 md5（秒传/ETag），非安全用途
	crc := crc32.NewIEEE()
	actual, copyErr := copyCtx(ctx, io.MultiWriter(md5h, crc), f)
	if copyErr != nil {
		return nil, copyErr
	}
	if size > 0 && actual != size {
		s.log.Warn("staging 复用：声明大小与实测不一致，按实测继续",
			"declared", size, "actual", actual, "path", path)
	}
	return &stagedUpload{
		tmpPath: path,
		md5:     hex.EncodeToString(md5h.Sum(nil)),
		crc32:   strconv.FormatUint(uint64(crc.Sum32()), 10),
		size:    actual,
	}, nil
}

// prepareStagedForAdapter 保证交给 adapter 的本地文件 basename == 目标 basename：
// CLI 适配器（BaiduPCS-Go upload <local> <remoteDir>）按**本地 basename** 决定保存名，
// 复用调用方暂存路径（basename 随机，如 `staging-123456`）会保存成错误文件名 → Stat 恒
// NotFound → 复核失败。basename 已一致 → 原路径直用；否则**硬链接**（零字节拷贝，峰值
// 仍 1×）到临时子目录的正确命名；链接不可用（跨卷/不支持）→ 回落拷贝（此时才 2×，且仅
// 限 CLI 场景）。返回的 cleanup 只清理 link 子目录，**绝不删调用方文件**。
func (s *Storage) prepareStagedForAdapter(stagedPath, key string) (string, func(), error) {
	wantBase := filepath.Base(key)
	if filepath.Base(stagedPath) == wantBase {
		return stagedPath, func() {}, nil
	}
	sub, mkErr := os.MkdirTemp(s.temp, "link-*")
	if mkErr != nil {
		return "", nil, mkErr
	}
	cleanup := func() { os.RemoveAll(sub) }
	linked := filepath.Join(sub, wantBase)
	if linkErr := os.Link(stagedPath, linked); linkErr == nil {
		return linked, cleanup, nil
	}
	// 跨卷/文件系统不支持硬链接：回落拷贝（保持可用性；本地峰值此时为 2×）。
	src, oerr := os.Open(stagedPath)
	if oerr != nil {
		cleanup()
		return "", nil, oerr
	}
	defer src.Close()
	dst, cerr := os.OpenFile(linked, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if cerr != nil {
		cleanup()
		return "", nil, cerr
	}
	if _, copyErr := io.Copy(dst, src); copyErr != nil {
		_ = dst.Close()
		cleanup()
		return "", nil, copyErr
	}
	if closeErr := dst.Close(); closeErr != nil {
		cleanup()
		return "", nil, closeErr
	}
	s.log.Warn("staging 复用：跨卷无法硬链接，回落拷贝（本地峰值 2×）",
		"staged", stagedPath, "target", wantBase)
	return linked, cleanup, nil
}

// putStaged 远端路径解析 + 有界重试主循环（Put 与 PutFromStagedPath 共用）。
func (s *Storage) putStaged(ctx context.Context, key string, st *stagedUpload) (*ObjectMeta, error) {
	remote, err := s.remotePath(key)
	if err != nil {
		return nil, err
	}
	return s.putRetryLoop(ctx, key, remote, st)
}

// putRetryLoop 有界重试主循环（cocom 对齐）：每轮先 Stat（秒传命中直接返回）→ 未命中
// 上传 → Stat 复核 ETag 与本地 md5（md5 刷新），不匹配重传；超限 ErrTransient（内容
// 即使正确也强制验证，绝不静默放行未验证内容）。
// M4：轮间指数退避（300ms/1.2s）——百度上传后 Stat 有最终一致性窗口，立即重传
// 大概率仍未见/仍片组合 md5，白白整文件重传；退避让秒传索引/meta 刷新落定再复核。
func (s *Storage) putRetryLoop(ctx context.Context, key, remote string, st *stagedUpload) (*ObjectMeta, error) {
	lastRemoteETag := ""
	for attempt := 1; attempt <= maxPutAttempts; attempt++ {
		if attempt > 1 {
			if err := s.backoffBeforeRetry(ctx, attempt); err != nil {
				return nil, err
			}
		}
		meta, remoteETag, err := s.putAttempt(ctx, key, remote, st, attempt)
		if err != nil {
			return nil, err
		}
		if meta != nil {
			// **上传成功即失效目标直链**（2026-10-27，与 S1 的 Delete/Move 同口径）：上传可能
			// 覆盖同名旧对象（内容已变）⇒ 旧直链 URL 指向旧 fs_id（百度签名绑定 path+fs_id）
			// ⇒ 缓存命中旧对象。失效后下次取用按新对象重签（正确性优先；秒传命中时内容未变，
			// 失效仅多一次签发往返，无害）。
			s.invalidateDlink(key)
			return meta, nil // 秒传命中 / ETag 复核一致 / readback 内容一致
		}
		if remoteETag != "" {
			lastRemoteETag = remoteETag
		}
	}
	return nil, fmt.Errorf("%w: 上传后内容复核不匹配超过 %d 次（本地 md5=%s，远端 ETag=%s）", ErrTransient, maxPutAttempts, st.md5, lastRemoteETag)
}

// backoffBeforeRetry 轮间指数退避：attempt 2 → 300ms，attempt 3 → 1.2s（maxPutAttempts=3
// 无第 4 轮）。让百度最终一致性窗口（上传后 Stat 暂不可见/分片 md5 未刷新）落定，
// 避免无谓整文件重传。
// D-M2 修复：ctx 取消返回原样 context.Canceled（不清洗成 ErrTransient——上层 transfer
// 层按 ctx 取消识别为任务中止，而非目标卷异常）。
func (s *Storage) backoffBeforeRetry(ctx context.Context, attempt int) error {
	delay := time.Duration(300) * time.Millisecond
	if attempt >= 3 {
		delay = time.Duration(300*(1<<(attempt-1))) * time.Millisecond // 2^2=1.2s 起
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// putAttempt 单轮上传尝试：存在性检查 → 上传 → ETag 复核 → 不匹配则 rapidupload 秒传
// 刷新（M4 实测：分片上传后远端 md5 是片组合/服务端"可能不正确"，仅 rapidupload 命中
// 或小文件单传得到权威整文件 md5）→ 严格复核一致才成功（cocom 行为：必须一致才算上传
// 成功，绝不 readback 接受捷径）。
// 返回 (meta, remoteETag, err)：meta 非 nil = 本轮成功；remoteETag 供终态报错文案
// （A-MAJOR-3 修复：lastETag 从 Storage 字段改为返回值——Storage 单例被并发 Put 共享，
// 字段写有数据竞争）；(nil, _, nil) = 需下一轮重试；(nil, _, err) = fail-closed。
func (s *Storage) putAttempt(ctx context.Context, key, remote string, st *stagedUpload, attempt int) (*ObjectMeta, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", mapPCSError(err)
	}
	preStart := time.Now()
	meta, proceed, perr := s.putCheckExisting(ctx, key, st.md5, attempt)
	s.logPhase(ctx, "precheck", key, preStart, perr)
	if perr != nil {
		return nil, "", perr
	}
	if !proceed {
		return meta, "", nil // 秒传命中：目标已存在且 ETag == 本地 md5
	}
	upStart := time.Now()
	// 上传一步走 `uploadStaged`：按 `UploadCore` 开关选择「自研内核」或「既有路径」
	// （见 uploadcore_wiring.go；空/auto = 内核优先，失败一次降级既有路径 + WARN）。
	if upErr := s.uploadStaged(ctx, key, remote, st); upErr != nil {
		s.logPhase(ctx, "upload", key, upStart, upErr)
		return nil, "", mapPCSError(upErr)
	}
	s.logPhase(ctx, "upload", key, upStart, nil)
	postStart := time.Now()
	meta, done, werr := s.putCheckAfterUpload(ctx, key, st, attempt)
	s.logPhase(ctx, "postcheck", key, postStart, werr)
	if werr != nil {
		return nil, "", werr
	}
	if done {
		return meta, "", nil // 上传后 ETag 复核一致（小文件单传/已秒传命中）
	}
	if meta != nil {
		// M4 修复（cocom 行为）：ETag mismatch → **rapidupload 秒传刷新**——分片上传后
		// 内容已在网盘，秒传命中会把目标 md5 刷新为权威整文件 md5（实测 v2/v3：秒传后
		// md5 从"可能不正确"的片组合变为正确整文件 md5）。命中后再次 Stat 复核一致 →
		// 成功。移除了原 readback 接受捷径（用户裁定：必须 md5 一致才算上传成功）。
		return s.refreshByRapidUpload(ctx, key, remote, st, attempt)
	}
	// meta == nil（上传后 Stat 未见，最终一致性）→ 下一轮重试。
	return nil, "", nil
}

// refreshByRapidUpload 在 ETag 复核不匹配时尝试 rapidupload 秒传刷新（adapter 支持时）：
// 命中 → 再次复核一致则返回 meta；未命中/刷新后仍不一致 → (nil, "", nil) 下一轮重试。
// 返回 (meta, remoteETag, err)：remoteETag 供终态报错文案（A-MAJOR-3：非 Storage 字段）。
// C-C1 修复：透传 binaryAdapter→Fallback 的 rapidUploader（与 metadata() 同构）——
// 生产默认装配是 binaryAdapter（二进制优先 + 库兜底），若不透传则大文件（>4MB 分片
// 上传后 ETag 恒"可能不正确"）在默认路径下永远无法秒传刷新 → 3 轮整文件重传后
// ErrTransient（内容正确却判失败）。
func (s *Storage) refreshByRapidUpload(ctx context.Context, key, remote string, st *stagedUpload, attempt int) (*ObjectMeta, string, error) {
	ru, ok := s.rapidUploaderOf()
	if !ok {
		return nil, "", nil // 无秒传能力（binary-only 无库兜底）→ 下一轮重传
	}
	hit, rerr := ru.RapidUpload(ctx, remote, st)
	if rerr != nil {
		return nil, "", mapPCSError(rerr)
	}
	if !hit {
		return nil, "", nil // 未命中（内容不在网盘）→ 下一轮上传
	}
	m2, d2, e2 := s.putCheckAfterUpload(ctx, key, st, attempt)
	if e2 != nil {
		return nil, "", e2
	}
	if d2 {
		return m2, "", nil // rapidupload 刷新后 ETag 一致 → 权威 md5
	}
	// A-CRITICAL 修复：putCheckAfterUpload 在 Stat 落入最终一致性窗口时返回
	// (nil, false, nil)——m2 为 nil，必须判空再记录 remoteETag，否则 nil 解引用 panic。
	if m2 != nil {
		return nil, m2.ETag, nil // 刷新后仍不一致/Stat 未见 → 下一轮（带回远端 ETag 供文案）
	}
	return nil, "", nil
}

// putCheckExisting 每轮上传前的存在性检查：目标已存在且 ETag 与本地 md5 一致 →
// 返回 (meta, proceed=false)（秒传命中直接返回）；不存在 → (nil, proceed=true) 直接上传；
// 已存在但 ETag 不一致 → proceed=true 重传刷新。stat 错误 fail-closed 返回 err。
// logPhase 记录上传各**阶段**的耗时（Debug 级）。
//
// **为什么需要**（2026-11-08 实测 P7）：`Put` 在真实网盘上出现 **90s 整段挂起**，且
// `libraryAdapter.Upload` 入口日志从未出现 ⇒ 需要**一次运行**就能定位"卡在哪个阶段"，
// 而不是靠推理（此前两次"加超时"的修复都因卡点判断错误而无效）。
// 阶段名：stage / precheck / upload / postcheck。
func (s *Storage) logPhase(ctx context.Context, phase, key string, start time.Time, err error) {
	s.log.Debug("put 阶段耗时",
		"phase", phase, "key", key,
		"elapsed_ms", time.Since(start).Milliseconds(),
		"err", err, "ctx_err", ctx.Err())
}

// metaByExactList 用**精确列举**（父目录 `ls -l` 语义，含 md5/精确 size）定位 `key` 的 meta。
//
// **为什么不用 `Meta`**（2026-11-08 实测 P7）：fork 库 `Meta` 在"目标刚写入/尚不存在"等场景会
// **阻塞在 socket 读且不响应 ctx**（库 HTTP 栈无 body 超时）⇒ 给它加 `context.WithTimeout` **无效**
// （实测：加 3s 上限后三项仍 90s 超时）。而**父目录列举**实测 0.33–0.38s 稳定可用。
// **数据校验强度不变**：列举返回 `fd.MD5`（adapter.go:488-490 → `ObjectMeta.ETag`）⇒ 仍可做
// `ETag == 本地整文件 md5` 断言（用户要求：上传/下载必须用 md5 保证数据正确）。
//
// 返回 (meta, ok)：ok=false = 列举中未见该条目（或列举失败），由调用方按其语义处置。
func (s *Storage) metaByExactList(ctx context.Context, key string) (*ObjectMeta, bool) {
	dir, base := path.Split(strings.TrimSuffix(key, "/"))
	lStart := time.Now()
	// ★ 用 ListWithMD5（`ls -l` **一次**）而非 list(exactSizes=true)（逐文件 meta）。
	// 实测（2026-12-02，234 文件目录）：后者 **41.78s**（ls + 5 批 meta，每批内部还逐文件往返），
	// 前者 **0.44s**（快约 95 倍），且同样带 md5 + 可靠性标志。
	// size 由 `ls -l` 给出近似值（SizeSlack 已带）—— 本函数只用于「定位该 key 的 meta 并
	// 比对 md5 / 判可见性」，不依赖字节精确 size（精确 size 的判据在 statVisible/verify 里另有兜底）。
	listed, lErr := s.ListWithMD5(ctx, strings.TrimSuffix(dir, "/"))
	s.logPhase(ctx, "list", key, lStart, lErr)
	if err := lErr; err == nil {
		metas := listed
		for i := range metas {
			if path.Base(strings.TrimSuffix(metas[i].Key, "/")) == base {
				m := metas[i]
				return &m, true
			}
		}
	}
	return nil, false
}
