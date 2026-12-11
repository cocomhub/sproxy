// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_store_session.go 承载会话 **CRUD**：创建/读取/列举/按文件名查、
// 分块接收标记、完成闸门与删除。
package files

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/shortid"
)

// newSessionParams 是 ChunkedUploadSession 的创建参数（S107：收敛 newSession 8 参数 → 结构体）。
type newSessionParams struct {
	UploadID     string
	Filename     string
	TotalSize    int64
	ChunkSize    int64
	TotalChunks  int
	FileChecksum string
	FileModTime  int64
	SessionTTL   time.Duration
}

// newSession 创建 ChunkedUploadSession 对象（不持久化）。

func newSession(p newSessionParams) *ChunkedUploadSession {
	uploadID, filename := p.UploadID, p.Filename
	totalSize, chunkSize := p.TotalSize, p.ChunkSize
	totalChunks := p.TotalChunks
	fileChecksum, fileModTime := p.FileChecksum, p.FileModTime
	sessionTTL := p.SessionTTL

	now := time.Now()
	return &ChunkedUploadSession{
		UploadID:       uploadID,
		Filename:       filename,
		TotalSize:      totalSize,
		ChunkSize:      chunkSize,
		TotalChunks:    totalChunks,
		ReceivedChunks: make([]bool, totalChunks),
		ChunkChecksums: make([]string, totalChunks),
		FileChecksum:   fileChecksum,
		FileModTime:    fileModTime,
		CreatedAt:      now,
		ExpiresAt:      now.Add(sessionTTL),
		persistMu:      &sync.Mutex{},
	}
}

// saveNewSession 创建会话目录、持久化 session.json，并将 session 注册到内存 map。
// 调用方需保证不在持锁状态（writeSessionJSON 内部会持 writeMu 做 I/O）。
func (us *UploadStore) saveNewSession(session *ChunkedUploadSession) error {
	sessionDir := filepath.Join(us.baseDir, session.UploadID)
	if err := os.MkdirAll(sessionDir, 0755); err != nil {
		return fmt.Errorf("创建会话目录失败: %w", err)
	}
	if err := us.writeSessionJSON(session); err != nil {
		us.cleanupNewSessionDir(sessionDir, session.UploadID)
		return err
	}
	us.mu.Lock()
	session.gen = us.nextGenLocked()
	us.sessions[session.UploadID] = session
	us.mu.Unlock()
	return nil
}

// CreateSession 创建一个新的分块上传会话，使用客户端提供的 uploadID。
//
// 返回值是**store 持有的内部对象**（与 GetOrCreateSession 的新建路径一致；其续传路径则返回
// copySession 副本）。该对象一经发布进 us.sessions 就会被并发请求经 GetSession / PersistNow
// 整结构深拷贝 ⇒ 之后修改任何字段都必须走锁内 setter（SetSessionRoute /
// SetSessionStorageMgrReserved / SetSessionTempPath），直接改字段与并发读者构成数据竞争
// （审计 C-8：string 头/指针可能出现 torn read）。不要图省事把它改成返回副本：既有调用点
// 按字段写入返回值，改副本会让那些写入静默失效（其中断言“未发生释放”的用例会因此退化为
// 真空假绿，必须靠读回 store 对象才能发现）。
func (us *UploadStore) CreateSession(uploadID, filename string, totalSize, chunkSize int64, totalChunks int, fileChecksum string, fileModTime int64) (*ChunkedUploadSession, error) {
	if uploadID == "" {
		return nil, fmt.Errorf("upload_id 不能为空")
	}

	session := newSession(newSessionParams{UploadID: uploadID, Filename: filename, TotalSize: totalSize, ChunkSize: chunkSize, TotalChunks: totalChunks, FileChecksum: fileChecksum, FileModTime: fileModTime, SessionTTL: us.sessionTTL})

	us.logger.Info("创建上传会话", "upload_id", uploadID, "file_name", filename,
		"total_size", totalSize, "chunk_size", chunkSize, "total_chunks", totalChunks)

	if err := us.saveNewSession(session); err != nil {
		return nil, err
	}

	return session, nil
}

