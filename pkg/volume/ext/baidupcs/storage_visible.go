// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// storage_visible.go 承载**可见性与批量校验**：写后可见等待、尺寸近似/匹配判定、
// PutDeferred、RapidRefresh 与 VerifyMany/verifyOne。
package baidupcs

import (
	"context" //nolint:gosec // 百度网盘 API 需要 md5（秒传/ETag），非安全用途
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// sizeNear 判断两个大小是否「同一对象的近似表示」：容差 = max(4KiB, 0.1%) + got 的
// **显示舍入误差上界**（slack，见 `ObjectMeta.SizeSlack`）。
// 用于列举（`ls`）给出的近似 size（大文件以 MB/KB 显示）与本地精确字节数比对。
func sizeNear(want, got, slack int64) bool {
	if want == got {
		return true
	}
	diff := want - got
	if diff < 0 {
		diff = -diff
	}
	tol := max(want/1000, 4096)
	if slack > 0 {
		tol += slack // 比较对象本身带舍入误差 ⇒ 界必须计入，否则是**错误**比较
	}
	return diff <= tol
}

// sizeMatches 是「远端 size 与本地一致」的唯一判据入口（**精度感知**）：
//   - slack <= 0（精确来源：库 meta / binary `meta` 的字节列）⇒ **必须严格相等**（不放宽 ✗）；
//   - slack > 0（人类可读显示解析而来）⇒ 只允许**显示舍入误差 + 既有近似容差**（见 sizeNear）。
//
// 抽成单一入口的原因：同一语义此前散落在 4 处（verifyAfterUpload / verifyUnreliableMD5Size /
// verifySmallObject ×2），任一处漏了 slack 都会重现「显示四舍五入 ⇒ 误判不一致 ⇒ 恒 500」✗。
func sizeMatches(want int64, meta *ObjectMeta) bool {
	if meta == nil {
		return false
	}
	if meta.SizeSlack <= 0 {
		return want == meta.Size
	}
	return sizeNear(want, meta.Size, meta.SizeSlack)
}

// visibleViaList 用**父目录列举**判断对象是否可见（Stat 一致性延迟窗口的可靠回落）。
// 只在 Stat 报 NotFound 时被调用 ⇒ 已有对象的快路径（Stat 命中）零额外开销。
func (s *Storage) visibleViaList(ctx context.Context, dir, base string) (*ObjectMeta, bool) {
	if base == "" {
		return nil, false
	}
	// **轻量列举**（`ls`，不逐条 meta）：新目录树里 meta 本身不可见，逐条补精确 size 会
	// 拿不到 ETag。
	// ⚠️ 订正（2026-11-17 实测）：`ls -l` 的文件大小列是**人类可读**串（`1.72MB`/`1.00MB`），
	// 只有 2 位小数 ⇒ 解析值带**半个刻度的舍入误差**（MB ⇒ ±5242B），**不是**精确字节数
	// （此前注释称「精确值（实测 21B）」只对 `B` 单位成立）。该误差已由 `ObjectMeta.SizeSlack`
	// 携带，并由 `sizeMatches`/`sizeNear` 计入，不得直接做相等比较 ✗。
	entries, err := s.list(ctx, dir, false)
	if err != nil {
		return nil, false
	}
	for i := range entries {
		if path.Base(strings.TrimSuffix(entries[i].Key, "/")) == base {
			m := entries[i]
			return &m, true
		}
	}
	return nil, false
}

// PutDeferred 只上传、**不做上传后校验**（批量延迟校验路径，2026-11-04 用户设计）。
//
// 契约：上传请求成功即返回 nil；调用方**必须**随后用 VerifyMany 校验（新目录树的 Stat
// 延迟 5–10 分钟，逐块即时校验必然超时）。校验不一致时调用方应重传（本地副本仍在）或
// 记入待恢复清单——绝不静默放行不一致内容。
func (s *Storage) PutDeferred(ctx context.Context, key, stagedPath string, size int64, hints *PutHints) error {
	if err := ctx.Err(); err != nil {
		return mapPCSError(err)
	}
	prepared, cleanup, perr := s.prepareStagedForAdapter(stagedPath, key)
	if perr != nil {
		return perr
	}
	defer cleanup()
	st, err := s.stageUploadFromPath(ctx, prepared, key, size, hints)
	if err != nil {
		return err
	}
	remote, err := s.remotePath(key)
	if err != nil {
		return err
	}
	// G8：与 `Put` 走**同一上传入口**（`uploadStaged`）——否则既绕过并发闸门（G2），
	// 也绕过上传内核（无续传/无分片并发/无内核收益）✗。
	if upErr := s.uploadStaged(ctx, key, remote, st); upErr != nil {
		return mapPCSError(upErr)
	}
	s.invalidateDlink(key) // 覆盖写同名旧对象 ⇒ 失效旧直链
	return nil
}

// rapidRefreshMaxSize 是「秒传刷新」支持的最大单块大小：rapidupload 需要
// sliceMD5（前 256KB）与 blockMD5s（按 4MB 切分），仅在块 ≤ 256KB 时两者都等于整块 md5，
// 无需额外记录即可刷新。更大的块跳过（回落重传），避免 meta 里存冗余摘要列表。
const rapidRefreshMaxSize = 256 << 10

// RapidRefresh 用**秒传刷新**远端 meta（零传输，实现 syncpkg.RapidRefresher）。
//
// **实测依据（2026-11-04）**：百度分片上传后远端 ETag 可能不可靠，但内容已在盘；
// rapidupload 命中会把 md5 刷成权威值 ⇒ 这是「ETag 不一致」的首选修复，比重传快几个数量级。
// 边界：仅支持 ≤ rapidRefreshMaxSize 的块（大块缺 sliceMD5/blockMD5s，回落重传）。
func (s *Storage) RapidRefresh(ctx context.Context, it syncpkg.VerifyItem) (bool, error) {
	ru, ok := s.rapidUploaderOf()
	if !ok || it.MD5 == "" || it.Size <= 0 || it.Size > rapidRefreshMaxSize {
		return false, nil
	}
	remote, err := s.remotePath(it.Key)
	if err != nil {
		return false, err
	}
	st := &stagedUpload{
		md5:       it.MD5,
		size:      it.Size,
		sliceMD5:  it.MD5, // 块 ≤ 256KB ⇒ 整块即首片
		crc32:     it.CRC32,
		blockMD5s: []string{it.MD5},
	}
	hit, rerr := ru.RapidUpload(ctx, remote, st)
	if rerr != nil {
		return false, mapPCSError(rerr)
	}
	if hit {
		s.log.Info("rapidupload 秒传刷新命中（零传输刷新远端 md5）", "key", it.Key, "size", it.Size)
	}
	return hit, nil
}

// VerifyMany 并发批量校验（实现 syncpkg.BatchVerifier）。
//
// 判据（按可用信息从严到宽）：
//   - 期望 md5 与远端 ETag 都有 ⇒ **必须相等**（大小写不敏感）；
//   - 远端 ETag 缺失（新目录一致性延迟）⇒ 用 sizeNear 判「同一对象且量级一致」；
//   - 都无 ⇒ 存在即视为可见（调用方无法给出更强判据）。
//
// Stat 不可见时回落「父目录列举」，仍不可见 ⇒ VerifyInvisible（调用方据此入待恢复）。
func (s *Storage) VerifyMany(ctx context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	out := make([]syncpkg.VerifyResult, len(items))
	conc := min(len(items), DefaultVerifyConcurrency)
	if conc < 1 {
		return out
	}
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	for i := range items {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				out[i] = syncpkg.VerifyResult{Item: items[i], State: syncpkg.VerifyInvisible, Reason: "ctx 取消"}
				return
			}
			out[i] = s.verifyOne(ctx, items[i])
		}(i)
	}
	wg.Wait()
	return out
}

