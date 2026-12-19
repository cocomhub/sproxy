// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_complete.go 承载 **UploadComplete**：完整性校验、元数据记录、外部转存、
// 合并临时文件与配额结算。
package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/internal/shortid"
	"github.com/cocomhub/sproxy/internal/size"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// validateCompleteSession 校验 complete 请求的 session 是否有效。
// 如果校验失败，已发送错误响应，返回 (nil, false)。
func (s *Service) validateCompleteSession(w http.ResponseWriter, store *UploadStore, owner, uploadID string) (*ChunkedUploadSession, bool) {
	if uploadID == "" {
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Message: "缺少 upload_id"}, http.StatusBadRequest)
		return nil, false
	}
	// 租户隔离靠 per-tenant store：跨租户同裸 id 会话在此 store 中不存在 → 404
	session := store.GetSession(uploadID)
	if session == nil {
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Message: errMsgUploadIDNotFound}, http.StatusNotFound)
		return nil, false
	}

	s.rt.logger().Info("uploadComplete 开始", "upload_id", uploadID, "file_name", session.Filename,
		"received", countReceived(session.ReceivedChunks), "total", session.TotalChunks)

	if session.Completed {
		s.rt.logger().Info("上传已完成（幂等）", "upload_id", uploadID, "file_name", session.Filename)
		s.sendJSON(w, ChunkCompleteResponse{
			Success:      true,
			Filename:     session.Filename,
			FileChecksum: session.FileChecksum,
			Message:      "上传已完成",
			Outcome:      UploadOutcomeUnchanged,
		}, http.StatusOK)
		return nil, false
	}

	if !store.AllChunksReceived(uploadID) {
		session = store.GetSession(uploadID)
		missing := MissingChunks(session)
		s.rt.logger().Warn("合并请求时还有分块未接收", "upload_id", uploadID, "missing", len(missing))
		s.sendJSON(w, ChunkCompleteResponse{
			Success: false,
			Message: fmt.Sprintf("还有 %d 个分块未接收", len(missing)),
		}, http.StatusBadRequest)
		return nil, false
	}

	return session, true
}

// recordCompleteMetadata 记录「落盘后副作用」（mtime + checksum 台账）并清理上传 session。
//
// 前两项**必须**与单次上传（`WriteFile`）共用同一份实现 `recordUploadSuccess`——这条路径
// 的 mtime 语义（`FileModTime == 0` 表示「不设置」，不是 epoch）与台账 key（租户根相对 rel）
// 此前是复制粘贴的另一份，极易与单次上传分叉且无用例会红。门禁见
// `internal/archcheck/upload_side_effect_test.go`（设置 mtime 的调用全仓只允许一处）。
//
// 文件在会话定卷（session.Volume；空 = 默认卷）的 user 桶——mtime 须经该卷租户；checksum
// 台账按**卷维度**记录（§15.1.1：同名文件跨卷不互相覆盖）。
func (s *Service) recordCompleteMetadata(owner, uploadID string, session *ChunkedUploadSession, finalChecksum string) {
	// 本地 rename / 外部转存已成功 ⇒ 会话必须进入 Completed，元数据只是 best-effort。
	// 不能在各早退分支各自 return（租户不可用/文件名映射失败会留下
	// Completed=false ∧ 临时文件已不在的死会话）。
	defer s.finishSessionAfterComplete(owner, uploadID)
	// 在途临时文件在 **staging 卷**（本地卷目标 = 目标卷；外部卷目标 = 默认卷）。
	// checksum 台账按**目标卷**（session.Volume）维度记录 ⇒ 跨卷同名互不覆盖。
	if cs := s.rt.checksumStore(owner); cs != nil {
		checksumSet(cs, session.Volume, "user/"+strings.TrimPrefix(session.Filename, "/"), finalChecksum)
	} else {
		s.rt.logger().Warn("per-tenant checksum store 不可用，跳过记录", "file_name", session.Filename)
	}

	// **外部卷目标不写本地副作用**：mtime/sidecar/索引都作用于「本地 root 上的 rel 实体」，
	// 而外部卷目标的内容不在本地（已由 `completeExternalTransfer` 转存到目标卷）——
	// 目标卷的 mtime/meta 由**写面装饰链**（trusted.Guard(Wrap)）在 Sink 写时自行生成，
	// 列举走卷视图（`VolumeViewLister.ListDirView`，不依赖本地索引）。此处若照本地卷路径做，
	// 会得到两条噪音告警
	// （`chtimesat user/...: no such file` / sidecar 写入失败）且无任何真实作用。
	if session.ExternalTarget {
		return
	}

	tnt := s.stagingTenantForSession(session, owner)
	if tnt == nil || tnt.Root() == nil {
		s.rt.logger().Warn("记录完成元数据失败：租户不可用", "owner", owner)
		return
	}
	rel, ok := tnt.UserRel(session.Filename)
	if !ok {
		s.rt.logger().Warn("记录完成元数据失败：文件名映射失败", "owner", owner, "file_name", session.Filename)
		return
	}

	// 上传成功的共同副作用内核（mtime + checksum 台账），与单次上传同源。
	s.recordUploadSuccess(tnt.Root(), owner, session.Filename, rel, session.Volume, finalChecksum, session.FileModTime, s.rt.logger())
	// 可信卷：分块上传 complete 后同样到达即建 meta（C-CRITICAL-2 修复——与单次上传
	// writeFileSettle 一致，分块传完也有 .meta sidecar）。
	if s.rt.fileMetaEnabled() {
		if mErr := s.rt.writeMetaSidecar(context.Background(), owner, tnt.Root(), rel, session.MetaExtra); mErr != nil {
			s.rt.logger().Warn("可信卷 meta 落盘失败（分块上传，读侧将不校验）", "file_name", session.Filename, "error", mErr)
		}
	}
}

// finishSessionAfterComplete 标记会话完成并延迟清理（本地卷与外部卷目标共用）。
func (s *Service) finishSessionAfterComplete(owner, uploadID string) {
	// 标记完成（延迟清理 session 目录）
	store := s.rt.uploadStore(owner)
	if store == nil {
		s.rt.logger().Warn("per-tenant UploadStore 不可用，跳过 session 清理", "owner", owner)
		return
	}
	if err := store.CompleteSession(uploadID); err != nil {
		s.rt.logger().Warn("标记 session 完成失败", "upload_id", uploadID, "error", err)
	}
	// 异步清理 session 目录
	store.CleanupSessionAfter(uploadID, 5*time.Second)
}

