// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_upload_session.go 承载分块上传的**会话与临时文件**：initNewSession、
// 临时文件创建/打开、孤儿回滚与暂存发布。
package files

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/cocomhub/sproxy/internal/shortid"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// initNewSession 对新会话执行路由预留（routeUpload 定卷 + 双 TryReserve / P5 回退预留）
// 与在途整临时文件创建（O_EXCL + Truncate 预占位）。任一失败清理会话并回 4xx/5xx，
// 返回 false；发布结果校验失败（会话已被并发删除/接管）→ 整体回滚（abortInitOrphanRollback）。
func (s *Service) initNewSession(ctx context.Context, i *chunkedInit, session *ChunkedUploadSession, req *ChunkedInitRequest) bool {
	route, routeErr := s.rt.routeUpload(ctx, i.owner, i.rel, i.explicitVol, req.TotalSize, i.forceHomeVol)
	if routeErr != nil {
		i.store.cleanupSessionIfCurrent(session.UploadID, session)
		s.sendUploadRouteError(i.w, i.r, req.Filename, routeErr)
		return false
	}
	// 外部卷目标（2026-10-22 缺陷修复）——route.Sink 非 nil 但 Tenant nil（外部卷无本地根）：
	// 分块内容落**默认卷** staging（sessionStagingTenant），complete 校验通过后经 Sink 转存。
	tnt := s.sessionStagingTenant(i.owner, route)
	if tnt == nil || tnt.Root() == nil {
		route.Release()
		i.store.cleanupSessionIfCurrent(session.UploadID, session)
		s.sendJSON(i.w, ChunkedInitResponse{Success: false, Message: errMsgInvalidPath}, http.StatusBadRequest)
		return false
	}
	// 定卷/预留写回 i.store 持有的会话对象：必须经锁内 setter（该对象会被并发请求经
	// GetSession/PersistNow 整结构深拷贝，直接改字段即数据竞争，审计 C-8）。
	// 三处发布均走**身份门控** setter（按注册世代判定「表内该 id 仍是本次注册的会话」）：
	// 同 id 已被新会话接管时返回 false，避免把本次状态发布到接管会话上
	// （RV9-CHUNK-FINAL Q7）。
	routePublished := i.store.setSessionRouteIfCurrent(session, route.VolumeName, route.ScopeRes, route.Pool, route.PoolRes)
	// 外部卷目标（route.Sink 非 nil 且无本地租户）：分块内容落点钉在**默认卷**（本地 staging），
	// 使 temp 解析（tenantRootForStaging）定位到 staging 租户根。本地卷目标 StagingVolume 空
	// （= 目标卷，零回归）。默认卷名经装配层注入的卷集合取（与其它卷名解析同源）。
	stagingPublished := s.publishExternalStaging(i, session, route)
	// p5Reserved/p5Published 记录 P5 回退预留的字节数与登记结果（供发布失败时回滚；
	// 未走 P5 分支时 p5Published 恒为 true、p5Reserved 为 0）。
	var p5Reserved int64
	p5Published := true
	if route.ScopeRes == nil && s.rt.storageManager() != nil {
		// P5 回退：quota 未装配（route.ScopeRes nil，volSet nil 旧装配 / globalPool nil）
		// 时回退旧 storageMgr 全局预留；未完成会话删除/过期时按 StorageMgrReserved 释放
		// （已完成会话不释放，见 DeleteSession）。
		reserved, published, ok := s.p5FallbackReserve(ctx, i.w, i.store, session, req)
		if !ok {
			return false
		}
		p5Reserved = reserved
		p5Published = published
	}

	// 创建在途整临时文件（user 桶 target 同目录，O_EXCL 防跨 worker 冲突），
	// Truncate(TotalSize) 预先占位；失败按 500，临时名未创建无需清理配额。
	// tempRel = user/<dir>/.inflight-<hash16>-<upload_id>.part（散列取 i.rel 全路径）。
	tempRel, tempPublished := s.createInitTempFile(i.w, i.store, session, tnt, i.rel)
	if tempRel == "" {
		return false
	}
	// 发布结果校验（审计 P2-2 + RV9-CHUNK-FINAL Q7）：三处**身份门控** setter 返回 false
	// ⇔ 本次 init 的会话已不在表中——已被并发删除（cancel / 过期清理）**或**同 id 已被新会话
	// 接管。两者都意味着 routeUpload 预留、P5 回退预留与刚创建的在途临时文件没有（属于本次的）
	// 会话登记 ⇒ 既不会被删除也不会被释放（永久孤儿）。fail-closed：回滚本次全部产物并回 409。
	// 注意「部分发布已生效」也必须整体回滚（route 已发布 → P5/temp 失败同样走本支）。
	if !routePublished || !p5Published || !tempPublished || !stagingPublished {
		releaseP5 := int64(0)
		if !p5Published {
			releaseP5 = p5Reserved
		}
		s.abortInitOrphanRollback(i, route, tnt, tempRel, releaseP5, req.Filename, session.UploadID)
		return false
	}
	return true
}

