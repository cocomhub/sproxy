// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_status.go 承载分块上传的**查询面**：会话列表/详情、按文件名查在途/已存在、进度。
package files

import (
	"fmt"
	"net/http"

	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// UploadSessions 列出所有未完成上传会话的元信息。
// 归一为 {success:true, sessions:[{upload_id,filename,total_size,received_count,total_chunks,file_checksum,file_mod_time,status}]}。
// 已完成会话（Completed=true，complete 后 CleanupSessionAfter 延迟清理前的窗口）不列出，
// 故 status 恒为 "uploading"（取值域 uploading|completed，completed 在此被 handler 过滤）。
func (s *Service) UploadSessions(w http.ResponseWriter, r *http.Request) {
	// per-tenant store 的 ListSessions() 天然只含本租户会话，无需 owner 过滤。
	owner := s.rt.actorOf(r)
	store := s.rt.uploadStore(owner)
	if store == nil {
		s.sendJSON(w, ChunkSessionsResponse{Success: true, Sessions: []UploadSessionInfo{}}, http.StatusOK)
		return
	}
	meta := store.ListSessions()
	sessions := make([]UploadSessionInfo, 0, len(meta))
	for _, m := range meta {
		if m.Completed {
			continue
		}
		info := UploadSessionInfo{
			UploadID:      m.UploadID,
			Filename:      m.Filename,
			TotalSize:     m.TotalSize,
			ReceivedCount: m.ReceivedCount,
			TotalChunks:   m.TotalChunks,
			FileChecksum:  m.FileChecksum,
			FileModTime:   m.FileModTime,
			Status:        "uploading",
		}
		sessions = append(sessions, info)
	}
	s.sendJSON(w, ChunkSessionsResponse{Success: true, Sessions: sessions}, http.StatusOK)
}

// UploadStatus 查询上传会话状态。
func (s *Service) UploadStatus(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	uploadID := params.Get("upload_id")
	filename := params.Get("filename")
	owner := s.rt.actorOf(r)

	// 1. 按 upload_id 查 session（per-tenant store，天然只含本租户会话）
	if uploadID != "" {
		if s.lookupUploadIDStatus(w, owner, uploadID, filename) {
			return
		}
	}

	// 2. 按 filename 查找未完成的 session（本租户作用域）
	if filename != "" {
		if s.lookupFilenameStatus(w, owner, filename) {
			return
		}
	}

	// 什么都没找到
	s.sendJSON(w, ChunkStatusResponse{Success: false, Message: "未找到文件或上传会话"}, http.StatusNotFound)
}

// lookupUploadIDStatus 按 upload_id 查询上传会话状态。返回 true 表示已处理请求。
func (s *Service) lookupUploadIDStatus(w http.ResponseWriter, owner, uploadID, filename string) bool {
	store := s.rt.uploadStore(owner)
	if store == nil {
		if filename == "" {
			s.sendJSON(w, ChunkStatusResponse{Success: false, Message: errMsgUploadIDNotFound}, http.StatusNotFound)
			return true
		}
		return false
	}
	session := store.GetSession(uploadID)
	if session != nil {
		missing := MissingChunks(session)
		resp := ChunkStatusResponse{
			Success:       true,
			UploadID:      session.UploadID,
			ReceivedCount: len(session.ReceivedChunks) - len(missing),
			TotalChunks:   session.TotalChunks,
			MissingChunks: missing,
			Completed:     session.Completed,
			FileChecksum:  session.FileChecksum,
			Filename:      session.Filename,
			Message:       fmt.Sprintf("会话%d/%d分块已接收", len(session.ReceivedChunks)-len(missing), session.TotalChunks),
		}
		// 服务端写入阶段进度（二期 T4，2026-11-10）：会话分块只反映「客户端→sproxy」段；
		// 写入阶段（加密 / 远端卷上传）由进度注册表提供（卷层经 pkg/sync 回调上报）。
		// 注册表键是**写入层口径的逻辑路径**（`tnt.UserRel` → `user/<rel>`）；会话 Filename 与
		// URL filename 都是用户可见路径（无 `user/` 前缀），须先归一再查（两个都试）。
		s.fillStageProgress(&resp, s.progressRel(owner, session.Filename), s.progressRel(owner, filename))
		s.sendJSON(w, resp, http.StatusOK)
		return true
	}
	// upload_id 存在但 session 不存在
	if filename == "" {
		s.sendJSON(w, ChunkStatusResponse{Success: false, Message: errMsgUploadIDNotFound}, http.StatusNotFound)
		return true
	}
	return false
}

// lookupFilenameStatus 按 filename 查找上传会话 / 已存在文件 / 进行中的服务端写入进度。
// 返回 true 表示已处理请求。
func (s *Service) lookupFilenameStatus(w http.ResponseWriter, owner, filename string) bool {
	// 防御性校验：防止路径穿越
	if _, err := pathguard.ValidateFilePath(filename); err != nil {
		s.sendJSON(w, ChunkStatusResponse{Success: false, Message: errMsgInvalidFilename}, http.StatusBadRequest)
		return true
	}
	// 1. 本租户作用域内按文件名命中未完成会话（分块上传路径）。
	if store := s.rt.uploadStore(owner); store != nil {
		if session := store.GetSessionByFilename(filename); session != nil {
			missing := MissingChunks(session)
			resp := ChunkStatusResponse{
				Success:       true,
				UploadID:      session.UploadID,
				ReceivedCount: len(session.ReceivedChunks) - len(missing),
				TotalChunks:   session.TotalChunks,
				MissingChunks: missing,
				Completed:     session.Completed,
				FileChecksum:  session.FileChecksum,
				Filename:      session.Filename,
			}
			// 服务端写入阶段进度（二期 T4）：与按 upload_id 查询同一键口径（见 progressRel）。
			s.fillStageProgress(&resp, s.progressRel(owner, session.Filename), s.progressRel(owner, filename))
			s.sendJSON(w, resp, http.StatusOK)
			return true
		}
	}
	// 2. 目标文件已存在 ⇒ 「完成态」优先于在途进度：上传完成后进度条目在 TTL 内仍存活，
	//    若先报在途会把「已存在」误判成「进行中」（pkg/client 续传自愈依赖 Completed）。
	if s.checkFileExistsStatus(w, owner, filename) {
		return true
	}
	// 3. 文件尚不可见：无 chunked 会话的单次上传（POST /upload）在途 ⇒ 回实时服务端阶段进度。
	return s.lookupInFlightProgress(w, owner, filename)
}

// progressRel 把用户可见路径归一为进度注册表的键（`tnt.UserRel` → `user/<rel>`，与写入层
// `resolveWritePath` 同一键空间与同一口径，**不另造归一**）。owner/路径非法 ⇒ 空串
// （`fillStageProgress` / `lookupInFlightProgress` 会跳过空键）。
func (s *Service) progressRel(owner, filename string) string {
	tnt := s.rt.tenantOf(owner)
	if tnt == nil || filename == "" {
		return ""
	}
	rel, ok := tnt.UserRel(filename)
	if !ok {
		return ""
	}
	return rel
}

// lookupInFlightProgress 读取某文件**进行中**的服务端写入阶段进度（进度可视化二期 T4）。
// 数据源是按**逻辑路径**索引的进度注册表（写入层以 `tnt.UserRel` 同一口径为键上报）。
// 命中 ⇒ 200 + 阶段字段（无 chunked 会话的单次上传在途态）；未命中 ⇒ false（由调用方 404）。
func (s *Service) lookupInFlightProgress(w http.ResponseWriter, owner, filename string) bool {
	rel := s.progressRel(owner, filename)
	if rel == "" {
		return false
	}
	reg := s.progressRegistry()
	if reg == nil {
		return false
	}
	e, ok := reg.get(rel)
	if !ok {
		return false
	}
	s.sendJSON(w, ChunkStatusResponse{
		Success:      true,
		Filename:     filename,
		Message:      msgServerWriteInProgress,
		Stage:        e.Stage,
		EncryptDone:  e.EncryptDone,
		EncryptTotal: e.EncryptTotal,
		RemoteDone:   e.RemoteDone,
		RemoteTotal:  e.RemoteTotal,
	}, http.StatusOK)
	return true
}

// checkFileExistsStatus 检查租户 user 桶内文件是否已存在且 checksum 匹配。
// 多卷（T6b）：已完成文件按文件名跨卷定位（locateOwnerFile）——非默认卷文件可探测；
// 默认卷被 ACL 排除时默认卷遗留不可见 → 未命中返回 false（调用方 404，fail-closed 不泄存在性）。
// 返回 true 表示已处理请求。
func (s *Service) checkFileExistsStatus(w http.ResponseWriter, owner, filename string) bool {
	tnt := s.rt.tenantOf(owner)
	if tnt == nil || tnt.Root() == nil {
		s.sendJSON(w, ChunkStatusResponse{Success: false, Message: errMsgInvalidPath}, http.StatusBadRequest)
		return true
	}
	rel, ok := tnt.UserRel(filename)
	if !ok {
		s.sendJSON(w, ChunkStatusResponse{Success: false, Message: errMsgInvalidPath}, http.StatusBadRequest)
		return true
	}
	var root *storage.Root
	vol := "" // 卷文件名（卷维度 checksum 读取；空 = 单卷/未知 → 旧无卷键）
	if s.rt.volSet() != nil {
		loc, found := s.rt.locateOwnerFile(owner, rel)
		if !found || loc.Tenant == nil || loc.Tenant.Root() == nil {
			return false
		}
		root = loc.Tenant.Root()
		vol = loc.VolumeName
	} else {
		root = tnt.Root()
	}
	stat, err := root.Stat(rel)
	if err != nil {
		return false
	}
	if cs := s.rt.checksumStore(owner); cs != nil {
		if checksum, ok := checksumGet(cs, vol, rel); ok {
			s.sendJSON(w, ChunkStatusResponse{
				Success:      true,
				Completed:    true,
				FileChecksum: checksum,
				Filename:     filename,
				Message:      fmt.Sprintf(errFmtFileExists, stat.Size()),
			}, http.StatusOK)
			return true
		}
	}
	// 有文件但无 checksum 记录（意外情况），实时计算
	if cs, err := fileChecksumRoot(root, rel); err == nil {
		s.sendJSON(w, ChunkStatusResponse{
			Success:      true,
			Completed:    true,
			FileChecksum: cs,
			Filename:     filename,
			Message:      fmt.Sprintf(errFmtFileExists, stat.Size()),
		}, http.StatusOK)
		return true
	}
	return false
}