// recordCompleteUploadMetrics 记分块上传 complete **成功**的计量（全局 uploadBytes +
// per-owner 上传字节 + 成功卷 IO）。分块内容经 init/chunk 多次写请求到达（均不计），
// `POST /upload/complete` 是分块上传请求的**唯一**计量落点——与单次上传处理器
// （`write.go` 的 `Upload` 尾部）同口径：Prometheus BytesUploaded/FilesUploaded 与
// per-owner `GET /api/usage/report` 的 upload_bytes 此前**完全遗漏全部分块上传**。
// 计量卷取**目标卷** session.Volume（空 = 默认卷）。
func (s *Service) recordCompleteUploadMetrics(owner string, session *ChunkedUploadSession, start time.Time) {
	mr := s.rt.metricsRecorder()
	if mr == nil {
		return
	}
	mr.RecordUpload(session.TotalSize)
	if owner != "" {
		mr.RecordUploadForOwner(owner, session.TotalSize)
	}
	mr.RecordVolumeIO(session.Volume, "upload", time.Since(start), true)
}

// recordCompleteUploadIOFailure 记分块上传 complete 的**真实卷 IO 失败**（ok=false 卷 IO），
// 与单次上传处理器（`write.go` 的 `Upload` 失败 defer）同口径。**仅**用于「分块内容已全文件
// 校验通过、落位/转存这一步真实失败」的两条路径：本地 rename/加密落位失败、外部卷转存重试
// 耗尽。幂等早返（已完成）、全文件校验拒绝（mismatch 400）、409 文件锁/合并冲突等**非 IO**
// 结果一律不计——那些是客户端可自愈/重试的正常协商，计进去会把它们误报成卷 IO 故障。
// 计量卷取**目标卷** session.Volume（空 = 默认卷），与成功口径一致。
func (s *Service) recordCompleteUploadIOFailure(session *ChunkedUploadSession, start time.Time) {
	mr := s.rt.metricsRecorder()
	if mr == nil {
		return
	}
	mr.RecordVolumeIO(session.Volume, "upload", time.Since(start), false)
}

// acquireCompleteTargets 取 complete 的 staging 租户、user 桶相对路径，并取 rel 文件级
// 互斥锁（T6c move 锁架构延伸：complete 原子 rename 与并发 move 共用同 rel 锁，无锁时
// move 删源后 complete 仍可把文件落回源卷 ⇒ 与目标卷副本并存）。返回 ok=false 表示已回包
// （rel 被占用 409）。
func (s *Service) acquireCompleteTargets(w http.ResponseWriter, owner string, session *ChunkedUploadSession) (*storage.Tenant, string, func(), bool) {
	tnt := s.stagingTenantForSession(session, owner)
	rel := ""
	if tnt != nil && tnt.Root() != nil {
		if r, ok := tnt.UserRel(session.Filename); ok {
			rel = r
		}
	}
	if rel == "" {
		return tnt, rel, func() {}, true
	}
	release, locked := s.rt.fileLocks().Acquire(owner, rel)
	if !locked {
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Filename: session.Filename, Message: "文件正在移动/上传中，请稍后重试"}, http.StatusConflict)
		return nil, "", nil, false
	}
	return tnt, rel, release, true
}