// GetSession 返回指定 upload_id 的会话副本。
func (us *UploadStore) GetSession(uploadID string) *ChunkedUploadSession {
	us.mu.RLock()
	defer us.mu.RUnlock()
	s, ok := us.sessions[uploadID]
	if !ok {
		return nil
	}
	return copySession(s)
}

// ChunkedUploadSessionMeta 是分块上传会话的紧凑元信息（不含 bitmap），用于列表展示。
type ChunkedUploadSessionMeta struct {
	UploadID      string `json:"upload_id"`
	Filename      string `json:"filename"`
	TotalSize     int64  `json:"total_size"`
	ChunkSize     int64  `json:"chunk_size"`
	TotalChunks   int    `json:"total_chunks"`
	ReceivedCount int    `json:"received_count"`
	MissingCount  int    `json:"missing_count"`
	FileChecksum  string `json:"file_checksum"`
	FileModTime   int64  `json:"file_mod_time"` // UnixNano, 0 = unknown
	ExpiresAt     int64  `json:"expires_at"`
	Completed     bool   `json:"completed"`
}

// Meta 返回会话的**元信息快照**（不含 bitmap/校验和表；金额级字段全部拷出）。
//
// 唯一实现（2026-12-09 收敛）：此前 `UploadStore.ListSessions` 与测试替身
// `testutil/mockserver.MockUploadStore.ListSessions` 各写一份逐字段拷贝（10 个字段），
// 领域新增字段时替身会静默返回零值 —— 用替身的用例因此可能「形状对、数据缺」。
func (s *ChunkedUploadSession) Meta() ChunkedUploadSessionMeta {
	received := countReceived(s.ReceivedChunks)
	return ChunkedUploadSessionMeta{
		UploadID:      s.UploadID,
		Filename:      s.Filename,
		TotalSize:     s.TotalSize,
		ChunkSize:     s.ChunkSize,
		TotalChunks:   s.TotalChunks,
		ReceivedCount: received,
		MissingCount:  s.TotalChunks - received,
		FileChecksum:  s.FileChecksum,
		FileModTime:   s.FileModTime,
		ExpiresAt:     s.ExpiresAt.UnixNano(),
		Completed:     s.Completed,
	}
}

// ListSessions 返回所有（含已完成）会话的元信息快照，并按上传 ID 升序排列（输出确定）。
// 持锁期间从 sessions map 拷贝元信息（不含 bitmap），并在锁内完成计数，
// 避免读取时被 MarkChunkReceived 改写造成数据竞争。
// 注：已完成会话在 complete 后 CleanupSessionAfter 删除前仍在 sessions map 中，列表交由调用方过滤。
func (us *UploadStore) ListSessions() []ChunkedUploadSessionMeta {
	us.mu.RLock()
	meta := make([]ChunkedUploadSessionMeta, 0, len(us.sessions))
	for _, s := range us.sessions {
		meta = append(meta, s.Meta())
	}
	us.mu.RUnlock()
	slices.SortFunc(meta, func(a, b ChunkedUploadSessionMeta) int { return strings.Compare(a.UploadID, b.UploadID) })
	return meta
}

// GetSessionByFilename 按文件名查找未完成的 session。
// per-tenant UploadStore 实例天然只含本租户会话，无需 owner 过滤。
func (us *UploadStore) GetSessionByFilename(filename string) *ChunkedUploadSession {
	us.mu.RLock()
	defer us.mu.RUnlock()
	for _, s := range us.sessions {
		if s.Filename == filename && !s.Completed {
			return copySession(s)
		}
	}
	return nil
}