// healByRapidRefresh 对「摘要不一致」的对象尝试**秒传刷新自愈**（零传输）：
// rapidupload 命中 ⇒ 远端 md5 被刷成权威值 ⇒ 重新 Stat 校验；一致则返回 OK+Refreshed。
// 未命中/不支持 ⇒ (zero,false)，调用方继续按 mismatch 处理。
func (s *Storage) healByRapidRefresh(ctx context.Context, it syncpkg.VerifyItem) (syncpkg.VerifyResult, bool) {
	hit, err := s.RapidRefresh(ctx, it)
	if err != nil || !hit {
		return syncpkg.VerifyResult{}, false
	}
	meta, serr := s.Stat(ctx, it.Key)
	if serr != nil || meta == nil || meta.ETag == "" || !strings.EqualFold(meta.ETag, it.MD5) {
		return syncpkg.VerifyResult{}, false
	}
	s.log.Info("校验不一致已用秒传刷新自愈（零传输）", "key", it.Key, "size", it.Size)
	return syncpkg.VerifyResult{
		Item: it, State: syncpkg.VerifyOK, Refreshed: true, MD5Converged: true,
		RemoteETag: meta.ETag, RemoteSize: meta.Size, Reason: "秒传刷新自愈",
	}, true
}

// verifyOne 校验单个对象（VerifyMany 的工作单元）。
func (s *Storage) verifyOne(ctx context.Context, it syncpkg.VerifyItem) syncpkg.VerifyResult {
	res := syncpkg.VerifyResult{Item: it}
	meta, err := s.Stat(ctx, it.Key)
	if err != nil || meta == nil {
		var ok bool
		meta, ok = s.waitPutVisible(ctx, it.Key)
		if !ok {
			res.State = syncpkg.VerifyInvisible
			res.Reason = "stat 与父目录列举均不可见"
			return res
		}
	}
	res.RemoteETag, res.RemoteSize = meta.ETag, meta.Size
	// **判据按对象大小分派**（2026-11-17 用户裁定）：远端 `md5` 字段对 ≥4 MiB 的分片上传不可靠
	// （分片组合值 / 标注「可能不正确」）⇒ 大对象不以 md5 相等作为通过判据；改以远端 `block_list`
	// 逐块对账（见 verifyBigObject）。小对象 md5 字段可靠，仍走 md5/size（见 verifySmallObject）。
	if it.Size >= md5ReliableMaxSize {
		return s.verifyBigObject(ctx, it, meta)
	}
	return s.verifySmallObject(ctx, it, res, meta)
}