// UploadComplete 合并所有分块完成上传。
func (s *Service) UploadComplete(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	owner, uploadID, store, session, ok := s.parseCompleteRequest(w, r)
	if !ok {
		return
	}

	// 合并中屏障（C-3）：置位后拒绝新分块，使「全文件校验 → rename」期间临时文件不再被改写。
	// 并发的第二个 complete 也在此被拦住（防两个 complete 同时合并/rename 同一会话）。
	// 失败/中断路径（含 mismatch 重传）由 defer 清除，客户端可重试 complete。
	if !store.BeginComplete(uploadID) {
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Filename: session.Filename, Message: "该上传正在合并中，请稍后重试"}, http.StatusConflict)
		return
	}
	// **无条件**清「合并中」标记（复核 S4）：终态由 Completed 承担（UploadChunk 见到 Completed
	// 返回 410），故成功路径清掉 Completing 无害；而「按是否成功决定清不清」会留下死锁窗口——
	// rename 已成功但后续落元数据早退（recordCompleteMetadata 的「租户不可用」/「文件名映射失败」
	// 两处 return 不调 CompleteSession）时，会话会停在 Completed=false ∧ Completing=true：
	// 此后该会话 chunk 恒 409、complete 恒 409，只能等 24h TTL / 进程重启 / cancel。
	defer store.EndComplete(uploadID)

	// 合并不随客户端断开而取消：WithoutCancel 派生独立 context。
	// （complete 内部仍保守检查 ctx.Done；recovery 兜底走进程级。）
	mergeCtx := context.WithoutCancel(r.Context())
	// 上传记录 trace：从会话创建到 complete 结束（ingest = 分块写入墙钟；merge/write 分开）。
	trStart := session.CreatedAt
	if trStart.IsZero() {
		trStart = start
	}
	trace := syncpkg.NewUploadTrace("chunked", trStart)
	trace.SetBytes(session.TotalSize)
	trace.RecordPhase(syncpkg.PhaseIngest, trStart, start, session.TotalSize)
	mergeCtx = syncpkg.WithUploadTrace(mergeCtx, trace)

	// 取会话 **staging 卷**租户（在途临时文件所在：本地卷目标 = 目标卷；外部卷目标 = 默认卷
	// staging）与 user 桶相对路径：prepareMergedTemp 全文件校验、本地 rename、外部转存读源
	// 均用它。并取 rel 文件级互斥锁（防与并发 move 竞态，见 helper 注释）。
	//
	// 为何不是目标卷租户：外部卷目标没有本地租户（volumeTenant → nil），而**分块内容恒在
	// 本地 staging**（这正是本修复的核心）——目标卷只影响「写到哪里」，不影响「分块内容在哪」
	// （见 session.StagingVolume）。
	tnt, rel, relUnlock, ok := s.acquireCompleteTargets(w, owner, session)
	if !ok {
		return
	}
	defer relUnlock()

	// 全文件校验临时名内容 == session.FileChecksum：
	//  校验通过 → rename 为正式名（本地卷）/ 转存到外部卷（外部卷目标，见下方分支）→
	//  写 checksum store → 覆盖写 ReleaseUsage(old)；
	//  校验失败 → 逐分片 seek 重算 → mismatch_chunks（失败保留 session+临时名+预留供重传，
	//   不释放——重传还要写临时名；只有取消/过期/放弃才释放，见 DeleteSession/cleanupExpired）。
	mergeStart := time.Now()
	mismatch, wd, err := s.prepareMergedTemp(mergeCtx, store, tnt, session)
	if s.sendCompleteMergeError(w, uploadID, session, mismatch, err) {
		return
	}
	trace.RecordPhase(syncpkg.PhaseMerge, mergeStart, time.Now(), session.TotalSize)

	// 外部卷目标（2026-10-22 缺陷修复）：complete 不 rename 落位（外部卷无本地 inode），
	// 而是经 route.Sink 转存到目标卷（staging 内容已全文件校验通过；转存内部有界重试自愈）。
	if session.ExternalTarget {
		sink := s.externalSinkForSession(session, owner)
		if sink != nil {
			writeStart := time.Now()
			finalChecksum, ok := s.completeExternalTransfer(mergeCtx, w, session, owner, rel, tnt, sink, wd, start)
			if !ok {
				return
			}
			trace.RecordPhase(syncpkg.PhaseWrite, writeStart, time.Now(), session.TotalSize)
			s.attachProgressPhases(trace, rel)
			trace.SetStatus("completed")
			s.recordCompleteMetadata(owner, uploadID, session, finalChecksum)
			s.recordCompleteUploadMetrics(owner, session, start)
			s.emitChunkedCompleteAudits(mergeCtx, session, false)
			s.sendJSON(w, ChunkCompleteResponse{
				Success:      true,
				Filename:     session.Filename,
				FileChecksum: finalChecksum,
				Message:      "文件合并并校验通过",
			}, http.StatusOK)
			return
		}
		// sink 不可得（装配异常/重启后卷集合未恢复）：fail-closed 500，不把 staging 当正式文件。
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Filename: session.Filename, Message: "外部卷写面不可用"}, http.StatusInternalServerError)
		return
	}

	// 覆盖写（versioning enabled + 目标存同名旧文件）先备份版本。SaveVersion 把旧文件
	// 复制进 version 桶（version 桶 Scope 记账），不改 user 桶 committed；失败 best-effort。
	// 任务 8 O-1：覆盖动作记审计（沿用 upload_handler 覆盖写审计写法，Action=overwrite）。
	// 与单次上传的差异见 backupCompleteVersion。rename 前 stat 旧文件大小（覆盖写）；新文件
	// 场景 old=0。
	// 用 mergeCtx（WithoutCancel）而不是 r.Context()：客户端断连后 complete 仍会继续
	// rename/转存，版本备份与覆盖写审计不能被请求取消跳过（否则旧版本静默丢失）。
	writeStart := time.Now()
	overwrote, prev := s.backupCompleteVersion(mergeCtx, tnt, rel, owner, session.Filename)
	finalChecksum := session.FileChecksum
	// at-rest 加密卷：在途明文（可续传）在 finalize 单遍加密落位——raw rename 会把明文
	// 直接落盘（at-rest 加密被绕过、/download 解密失败 = 文件不可读，评审 P0 的分块上传面）。
	var ferr error
	if tnt.Root().IsEncrypted() {
		ferr = encryptFinalizeRoot(tnt.Root(), session.TempPath, rel)
	} else {
		ferr = atomicRenameRoot(tnt.Root(), session.TempPath, rel)
	}
	if ferr != nil {
		s.rt.logger().Error("最终文件落位失败", "upload_id", uploadID, "file_name", session.Filename, "error", ferr)
		s.recordCompleteUploadIOFailure(session, start)
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Message: "重命名文件失败"}, http.StatusInternalServerError)
		return
	}
	trace.RecordPhase(syncpkg.PhaseWrite, writeStart, time.Now(), session.TotalSize)

	// P4/P5 配额对账（I1）：user 桶 Scope——init 已 TryReserve(TotalSize) 预留新文件全部
	// 字节（容量已在 init 校验），此处把预留 Commit 成 user 桶 committed（新文件大小），
	// 覆盖写再 ReleaseUsage(old) 释放已无磁盘实体的旧文件字节。净效果：committed 恰好等于
	// 新文件真实大小（显式对账，替代 Adjust 差分）。语义见 settleCompleteQuota。
	s.settleCompleteQuota(session, owner, rel, prev, tnt)

	// 任务 8 O-1：分块上传覆盖写（rename 已原子替换旧文件）记审计，与 write.go 单次上传的
	// 覆盖写审计同形（同 action/object_type/result）；无覆盖（新文件）不审计（普通上传成功
	// 也不记 audit，保持一致）。Detail 文案是外部可观察的审计产物（`/api/audit` 直出给 Web
	// UI）：由 pkg/server 的 TestCompleteOverwriteReleaseUsage 钉住（断言恰好一条 overwrite
	// 审计及其全部字段）。
	s.attachProgressPhases(trace, rel)
	trace.SetStatus("completed")
	s.emitChunkedCompleteAudits(mergeCtx, session, overwrote)

	s.recordCompleteMetadata(owner, uploadID, session, finalChecksum)
	s.recordCompleteUploadMetrics(owner, session, start)

	s.rt.logger().Info("文件合并完成", "file_name", session.Filename, "checksum", shortid.ShortHash(finalChecksum), "size", session.TotalSize)
	// 成功语义：`overwrote` 在合并前已由版本检查得出（同一事实也用于覆盖写审计）。
	outcome := UploadOutcomeCreated
	if overwrote {
		outcome = UploadOutcomeReplaced
	}
	s.sendJSON(w, ChunkCompleteResponse{
		Success:      true,
		Filename:     session.Filename,
		FileChecksum: finalChecksum,
		Message:      "文件合并并校验通过",
		Outcome:      outcome,
	}, http.StatusOK)
}