// MarkChunkReceived 标记指定分块为已接收并持久化。
func (us *UploadStore) MarkChunkReceived(uploadID string, chunkIndex int, checksum string) error {
	us.mu.Lock()

	s, ok := us.sessions[uploadID]
	if !ok {
		us.mu.Unlock()
		return fmt.Errorf("upload_id 不存在: %s", uploadID)
	}
	if chunkIndex < 0 || chunkIndex >= s.TotalChunks {
		us.mu.Unlock()
		return fmt.Errorf("chunk_index %d 超出范围 [0, %d)", chunkIndex, s.TotalChunks)
	}
	us.mu.Unlock()

	// **确认即持久化**（2026-10-29，崩溃恢复契约）：`POST /upload/chunk` 返回 200 之前，
	// 该块的校验值必须已落盘。session.json 仍是异步批量持久化（整份 bitmap 重写成本高），
	// 若 kill -9 落在窗口内，重启会因 `ChunkChecksums[i]==""` 判该块需重传——客户端白传，
	// 且 `TestE2E_Restart_ChunkedUploadResumesAfterKill9` 偶发红。每块一个独立 sidecar
	// （原子 rename，代价 ~百字节）⇒ 恢复时与临时文件内容交叉校验后即可判为已接收。
	if err := us.persistChunkChecksum(uploadID, chunkIndex, checksum); err != nil {
		return fmt.Errorf("持久化分块校验值失败（upload_id=%s, chunk=%d）: %w", uploadID, chunkIndex, err)
	}

	us.mu.Lock()
	s, ok = us.sessions[uploadID]
	if !ok {
		// 校验值已落盘但会话在窗口内被删除：保守报错（客户端重试会得到 404）。
		us.mu.Unlock()
		return fmt.Errorf("upload_id 不存在: %s", uploadID)
	}
	s.ReceivedChunks[chunkIndex] = true
	s.ChunkChecksums[chunkIndex] = checksum

	received := countReceived(s.ReceivedChunks)
	total := s.TotalChunks
	us.mu.Unlock()

	us.logger.Debug("chunk 已接收", "upload_id", uploadID, "chunk_index", chunkIndex,
		"checksum", shortid.ShortHash(checksum), "received", received, "total", total)

	// **不再按块重写 session.json**（2026-11-30 性能修复）。
	//
	// session.json 里带着 `received_chunks`（每块一个 bool）与 `chunk_checksums`（每块 64 字节），
	// 体积随块数线性增长；此前每收一块就异步整份重写 ⇒ 写放大是**平方级**：
	// 100 GiB / 4 MiB 块（25600 块）每份约 1.8 MB ⇒ 累计写入 ≈ 23 GB，还有同量 JSON 编码 CPU。
	//
	// 该数组对崩溃恢复是**冗余**的：每块 ack 前已同步写独立 sidecar（原子 rename，见上），
	// 恢复时 `loadChunkChecksumSidecars` 优先采信 sidecar 并用临时文件内容交叉校验
	// （`TestUploadStore_ChunkAckSurvivesStaleSessionJSON` 已钉住「session.json 落后也安全」）。
	// 因此这里只更新内存态；元信息变化（完成/取消/接管/过期刷新）仍各自持久化。
	return nil
}

// ClearChunksReceived 把指定分块索引置为未接收（bitmap 清位 + checksum 记录清空），
// 并持久化。任务 5 用：全文件校验失败后按 mismatch 逐分片清位——精确恢复客户端
// 需重传的接收态（坏分片需重传 seek 覆盖，skipped 分片不受影响）。
// index 越界/会话不存在时返回错误（不 panic）。
func (us *UploadStore) ClearChunksReceived(uploadID string, indices []int) error {
	ss := slices.Clone(indices)
	slices.Sort(ss)
	us.mu.Lock()
	s, ok := us.sessions[uploadID]
	if !ok {
		us.mu.Unlock()
		return fmt.Errorf("upload_id 不存在: %s", uploadID)
	}
	for _, i := range ss {
		if i < 0 || i >= s.TotalChunks {
			us.mu.Unlock()
			return fmt.Errorf("chunk_index %d 超出范围 [0, %d)", i, s.TotalChunks)
		}
		s.ReceivedChunks[i] = false
		s.ChunkChecksums[i] = ""
	}
	us.mu.Unlock()

	// **必须同时删 sidecar**（2026-11-30 修正）：恢复路径优先采信 sidecar，只清 session.json
	// 的位会在重启后把这些块重新标为「已接收」（客户端于是不再重传坏块）。删除失败不阻断
	// （恢复期仍有 `verifyTempChunks` 用内容复核兜底），但要留痕。
	for _, i := range ss {
		if err := os.Remove(us.chunkChecksumSidecarPath(uploadID, i)); err != nil && !os.IsNotExist(err) {
			us.logger.Warn("删除分块校验值 sidecar 失败（恢复期将按内容复核）",
				"upload_id", uploadID, "chunk_index", i, "error", err)
		}
	}

	select {
	case <-us.stopCh:
	default:
		select {
		case us.persistCh <- uploadID:
		default:
			us.wg.Go(func() { us.persistSession(uploadID) })
		}
	}
	return nil
}