// p5FallbackReserve P5 回退预留：quota 未装配（route.ScopeRes nil）时回退旧 storageMgr
// 全局预留。返回 (reservedBytes, published)；失败已清理会话并回 507（ok=false）。
func (s *Service) p5FallbackReserve(ctx context.Context, w http.ResponseWriter, store *UploadStore, session *ChunkedUploadSession, req *ChunkedInitRequest) (int64, bool, bool) {
	if err := s.rt.storageManager().WaitReserveChunked(ctx, session.TotalSize); err != nil {
		store.cleanupSessionIfCurrent(session.UploadID, session)
		s.rt.logger().Warn("storage full, chunked upload rejected",
			"file_name", req.Filename,
			"total_size", session.TotalSize,
			"current_usage", s.rt.storageManager().Usage(),
			"max_bytes", s.rt.storageManager().MaxBytes(),
		)
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: "存储空间不足"}, http.StatusInsufficientStorage)
		return 0, false, false
	}
	// P5 回退预留登记：**未完成**会话删除/过期时按此释放（DeleteSession/cleanupExpired）；
	// 已完成会话不释放——temp 已 rename 为正式文件，字节仍在磁盘（见 DeleteSession）。
	return session.TotalSize, store.setSessionStorageMgrReservedIfCurrent(session, session.TotalSize), true
}