// emitChunkedCompleteAudits 写分块上传完成审计：始终记 upload（含阶段耗时/MD5 统计），
// 覆盖写时补 overwrite（保持既有覆盖写审计契约）。收敛为单一调用点（R35-a 棘轮）。
func (s *Service) emitChunkedCompleteAudits(ctx context.Context, session *ChunkedUploadSession, overwrote bool) {
	if session == nil {
		return
	}
	detail := "volume=" + session.Volume + " chunked=true"
	if session.ExternalTarget {
		detail += " sink=true"
	}
	events := []struct{ action, detail string }{{"upload", detail}}
	if overwrote {
		events = append(events, struct{ action, detail string }{"overwrite", "分块上传覆盖现有文件（版本已保存）"})
	}
	for _, ev := range events {
		s.rt.recordFileAudit(WithAuditVolume(ctx, session.Volume), ev.action, session.Filename, auditResultSuccess, ev.detail)
	}
}

// parseCompleteRequest 解析 complete 请求的前置段：限制请求体 + JSON 解码 + body 校验 +
// 会话获取与幂等预检（validateCompleteSession）。任一失败已回包并返回 ok=false。
// 返回 (owner, uploadID, store, session, ok)。
func (s *Service) parseCompleteRequest(w http.ResponseWriter, r *http.Request) (owner, uploadID string, store *UploadStore, session *ChunkedUploadSession, ok bool) {
	r.Body = http.MaxBytesReader(w, r.Body, size.CompleteBodyLimit)
	var req ChunkedCompleteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Message: "请求体必须是合法 JSON（无法解析）"}, http.StatusBadRequest)
		return "", "", nil, nil, false
	}
	// I-3：读完全部 body 触发 bodyValidator EOF 哈希校验（Decode 不读到 EOF）。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Message: "请求体校验失败（签名哈希不匹配或 JSON 语法错误）"}, http.StatusBadRequest)
		return "", "", nil, nil, false
	}

	owner = s.rt.actorOf(r)
	store = s.rt.uploadStore(owner)
	if store == nil {
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Message: errMsgUploadIDNotFound}, http.StatusNotFound)
		return "", "", nil, nil, false
	}
	session, ok = s.validateCompleteSession(w, store, owner, req.UploadID)
	if !ok {
		return "", "", nil, nil, false
	}
	return owner, req.UploadID, store, session, true
}

// stagingTenantForSession 返回会话在途临时文件（分块内容）的写盘租户——
// 与 `tenantRootForStaging` 同一语义（session.StagingVolume 优先，否则 session.Volume）。
func (s *Service) stagingTenantForSession(session *ChunkedUploadSession, owner string) *storage.Tenant {
	if session == nil {
		return nil
	}
	vol := session.StagingVolume
	if vol == "" {
		vol = session.Volume
	}
	return s.rt.volumeTenant(vol, owner)
}

// resolveExternalTransferSrc 解析外部卷转存源：返回 staging 临时文件绝对路径。
// 入参校验与路径解析收敛在此（降 completeExternalTransfer 认知复杂度）。
// 返回 ok=false 时已回包。
func (s *Service) resolveExternalTransferSrc(w http.ResponseWriter, session *ChunkedUploadSession, tnt *storage.Tenant) (string, bool) {
	if session.TempPath == "" {
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Message: "上传会话缺少在途临时文件"}, http.StatusInternalServerError)
		return "", false
	}
	abs, aok := tnt.Root().Abs(session.TempPath)
	if !aok {
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Message: "在途临时文件路径越界"}, http.StatusInternalServerError)
		return "", false
	}
	return abs, true
}

// completeExternalTransfer 是外部卷目标的分块 complete：staging 整文件校验通过后，
// 经 route.Sink（外部卷写面）转存到目标卷。staging 临时文件由会话清理（cleanupSessionIfCurrent）
// 删除——不落正式名。
//
// 语义对齐普通上传外部卷（writeExternalSettle）：MakeDir + WriteFile 整流写 + 写后大小复核
// （不符 → 删除产物 + 500）+ 双账本结算。内容正确性由转存前的 staging 全文件校验保证。
func (s *Service) completeExternalTransfer(ctx context.Context, w http.ResponseWriter, session *ChunkedUploadSession, owner string, rel string, tnt *storage.Tenant, sink UploadSink, wd writeDigest, start time.Time) (finalChecksum string, ok bool) {
	if sink == nil || tnt == nil || tnt.Root() == nil {
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Message: errMsgInvalidPath}, http.StatusBadRequest)
		return "", false
	}
	// **服务端写入阶段进度（2026-11-17 实测缺口修复）**：外部卷写面
	// （`pkg/server/external_upload.go` 的 `externalUploadSink.WriteFile`）**直连卷 FS**，绕过了
	// `write_ops.go` 里唯一的两处 `withUploadProgress` 注入点 ⇒ 此前 ctx 里从未装配回调
	// ⇒ 卷层 `ReportUploadProgress`（secretdata 加密 / baidupcs 远端）**全为 no-op** ⇒ 客户端
	// 进度页在**长尾转存**期间恒显示「分块上传 100% / 疑似停滞」✗（实测 5.9GB 转存 **16–20 分钟**
	// 无任何阶段可见）。键口径与读侧 `progressRel` **同源**（两侧都经 `tnt.UserRel`）⇒ complete
	// 期间客户端即可按 `/upload/status` 看到「加密/远端卷上传」阶段。
	// inject-if-absent：上层已装配更细回调时不覆盖（`withUploadProgress` 自身语义）；未装配
	// 注册表时一切上报仍是 no-op（零回归）。
	ctx = s.withUploadProgress(ctx, rel)
	// 读取 staging 整临时文件（已在 complete 前全文件校验通过，此处单遍流式转存）。
	abs, aok := s.resolveExternalTransferSrc(w, session, tnt)
	if !aok {
		return "", false
	}

	// MakeDir（外部卷无隐式目录）+ 整流写 + 写后**大小复核**（对齐 writeExternalSettle 的
	// 写入形态，并补一道可命中的落地验证）。
	//
	// **内容正确性**由 `prepareMergedTemp` 在转存前已全文件校验保证（staging 内容 == 客户端
	// 声明的 FileChecksum）——此处不再重算一遍源流哈希（那是同一判据的重复实现，且重算的
	// 是「送出去的字」而非「存下来的字节」，对静默损坏无鉴别力）。外部卷的**静默损坏**
	// （写入成功但字节被改）由**可信卷 sidecar 在读侧**逐块校验 fail-closed（本写面与普通
	// 上传外部卷同一 trusted.Guard(Wrap) 链，写侧恒生成 meta；见 docs/config.md「可信卷」）。
	// rel 带 user/ 前缀（与 writeExternalSettle 同一传入口径：Sink 实现负责 owner 前缀/
	// 键空间映射，域侧不自行剥离）。
	if !s.ensureExternalDir(ctx, w, sink, rel) {
		return "", false
	}

	// **有界重试（生产可用性，2026-10-22）**：外部卷转存（网盘慢速/瞬时抖动/账本瞬时降级）
	// 是**瞬时故障**——数据（staging）完好，重试即可自愈，不应一次失败直接 500 让客户端
	// 干等/重传。每次重试前**先清理已写入的残骸**（避免目标已存在语义下重试被永久阻断）。
	// **最大 10 次**（用户 2026-10-22 指定），退避 1s→2s→…→2^9s 封顶。
	for attempt := range externalTransferMaxAttempts {
		if attempt > 0 && !s.waitBeforeRetry(ctx, w, sink, rel, attempt) {
			return "", false
		}
		if err := s.attemptExternalTransfer(ctx, session, rel, abs, sink, wd); err != nil {
			s.rt.logger().Warn("外部卷转存未成功（将重试）", "file_name", session.Filename,
				"attempt", attempt+1, "error", err)
			continue
		}
		// 结算（与普通外部上传同口径：卷自报物理足迹优先）。
		s.settleCompleteQuota(session, owner, rel, 0, nil)
		s.rt.logger().Info("外部卷分块上传完成（staging 转存）", "file_name", session.Filename,
			"checksum", shortid.ShortHash(session.FileChecksum), "size", session.TotalSize, "volume", session.Volume,
			"attempts", attempt+1)
		return session.FileChecksum, true
	}
	// 重试耗尽：会话与 staging 保留（可再 complete 重试），回 5xx。
	s.rt.logger().Error("外部卷保存文件失败（重试耗尽）", "file_name", session.Filename)
	s.recordCompleteUploadIOFailure(session, start)
	s.sendJSON(w, ChunkCompleteResponse{Success: false, Message: errMsgSaveFailed}, http.StatusInternalServerError)
	return "", false
}