// AllChunksReceived 检查是否所有分块都已接收。
func (us *UploadStore) AllChunksReceived(uploadID string) bool {
	us.mu.RLock()
	defer us.mu.RUnlock()
	s, ok := us.sessions[uploadID]
	if !ok {
		return false
	}
	if s.Completed {
		return true
	}
	for _, received := range s.ReceivedChunks {
		if !received {
			return false
		}
	}
	return true
}

// BeginComplete 置位「合并中」标记并返回是否成功（会话不存在/已完成/已在合并中 ⇒ false）。
// 与 chunk 写路径靠同一把 us.mu 互斥：置位后到达的分块会被 UploadChunk 立刻拒绝（C-3 屏障）。
func (us *UploadStore) BeginComplete(uploadID string) bool {
	us.mu.Lock()
	defer us.mu.Unlock()
	s, ok := us.sessions[uploadID]
	if !ok || s.Completed || s.Completing {
		return false
	}
	s.Completing = true
	return true
}

// EndComplete 清除「合并中」标记（complete 失败/中断路径；成功路径由 CompleteSession 终结会话）。
func (us *UploadStore) EndComplete(uploadID string) {
	us.mu.Lock()
	defer us.mu.Unlock()
	if s, ok := us.sessions[uploadID]; ok {
		s.Completing = false
	}
}

// CompleteSession 标记会话为已完成。
func (us *UploadStore) CompleteSession(uploadID string) error {
	us.mu.Lock()
	defer us.mu.Unlock()

	s, ok := us.sessions[uploadID]
	if !ok {
		return fmt.Errorf("upload_id 不存在: %s", uploadID)
	}
	if s.Completed {
		return fmt.Errorf("upload_id %s 已完成", uploadID)
	}

	s.Completed = true
	us.logger.Info("上传会话已完成", "upload_id", uploadID, "file_name", s.Filename,
		"received", countReceived(s.ReceivedChunks), "total", s.TotalChunks)
	select {
	case <-us.stopCh:
		// 已停止，不触发持久化
	default:
		select {
		case us.persistCh <- uploadID:
		default:
			us.wg.Go(func() {
				us.persistSession(uploadID)
			})
		}
	}
	return nil
}

// ChunkFilePath 曾是任务 4 前独立 .chunk 文件的路径推导；改造后分块直写整临时文件，
// 不再存在 per-chunk 文件，方法已删除（ChunkFileLocker 仍保留供遗留锁域使用）。

// SessionDir 返回会话目录路径。
func (us *UploadStore) SessionDir(uploadID string) string {
	return filepath.Join(us.baseDir, uploadID)
}

// DeleteSession 删除会话目录并清理在途临时文件、释放预留，最后清理 fileLocks 条目防内存泄漏。
func (us *UploadStore) DeleteSession(uploadID string) {
	us.mu.Lock()
	s := us.sessions[uploadID]
	delete(us.sessions, uploadID)
	us.mu.Unlock()

	us.releaseSessionReservations(s)
	us.deleteSessionArtifacts(uploadID, s)
}