// createInitTempFile 创建在途整临时文件（user 桶 target 同目录，O_EXCL 防跨 worker 冲突，
// Truncate(TotalSize) 预先占位）并发布临时名（身份门控 setter）。返回 (tempRel,
// tempPublished)；失败已清理会话并回 500（tempRel 为空）。
func (s *Service) createInitTempFile(w http.ResponseWriter, store *UploadStore, session *ChunkedUploadSession, tnt *storage.Tenant, rel string) (string, bool) {
	// 创建在途整临时文件（user 桶 target 同目录，O_EXCL 防跨 worker 冲突），
	// Truncate(TotalSize) 预先占位；失败按 500，临时名未创建无需清理配额。
	// tempRel = user/<dir>/.inflight-<hash16>-<upload_id>.part（散列取 rel 全路径）。
	tempRel := TempRelForUser(session, rel)
	if tempRel == "" {
		s.rt.logger().Error("派生在途临时文件路径失败", "upload_id", session.UploadID, "file_name", session.Filename)
		store.cleanupSessionIfCurrent(session.UploadID, session)
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: errMsgCreateSession}, http.StatusInternalServerError)
		return "", false
	}
	// 确保临时名父目录存在（user/<dir> 桶目标同目录）。
	if err := tnt.Root().MkdirAll(filepath.Dir(tempRel), 0o755); err != nil {
		s.rt.logger().Error("创建在途临时文件父目录失败", "upload_id", session.UploadID, "error", err)
		store.cleanupSessionIfCurrent(session.UploadID, session)
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: errMsgCreateSession}, http.StatusInternalServerError)
		return "", false
	}
	tmpFile, err := tnt.Root().OpenFile(tempRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		s.rt.logger().Error("创建在途临时文件失败", "upload_id", session.UploadID, "error", err)
		store.cleanupSessionIfCurrent(session.UploadID, session)
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: errMsgCreateSession}, http.StatusInternalServerError)
		return "", false
	}
	if err := tmpFile.Truncate(session.TotalSize); err != nil {
		tmpFile.Close()
		_ = tnt.Root().Remove(tempRel)
		s.rt.logger().Error("预占在途临时文件失败", "upload_id", session.UploadID, "error", err)
		store.cleanupSessionIfCurrent(session.UploadID, session)
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: errMsgCreateSession}, http.StatusInternalServerError)
		return "", false
	}
	if err := tmpFile.Close(); err != nil {
		_ = tnt.Root().Remove(tempRel)
		s.rt.logger().Error("关闭在途临时文件失败", "upload_id", session.UploadID, "error", err)
		store.cleanupSessionIfCurrent(session.UploadID, session)
		s.sendJSON(w, ChunkedInitResponse{Success: false, Message: errMsgCreateSession}, http.StatusInternalServerError)
		return "", false
	}
	// 临时名发布同样走身份门控 setter（同上：并发读者会深拷贝会话）。
	tempPublished := store.setSessionTempPathIfCurrent(session, tempRel)
	// 回写 session.json 持久化 tempPath（重启后据此恢复续传）。
	// 同样走**身份门控**：会话已被接管时本请求已注定回滚 ⇒ 不去动**接管会话**的持久化文件；
	// 该情形随后会被下面的发布结果校验判定并回 409（回滚路径自带告警），故此处只记 Debug。
	if err := store.PersistNowIfCurrent(session); err != nil {
		if errors.Is(err, errSessionNotCurrent) {
			s.rt.logger().Debug("会话已被接管，跳过持久化在途临时文件路径", "upload_id", session.UploadID)
		} else {
			s.rt.logger().Warn("持久化在途临时文件路径失败", "upload_id", session.UploadID, "error", err)
		}
	}
	return tempRel, tempPublished
}

// abortInitOrphanRollback 回滚「已无会话登记」的 init 遗留产物：删除刚创建的在途临时文件、
// 归还本次定卷/容量预留（以及从未登记进会话的 P5 回退预留），最后以 409 让客户端重新初始化。
//
// 审计背景（#304 复核 P2-2 登记项）：init 的三处**身份门控** setter 在会话被并发删除（cancel /
// 过期清理）**或同 id 已被新会话接管**（世代不同，见 setSessionRouteIfCurrent）时返回 false，
// 而原实现忽略返回值 ⇒ routeUpload 的预留与在途临时文件都没有任何清理路径（既不删除也不释放），
// 且仍对客户端回 200 Success:true。
// **不得**在此调用 DeleteSession(uploadID)：该 id 可能已被新会话接管（审计 C-7 同类身份问题），
// 按 id 删除会误删新会话的目录与临时名。
// 同理，**在途临时文件的删除也必须过身份闸门**（RV9-CHUNK-FINAL F-2）：临时名只依赖
// (rel, uploadID) ⇒ 同 id 复用即同路径；若该 id 已被新会话接管且它记录的在途临时名正是 tempRel，
// 则该文件已属于新会话，按路径删除会让新会话的 session.json 指向消失的临时名（叠加审计 C-2
// 的「temp 丢失不可修复」会拖到 TTL）。
// releaseP5 只在「P5 回退预留从未登记进会话」时非 0：ReleaseChunked 是直接累减（非幂等），
// 已登记的预留由会话删除负责归还，重复归还会让容量账少算。
func (s *Service) abortInitOrphanRollback(i *chunkedInit, route UploadRoute, tnt *storage.Tenant, tempRel string, releaseP5 int64, filename, uploadID string) {
	if tempRel != "" && tnt != nil && tnt.Root() != nil {
		// 身份闸门：当前会话记录的临时名与 tempRel 相同时，该文件归新会话所有 ⇒ 跳过删除。
		// 判据用「记录值与路径」而非按 id 删：新会话可能尚未发布 TempPath（此时文件仍是本次
		// 遗留的孤儿，删除它是安全的，且能避免残留件阻断新会话的 O_EXCL 创建）。
		// 判定与删除在**同一次 us.mu.RLock 内**完成（RemoveUnclaimedTemp）：若先取副本、放锁后再删，
		// 两拍之间新会话可能恰好发布同一 TempPath，就会删掉它的在途文件（RV9-CHUNK-FINAL 建议①）。
		claimed, rmErr := i.store.RemoveUnclaimedTemp(uploadID, tempRel, func() error {
			return tnt.Root().Remove(tempRel)
		})
		switch {
		case claimed:
			s.rt.logger().Warn("回滚 init 遗留产物：该 id 已由新会话接管同一在途临时名，跳过删除",
				"file_name", filename, "upload_id", shortid.ShortHash(uploadID))
		case rmErr != nil && !os.IsNotExist(rmErr):
			s.rt.logger().Warn("回滚 init 遗留产物：删除在途临时文件失败", "upload_id", uploadID, "error", rmErr)
		}
	}
	route.Release()
	if releaseP5 > 0 {
		if sm := s.rt.storageManager(); sm != nil {
			sm.ReleaseChunked(releaseP5)
		}
	}
	s.rt.logger().Warn("init 期间会话已被并发删除，已回滚定卷/容量预留与在途临时文件",
		"file_name", filename, "upload_id", shortid.ShortHash(uploadID),
		"temp_created", tempRel != "", "p5_released_bytes", releaseP5)
	s.sendJSON(i.w, ChunkedInitResponse{Success: false, Message: "上传会话已被并发取消，请重新初始化"}, http.StatusConflict)
}