// verifySmallObject 是**小对象**（< md5ReliableMaxSize）的判据（拆出以控 gocognit）：
// 远端 md5 字段可靠 ⇒ 摘要不一致时先试「秒传刷新」（零传输）自愈并复验，再以 md5/size 判定。
func (s *Storage) verifySmallObject(ctx context.Context, it syncpkg.VerifyItem, res syncpkg.VerifyResult, meta *ObjectMeta) syncpkg.VerifyResult {
	// **后端自愈（不再让使用方编排）**：摘要不一致时先试「秒传刷新」（零传输）并复验；
	// 命中即视为 OK（Refreshed=true）。这是百度「分片上传后 md5 不可靠」的标准修复
	// （docs/external-dependencies.md §7.6），必须内置在上传/校验能力里。
	if it.MD5 != "" && meta.ETag != "" && !strings.EqualFold(meta.ETag, it.MD5) {
		if healed, ok := s.healByRapidRefresh(ctx, it); ok {
			return healed
		}
	}
	switch {
	case it.MD5 != "" && meta.ETag != "":
		if strings.EqualFold(meta.ETag, it.MD5) {
			res.State = syncpkg.VerifyOK
			res.MD5Converged = true
			// **成功也给出判据**（2026-12-03）：否则「比了 md5」与「只比了 size」都是
			// Reason="" ⇒ 线上无法证明 md5 一致性真的被校验（写后校验的判据日志依赖它）。
			res.Reason = "远端 ETag(md5) 与期望 md5 一致"
			return res
		}
		res.State = syncpkg.VerifyMismatch
		res.Reason = "远端 ETag 与期望 md5 不一致"
	case it.Size > 0 && meta.Size > 0:
		if sizeNear(it.Size, meta.Size, meta.SizeSlack) {
			res.State = syncpkg.VerifyOK
			// 仅 size 兜底：期望了 md5 却没拿到远端 md5 ⇒ 不算 md5 已收敛。
			res.MD5Converged = it.MD5 == ""
			res.Reason = "仅 size 近似（无 md5 可比，降级判据）"
			return res
		}
		res.State = syncpkg.VerifyMismatch
		res.Reason = "远端 size 超出容差"
	default:
		res.State = syncpkg.VerifyOK
		res.MD5Converged = it.MD5 == ""
		res.Reason = "无可判定摘要/大小信息，存在即视为可见"
	}
	return res
}