// ensureExternalDir 确保外部卷目标目录存在（外部卷无隐式目录语义）。失败已回包，返回 false。
func (s *Service) ensureExternalDir(ctx context.Context, w http.ResponseWriter, sink UploadSink, rel string) bool {
	dir := path.Dir(rel)
	if derr := sink.MakeDir(ctx, dir); derr != nil {
		// **必须区分「已存在且完整」与「已存在但残缺」**：不能只看 ErrExist 就放行
		// （半途残留的目录/缺目录 meta 会让后续写入落在不完整结构上）。只有 Stat 确认该
		// 路径**确实可读存在**才视为目标达成；否则带详情失败，由上层清理后重试。
		if _, exists, serr := sink.Stat(ctx, dir); serr == nil && exists {
			s.rt.logger().Info("外部卷目标目录已存在（Stat 确认可读，视为达成）", "dir", dir)
			return true
		}
		// **必须带出详情**：此前只回「创建目录失败」⇒ 生产故障无法定位（实测多条上传因此
		// 只看到无信息量的 500）。
		s.rt.logger().Warn("外部卷创建目标目录失败", "dir", dir, "error", derr)
		// **暂时不可写（索引重建中）⇒ 503 + Retry-After**，而不是 500：这是可重试状态，
		// 500 会被监控当故障、也会让客户端放弃重试（2026-12-05 真机实测）。
		if errors.Is(derr, syncpkg.ErrVolumeBusy) {
			w.Header().Set("Retry-After", volumeBusyRetryAfterValue)
			s.sendJSON(w, ChunkCompleteResponse{Success: false,
				Message: errMsgCreateDirFailed + ": " + derr.Error()}, http.StatusServiceUnavailable)
			return false
		}
		s.sendJSON(w, ChunkCompleteResponse{Success: false,
			Message: errMsgCreateDirFailed + ": " + derr.Error()}, http.StatusInternalServerError)
		return false
	}
	return true
}

// externalTransferMaxAttempts / externalTransferBaseDelay 是外部卷转存的有界重试预算。
// 10 次（用户 2026-10-22 指定）；退避 1s→2s→…→2^9s 封顶。
const (
	externalTransferMaxAttempts = 10
	externalTransferBaseDelay   = time.Second
)

// waitBeforeRetry 重试前清理残骸并退避等待（ctx 取消即放弃）。返回 false = 已回包（放弃）。
func (s *Service) waitBeforeRetry(ctx context.Context, w http.ResponseWriter, sink UploadSink, rel string, attempt int) bool {
	_ = sink.Remove(ctx, rel)
	select {
	case <-ctx.Done():
		s.sendJSON(w, ChunkCompleteResponse{Success: false, Message: errMsgSaveFailed}, http.StatusInternalServerError)
		return false
	default:
	}
	// 退避经注入的 sleep（生产 = time.Sleep；测试 = 0 等待 ⇒ 用例瞬时完成）。
	s.rt.retrySleepFn()(externalTransferBaseDelay << attempt)
	return true
}