// TempRelForUser 生成租户 user 桶内分块在途整文件的存储根相对路径：
// user/<dir>/.inflight-<sha256(rel)前16hex>-<upload_id>.part，与正式名同目录。
// rel 为 tnt.UserRel(filename) 结果（user/... 相对路径）；inflightTempName 对 rel 取散列
// 并拼 uploadID 段，返回段名安全（散列 + uploadID 均无非法字符）。dir 由 filepath.Dir
// 导出（rel 内路径段已由 UserRel 校验合法）；返回空串表示非法 rel。
func TempRelForUser(session *ChunkedUploadSession, rel string) string {
	userRel := strings.TrimPrefix(rel, "user/")
	dir := filepath.Dir(filepath.FromSlash(userRel))
	if dir == "." {
		dir = ""
	}
	tempName := InflightTempName(rel, session.UploadID)
	if dir == "" {
		return "user/" + tempName
	}
	return "user/" + filepath.ToSlash(dir) + "/" + tempName
}

// chunkLenAt 返回会话中第 i 个分片的实际长度（末片可能短于 chunk_size）。
func chunkLenAt(session *ChunkedUploadSession, i int) int64 {
	offset := int64(i) * session.ChunkSize
	if offset >= session.TotalSize {
		return 0
	}
	if remaining := session.TotalSize - offset; remaining < session.ChunkSize {
		return remaining
	}
	return session.ChunkSize
}

// openSessionTemp 打开会话的在途整临时文件（绝对路径，root.OpenFile 相对保证不逃逸）。
// 只读（供 complete 全文件读取与恢复校验）；写入由 chunk 写路径单独以 O_WRONLY 打开。
func (s *Service) openSessionTemp(tnt *storage.Tenant, session *ChunkedUploadSession) (*os.File, error) {
	abs, ok := tnt.Root().Abs(session.TempPath)
	if !ok {
		return nil, fmt.Errorf("在途临时文件路径越界: %s", session.TempPath)
	}
	return os.Open(abs)
}

// openSessionTempWrite 打开会话在途整临时文件用于 seek 直写（O_WRONLY）。
func (s *Service) openSessionTempWrite(tnt *storage.Tenant, session *ChunkedUploadSession) (*os.File, error) {
	abs, ok := tnt.Root().Abs(session.TempPath)
	if !ok {
		return nil, fmt.Errorf("在途临时文件路径越界: %s", session.TempPath)
	}
	return os.OpenFile(abs, os.O_WRONLY, 0)
}