// verifyBigObject 校验**大对象**（≥ md5ReliableMaxSize）：远端 `md5` 字段不可靠，不得据以判定一致。
//
// 判据（按可靠性降序）：
//   - 有本地分块 md5 列表（`it.BlockMD5s`）⇒ 取远端 `block_list` **逐块对账**（复用
//     `reconcileBlockList` 单一实现，见 PR #1139）：一致 ⇒ OK；不一致 ⇒ Mismatch；
//   - 不可判定（无 block_list / 长度不符 / 含非法值）⇒ **存在 + size 近似即通过**：内容完整性
//     由 secretdata 的内容寻址块名 + 读取期 AES-GCM 校验保证，上传后复核只是额外防线；
//     **绝不**以不可靠的 md5 字段硬判失败（否则大对象必然假失败 + 无谓重传）。
func (s *Storage) verifyBigObject(ctx context.Context, it syncpkg.VerifyItem, meta *ObjectMeta) syncpkg.VerifyResult {
	res := syncpkg.VerifyResult{
		Item: it, RemoteETag: meta.ETag, RemoteSize: meta.Size,
		MD5Converged: bigObjectMD5Converged(it, meta),
	}
	if len(it.BlockMD5s) > 0 {
		remote := s.fetchBlockList(ctx, it.Key)
		if equal, decidable := reconcileBlockList(remote, it.BlockMD5s); decidable {
			if !equal {
				res.State = syncpkg.VerifyMismatch
				res.Reason = "大对象远端 block_list 与本地分块 md5 不一致"
				return res
			}
			res.State = syncpkg.VerifyOK
			if bigObjectMD5Converged(it, meta) {
				res.Reason = fmt.Sprintf("大对象 block_list 逐块一致（%d 块）", len(it.BlockMD5s))
			} else {
				s.noteBigObjectMD5Pending(it.Key)
				res.Reason = fmt.Sprintf("大对象 block_list 逐块一致（%d 块）；远端 md5 未权威，已登记待复查", len(it.BlockMD5s))
			}
			return res
		}
	}
	if it.Size > 0 && meta.Size > 0 && !sizeNear(it.Size, meta.Size, meta.SizeSlack) {
		res.State = syncpkg.VerifyMismatch
		res.Reason = "大对象远端 size 超出容差"
		return res
	}
	res.State = syncpkg.VerifyOK
	if bigObjectMD5Converged(it, meta) {
		res.Reason = "大对象（md5 字段不可靠且 block_list 不可判定）：存在且大小近似即通过"
	} else {
		s.noteBigObjectMD5Pending(it.Key)
		res.Reason = "大对象（md5 字段不可靠且 block_list 不可判定）：存在且大小近似；远端 md5 未权威，已登记待复查"
	}
	return res
}

// bigObjectMD5Converged 判定大对象远端 md5 是否已权威：
// 未标「可能不正确」且 ETag 与期望整文件 md5 相等（小写无关）。
func bigObjectMD5Converged(it syncpkg.VerifyItem, meta *ObjectMeta) bool {
	return meta != nil && !meta.MD5Unreliable && it.MD5 != "" && meta.ETag != "" && strings.EqualFold(meta.ETag, it.MD5)
}