// attemptExternalTransfer 执行一次转存尝试：整流写 + 写后大小复核（不符即删产物）。
// 返回 error = 本次未成功（调用方按重试预算继续）。
//
// 中间态收敛（C1 修复，任务 15 审查）：转存源就是本地已校验的整文件，**经写面的
// `sync.StagedPathReuse` 能力**（`WriteFromStagedPath`）交付——这是各处理层（trusted
// 的 sidecar、secretdata 的加密）语义正确的通道。**绝不**把路径放进 ctx
// （`WithStagedLocalPath`）：ctx 会被内层写面原样继承（`trusted` 写 `.meta` sidecar、
// `secretdata` 上传密文块都用同一 ctx）⇒ 会把明文 staging 文件误当作它们的内容。
// 写面未实现该能力 ⇒ 回落 `WriteFile`（读流），并且**不带**任何 staged ctx。
func (s *Service) attemptExternalTransfer(ctx context.Context, session *ChunkedUploadSession, rel, abs string, sink UploadSink, wd writeDigest) error {
	// 片 3（2026-10-26）：外部卷转存把 init 携带的 meta_extra 经 ctx 透传给写面
	// （trusted/secretdata 写 meta 时合并），修「外部卷分块上传丢 extra」。未携带 = 零回归。
	ctx = syncpkg.WithUploadMetaExtra(ctx, session.MetaExtra)
	if werr := s.writeExternalSource(ctx, rel, abs, sink, session); werr != nil {
		return werr
	}
	sz, exists, serr := sink.Stat(ctx, rel)
	if serr != nil || !exists || sz != session.TotalSize {
		_ = sink.Remove(ctx, rel)
		return fmt.Errorf("写后大小复核失败：want=%d got=%d exists=%v err=%v", session.TotalSize, sz, exists, serr)
	}
	// **写后内容校验**（2026-12-03，与单次上传同一收口）：此前这里只比**大小**，而
	// 「staging 已校验」只证明**送出去的字**对，不证明**存下来的字节**对（后端静默损坏/截断
	// 补齐）。有低成本能力（baidupcs md5/block_list、可信卷 sidecar）时校验目标内容；
	// 不符 ⇒ 删目标 + 失败（重试预算内重传）。无能力/超限 ⇒ 按未校验放行（不计失败）。
	if verr := s.verifyWrittenTargetBySink(ctx, sink, rel, wd, s.rt.logger()); verr != nil {
		_ = sink.Remove(ctx, rel)
		return fmt.Errorf("写后内容校验失败: %w", verr)
	}
	return nil
}

// writeExternalSource 把已校验的 staging 整文件交付给外部卷写面：
//   - 写面实现 `sync.StagedPathReuse` ⇒ 直接以该路径为源（零额外拷贝）；
//   - 否则读流经 `WriteFile`（**不**携带 staged ctx）。
//
// stagedPath 只读，生命周期归本会话（清理时删除）。
func (s *Service) writeExternalSource(ctx context.Context, rel, stagedPath string, sink UploadSink, session *ChunkedUploadSession) error {
	if sp, ok := sink.(syncpkg.StagedPathReuse); ok {
		err := sp.WriteFromStagedPath(ctx, rel, stagedPath, session.TotalSize, session.FileModTime)
		if err == nil {
			return nil
		}
		// 写面自述不支持（如底层 FS 无该能力）⇒ 回落流式；其余错误按本次失败（重试预算）。
		if !errors.Is(err, syncpkg.ErrUnsupported) {
			return err
		}
	}
	f, ferr := os.Open(stagedPath)
	if ferr != nil {
		return ferr
	}
	defer func() { _ = f.Close() }()
	return sink.WriteFile(ctx, rel, f, session.TotalSize, session.FileModTime)
}

// externalSinkForSession 按会话目标卷解析外部卷写面（UploadSink）。
// 装配层经 routeUpload（RouteTarget）在 init 定卷时已注入 Sink；但 complete 可能在进程
// 重启之后（断点续传）——会话里不能存接口 ⇒ 按 session.Volume 经装配层可选能力
// `ExternalSinkSource` 重新解析（门禁 R2：域侧不直接 import registry/sync）。
// 未装配该能力 / 卷非外部 / 未知卷 → nil（调用方 fail-closed）。
func (s *Service) externalSinkForSession(session *ChunkedUploadSession, owner string) UploadSink {
	if session == nil || session.Volume == "" {
		return nil
	}
	return s.rt.externalSinkFor(owner, session.Volume)
}

// sendCompleteMergeError 处理 prepareMergedTemp 的错误：err 为 nil 时返回 false（调用方
// 继续）；已回包时返回 true。全文件校验失败且已定位坏分片 → 400 + mismatch_chunks；
// IO/内部错误 → 500。
func (s *Service) sendCompleteMergeError(w http.ResponseWriter, uploadID string, session *ChunkedUploadSession, mismatch []int, err error) bool {
	if err == nil {
		return false
	}
	// 全文件校验失败且已定位坏分片 → 400 + mismatch_chunks；IO/内部错误 → 500。
	if mismatch != nil {
		s.rt.logger().Warn("complete 校验失败，客户端按 mismatch_chunks 重传坏分片",
			"upload_id", uploadID, "file_name", session.Filename, "mismatch", mismatch)
		s.sendJSON(w, ChunkCompleteResponse{
			Success:        false,
			Filename:       session.Filename,
			Message:        fmt.Sprintf("%d 个分片校验失败，请重传这些分片后再次完成", len(mismatch)),
			MismatchChunks: mismatch,
		}, http.StatusBadRequest)
		return true
	}
	s.rt.logger().Error("合并分块失败", "upload_id", uploadID, "file_name", session.Filename, "error", err)
	s.sendJSON(w, ChunkCompleteResponse{Success: false, Message: "合并文件失败"}, http.StatusInternalServerError)
	return true
}

// backupCompleteVersion 覆盖写（versioning enabled + 目标存同名旧文件）先备份版本：
// SaveVersion 把旧文件复制进 version 桶（version 桶 Scope 记账），不改 user 桶 committed；
// 失败 best-effort。同时捕获目标旧大小 prev（rename 前 stat；新文件场景 old=0）。
// 返回 overwrote（是否实际保存了版本）与 prev（覆盖写 Adjust 差分用）。
func (s *Service) backupCompleteVersion(ctx context.Context, tnt *storage.Tenant, rel, owner, filename string) (overwrote bool, prev int64) {
	if rel != "" && tnt != nil && tnt.Root() != nil {
		if s.rt.versioningEnabled() {
			if _, sErr := tnt.Root().Stat(rel); sErr == nil {
				if _, vErr := s.SaveVersion(ctx, strings.TrimPrefix(rel, "user/"), tnt, owner); vErr != nil {
					s.rt.logger().Warn("保存文件版本失败", "file_name", filename, "error", vErr)
				} else {
					overwrote = true
				}
			}
		}
		// rename 前 stat 旧文件大小（覆盖写）；新文件场景 old=0。
		if st, statErr := tnt.Root().Stat(rel); statErr == nil {
			prev = st.Size()
			// **与结算同源**（独立复审「释放≠结算」类根治，2026-10-18）：`prev` 会进
			// `Adjust(prev,total)`/`ReleaseUsage(prev)`，而写入侧结算按**卷自报实测足迹** ⇒ 用
			// `Stat` 尺寸对 secretdata 会每次覆盖写泄漏 (足迹 − 逻辑) 的幽灵占用。改名之前取足迹。
			// 键须剥 `user/` 前缀（能力查询口径 = 用户可见路径，与 `settleSize`/`completeCharge`
			// 一致；带前缀会解析成 `<owner>/user/user/…` ⇒ 查不到 ⇒ 静默回落 Stat，缺陷复现）。
			prev = s.releaseChargeFor(volumeNameForTenant(s.rt.volSet(), tnt), owner, strings.TrimPrefix(rel, "user/"), prev)
		}
	}
	return overwrote, prev
}

// settleCompleteQuota 合并成功后的配额对账（I1）：user 桶 Scope 把 init 预留 Commit 成
// committed（新文件大小），覆盖写再 ReleaseUsage(old) 释放已无磁盘实体的旧文件字节；
// 卷容量池双账本结算（新文件 Commit(total) / 覆盖写 Adjust(prev,total) 差分收敛 +
// 释放预留）。Release 原子生效一次——CompleteSession 后 CleanupSessionAfter 删除会话时
// 的额外 Release/Commit 为空操作。
func (s *Service) settleCompleteQuota(session *ChunkedUploadSession, owner, rel string, prev int64, tnt *storage.Tenant) {
	// **口径必须与写入侧同源**（`settleSize`）：卷自报实测足迹优先，公式折算仅作能力缺失回落。
	// 历史缺口：此处原用 `physicalCharge(root, session.TotalSize)`（**公式**）结算，而释放侧
	// `prev` 走 `releaseChargeFor`（**足迹**优先）⇒ 对 secretdata 这类封装卷，公式覆盖不到 meta
	// blob pad / XOR parity ⇒ 账本**低于**真实占用（owner 配额与卷容量池虚低 ⇒ 可超限，不安全方向）；
	// 外部卷目标调用点更彻底——传 `tnt=nil` ⇒ `root=nil` ⇒ 公式退化为恒等 ⇒ 与物理口径完全脱钩。
	// 按**目标卷**（`session.Volume`）而非租户根判定，使外部卷目标同样按足迹结算。
	total := s.completeCharge(session, owner, rel, tnt)
	if scope := s.rt.quotaScope(owner, rel); scope != nil {
		if session.Reservation != nil {
			// 先提交新文件字节（reserved → committed），再释放旧文件字节。
			session.Reservation.Commit(total)
			session.Reservation = nil
		}
		if prev > 0 {
			// 覆盖写：rename 已原子替换，旧文件字节从磁盘消失 → ReleaseUsage(old)。
			scope.ReleaseUsage(prev)
		}
	}
	// 卷容量池双账本结算（AD-7，routeUpload 双预留之一）：新文件 Commit(total)；
	// 覆盖写 Adjust(prev, total) 差分收敛 + 释放预留（与 write.go 单次上传的 UploadRoute.Commit
	// 语义一致，
	// 防卷池 Usage 虚高/路由误判）。
	if session.Pool != nil && session.PoolRes != nil {
		if prev > 0 {
			session.Pool.Adjust(prev, total)
			session.PoolRes.Release()
		} else {
			session.PoolRes.Commit(total)
		}
		session.Pool = nil
		session.PoolRes = nil
	}
}

// completeCharge 返回分块 complete 结算应记的**物理**字节——**唯一口径入口**（与 `settleSize`
// 同源）：① 目标卷自报**实测足迹**优先（`physChargeFor`——secretdata 的 meta pad/parity 无法由
// 逻辑长度推出）；② 回落公式 `physicalCharge(root, TotalSize)`（加密本地卷；能力缺失时的既有行为）。
//
// 卷名取 `session.Volume`（**目标卷**）：外部卷目标没有本地租户（调用点 `tnt=nil`），若按
// `tnt.Root()` 判定将退化为恒等（`root=nil`）⇒ 与物理口径脱钩。
//
// `rel` 是 user 桶相对路径（含 `user/` 前缀，见 `Tenant.UserRel`），而足迹能力的查询键是
// **用户可见路径**（不含 `user/`）——与 `settleSize`/`releaseChargeFor` 同口径，故此处剥前缀。
func (s *Service) completeCharge(session *ChunkedUploadSession, owner, rel string, tnt *storage.Tenant) int64 {
	if n, ok := s.physChargeFor(session.Volume, owner, strings.TrimPrefix(rel, "user/")); ok {
		return n
	}
	var root *storage.Root
	if tnt != nil {
		root = tnt.Root()
	}
	return physicalCharge(root, session.TotalSize)
}