// noteBigObjectMD5Pending 登记「内容已确认（block_list 一致/大小近似）但远端 md5 未权威」：
// 延迟批量校验路径没有保留本地副本 ⇒ 由后台执行器走 RepairOne（读回密文 → 同名覆盖重传）
// 使百度重建 md5 元数据；不阻塞当前上传/校验结果（内容已验证）。
func (s *Storage) noteBigObjectMD5Pending(key string) {
	if s.reconcile != nil {
		s.reconcile.ReportBlobMD5Pending(key, "")
	}
	if s.log != nil {
		s.log.Warn("大对象内容已确认但远端 md5 未权威 ⇒ 已登记待复查（后台读回同名重传收敛）", "key", key)
	}
}

// statVisibleWaitOrDefault 返回可见性等待窗口（未注入时用默认 90s）。
func (s *Storage) statVisibleWaitOrDefault() time.Duration {
	if s.statVisibleWait > 0 {
		return s.statVisibleWait
	}
	return DefaultStatVisibleMaxWait
}

// waitPutVisible 轮询 Stat 直到目标可见（指数退避），或超时/ctx 取消。
// 返回 (meta, true) 表示可见；(nil,false) 表示超时或非 NotFound 错误（调用方决定重传/失败）。
func (s *Storage) waitPutVisible(ctx context.Context, key string) (*ObjectMeta, bool) {
	deadline := time.Now().Add(s.statVisibleWaitOrDefault())
	delay := 500 * time.Millisecond
	dir, base := path.Split(strings.TrimSuffix(key, "/"))
	dir = strings.TrimSuffix(dir, "/")
	// **先列举、后 Stat**（2026-12-05 性能修正）：本函数只在**刚上传完**的路径上调用。
	// 此时 Stat 对**新建目录树**必然报 31066 且可持续 >90s（实测，见下方循环内注释），
	// 而**父目录列举立即可见**。此前顺序是「先 Stat 再列举」⇒ 每次新目录首次写入都要
	// 先白等一次失败的 Stat（实测可达数秒~数十秒）才走到列举。
	//
	// 为什么不无条件改成「只列举」：Stat 是单对象查询（便宜），列举是整目录（大目录可能贵）
	// ⇒ 保留 Stat 作为后续轮询手段，但**首次先试列举**（刚上传场景列举几乎必中）。
	if meta, ok := s.visibleViaList(ctx, dir, base); ok {
		s.log.Debug("上传后父目录列举即可见（新目录一致性延迟），按列举结果视为成功",
			"key", key, "size", meta.Size)
		return meta, true
	}
	for {
		if meta, err := s.Stat(ctx, key); err == nil && meta != nil {
			return meta, true
		} else if err != nil && !errors.Is(err, ErrNotFound) {
			s.log.Warn("上传后 Stat 返回非 NotFound 错误（放弃等待）", "key", key, "error", err)
			return nil, false
		}
		// **Stat 对新建目录树的一致性延迟远大于列举**（实测 2026-11-04：文件上传成功后
		// `ls` 父目录立即可见，`meta` 却报 31066「文件或目录不存在」并持续 >90s）⇒ 仅靠
		// Stat 轮询会让**任何新目录/新容器的首次写入**必失败（实测 sp/s/_perftest、
		// sp/s/<新容器> 全部 4.5 分钟后报 ErrTransient）。这里回落为「父目录列举」判据：
		// 列举能看到同名条目即视为可见，并用列举的 size/etag 合成 meta（供后续复核）。
		if meta, ok := s.visibleViaList(ctx, dir, base); ok {
			s.log.Info("上传后 Stat 不可见但父目录列举可见（新目录一致性延迟），按列举结果视为成功",
				"key", key, "size", meta.Size)
			return meta, true
		}
		if time.Now().After(deadline) {
			return nil, false
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After(delay):
		}
		if delay < 8*time.Second {
			delay *= 2
		}
	}
}