// prepareMergedTemp 在 complete 期对临时名做全文件校验（== file_checksum）并逐分片准确
// 报告 mismatch。校验通过返回 (nil, nil)；全文件校验失败返回 (mismatchList, err)；
// 临时文件被外部删除/不可读返回 (mismatchList, err)（findMismatchChunks 对缺失返回全部分片
// mismatch → 调用方按 400 返回 mismatch_chunks，客户端整文件重传，而非 500 永久挂起）。
// 做法：持 LockChunkMerge 排他（防 chunk 并发 seek 写）后单遍哈希整临时文件比对
// file_checksum —— 不匹配再逐分片 seek 重算（带长度语义 offset=i*ChunkSize、length=
// chunkLenAt，与写侧/恢复侧一致）→ 精确定位坏分片 → ClearChunksReceived 落盘 bitmap
// （status 亦反映需重传列表）。不复用上传期的独立 .chunk 文件（任务 4 起不存在）。
func (s *Service) prepareMergedTemp(ctx context.Context, store *UploadStore, tnt *storage.Tenant, session *ChunkedUploadSession) ([]int, writeDigest, error) {
	if tnt == nil || tnt.Root() == nil || session.TempPath == "" {
		return nil, writeDigest{}, fmt.Errorf("会话缺少在途临时文件，无法完成上传")
	}
	unlockMerge := store.LockChunkMerge(session.UploadID)
	defer unlockMerge()

	src, err := s.openSessionTemp(tnt, session)
	if err != nil {
		// 任务 8 M-3：临时文件缺失/不可读 → findMismatchChunks 返回全部分片 index（客户端
		// 整文件重传），而非 500（临时名命中 isInflightTempName 不入列表，此处按 mismatch 显式化）。
		if os.IsNotExist(err) {
			return allMismatchIndices(session), writeDigest{}, err
		}
		return nil, writeDigest{}, fmt.Errorf("打开在途临时文件失败: %w", err)
	}
	defer src.Close()

	// 单遍整文件哈希。ctx 由 WithoutCancel 派生，永不 cancel；保守检查保留。
	dg := syncpkg.NewWriteDigest()
	if _, err := io.Copy(dg.Writer(), src); err != nil {
		select {
		case <-ctx.Done():
			return nil, writeDigest{}, ctx.Err()
		default:
		}
		return nil, writeDigest{}, fmt.Errorf("读取在途临时文件失败: %w", err)
	}
	shaHex, md5Hex, blocks, total := dg.Result()
	if shaHex == session.FileChecksum {
		// 全文件校验通过：把三摘要一并交回（写后校验用它做 baidupcs md5/block_list 对账）。
		return nil, writeDigest{SHA256: shaHex, MD5: md5Hex, BlockMD5s: blocks, Size: total}, nil
	}

	// 全文件校验失败：逐分片 seek 重算 mismatch（I-2：重叠/越界写坏单片被精确定位）。
	mismatch := store.findMismatchChunks(session)
	if len(mismatch) == 0 {
		// 理论不可达（整文件哈希不同但每个分片哈希都匹配），防御：全部视为 mismatch。
		mismatch = allMismatchIndices(session)
	}
	// 落盘 bitmap：坏分片清位（重复 complete 仍返回同样的 mismatch；status 反映需重传）。
	if err := store.ClearChunksReceived(session.UploadID, mismatch); err != nil {
		s.rt.logger().Error("complete mismatch 清位失败", "upload_id", session.UploadID, "error", err)
	}
	return mismatch, writeDigest{}, fmt.Errorf("分块校验失败：%d 个分片不匹配", len(mismatch))
}

// sendUploadRouteError 把 RouteUpload 返回的错误映射为 HTTP 响应（403/409/507/400）。
// 非 HTTPError 视为内部错误（500）。
//
// 与 pkg/server.sendUploadRouteError 语义一致（同状态码、同文案来源、同日志级别）；
// 装配层已把 *routeError 映射为 HTTPError（见 service.go 的 HTTPError）。
func (s *Service) sendUploadRouteError(w http.ResponseWriter, r *http.Request, remotePath string, err error) {
	if he, ok := errors.AsType[*HTTPError](err); ok {
		s.rt.logger().WarnContext(r.Context(), "上传卷路由拒绝", "file_name", remotePath, "status", he.Status, "reason", err.Error())
		s.sendJSON(w, UploadResponse{Success: false, Message: he.Message}, he.Status)
		return
	}
	s.rt.logger().ErrorContext(r.Context(), "上传卷路由失败", "file_name", remotePath, "error", err.Error())
	s.sendJSON(w, UploadResponse{Success: false, Message: errMsgSaveFailed}, http.StatusInternalServerError)
}

// encryptFinalizeRoot 把**在途明文**临时文件（可续传的分片暂存）以 at-rest 加密语义写入
// rel，并删除临时文件。用于加密卷的分块上传 finalize：GCM 是流式格式，分片随机定位写
// 不可行，故分片阶段保持明文暂存、落位时单遍加密（峰值 ≈ 明文+密文，与整文件原子写同量级）。
// 写失败时不留半截目标（删除 rel），临时文件保留（调用方可重试）。
func encryptFinalizeRoot(root *storage.Root, tmpRel, rel string) error {
	src, err := root.Open(tmpRel)
	if err != nil {
		return fmt.Errorf("打开在途文件: %w", err)
	}
	defer func() { _ = src.Close() }()
	w, werr := root.OpenFileEncrypted(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if werr != nil {
		return fmt.Errorf("创建加密封装目标: %w", werr)
	}
	if _, cerr := io.Copy(w, src); cerr != nil {
		_ = w.Close()
		_ = root.Remove(rel)
		return fmt.Errorf("加密落位: %w", cerr)
	}
	if cerr := w.Close(); cerr != nil {
		_ = root.Remove(rel)
		return fmt.Errorf("加密落位收尾: %w", cerr)
	}
	return root.Remove(tmpRel)
}

// validateInitMetaExtra 校验 init 请求携带的 meta_extra（A/B/C 档）。
// 返回 false 表示已回 400（fail-closed：不合法不落盘）。
// 客户端收到 400 应「重试时不带 meta_extra」再走 PUT /api/files/meta 二次补录。
func (s *Service) validateInitMetaExtra(w http.ResponseWriter, req *ChunkedInitRequest) bool {
	if len(req.MetaExtra) == 0 {
		return true
	}
	req.MetaExtra = meta.TrimExtra(req.MetaExtra)
	if verr := meta.ValidateExtraLimit(req.MetaExtra, s.rt.metaExtraLimit()); verr != nil {
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: "meta_extra 无效: " + verr.Error()}, http.StatusBadRequest)
		return false
	}
	return true
}

// initUploadContext 取 init 的 owner/per-tenant UploadStore/目标 rel（fail-closed 500/400）。
// 返回 ok=false 表示已回包。
func (s *Service) initUploadContext(w http.ResponseWriter, r *http.Request, req *ChunkedInitRequest) (string, *UploadStore, *storage.Tenant, string, bool) {
	owner := s.rt.actorOf(r)
	store := s.rt.uploadStore(owner)
	if store == nil {
		s.rt.logger().Error("获取 per-tenant UploadStore 失败", "owner", owner)
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: errMsgCreateSession}, http.StatusInternalServerError)
		return "", nil, nil, "", false
	}
	defTnt := s.rt.tenantOf(owner)
	if defTnt == nil || defTnt.Root() == nil {
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: errMsgInvalidPath}, http.StatusBadRequest)
		return "", nil, nil, "", false
	}
	rel, ok := defTnt.UserRel(req.Filename)
	if !ok {
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: errMsgInvalidFilename}, http.StatusBadRequest)
		return "", nil, nil, "", false
	}
	return owner, store, defTnt, rel, true
}
