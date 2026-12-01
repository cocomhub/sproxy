// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_store_persist.go 承载**会话持久化**：持久化循环、JSON 落盘、
// 分块校验和 sidecar、快照与「仅当仍为当前会话」写入。
package files

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// persistLoop 异步持久化 goroutine。
//
// 使用 for-range 从 persistCh 消费，当 persistCh 被关闭时自动退出。
func (us *UploadStore) persistLoop() {
	defer us.wg.Done()
	defer func() {
		if r := recover(); r != nil {
			us.logger.Error("persistLoop panic", "panic", r)
		}
	}()
	for uploadID := range us.persistCh {
		us.persistSession(uploadID)
	}
}

// persistSession 将指定 session 持久化到磁盘。
// 在持锁状态下深拷贝 session（含 ReceivedChunks / ChunkChecksums 两个 slice），
// 然后在释放锁后再做 JSON marshal / 写文件，避免 marshal 期间被 MarkChunkReceived 改写 slice 造成 data race。
//
// 并发持久化的顺序保证：per-id 串行锁覆盖「RLock 拍快照 → 落盘」两阶段（见 persistSnapshot），
// 使快照拍序 == 落盘序，旧快照不会覆盖新快照（RV10-SLICE3 审计的既有缺陷）。
// persistSession 将指定 session 持久化到磁盘。
// 在持锁状态下深拷贝 session（含 ReceivedChunks / ChunkChecksums 两个 slice），
// 然后在释放锁后再做 JSON marshal / 写文件，避免 marshal 期间被 MarkChunkReceived 改写 slice 造成 data race。
//
// 并发持久化的顺序保证：会话内嵌锁（s.persistMu）覆盖「RLock 拍快照 → 落盘」两阶段（见
// persistSnapshot），使快照拍序 == 落盘序，旧快照不会覆盖新快照（RV10-SLICE3 审计的既有缺陷）。
// chunkChecksumSidecarPath 返回分块校验值 sidecar 的路径（`<baseDir>/<uploadID>/chunk-<i>.sha256`）。
func (us *UploadStore) chunkChecksumSidecarPath(uploadID string, chunkIndex int) string {
	return filepath.Join(us.baseDir, uploadID, fmt.Sprintf("chunk-%d.sha256", chunkIndex))
}

// persistChunkChecksum 原子写入单块校验值（tmp + rename；同进程内 rename 立即可见）。
// 失败 ⇒ 调用方必须让本次 chunk ACK 失败（客户端重试），不得返回 200 假承诺。
func (us *UploadStore) persistChunkChecksum(uploadID string, chunkIndex int, checksum string) error {
	us.writeMu.Lock()
	defer us.writeMu.Unlock()
	dir := filepath.Join(us.baseDir, uploadID)
	f, err := os.CreateTemp(dir, "chunk.sha256.tmp.*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.WriteString(checksum)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp)
		if werr != nil {
			return werr
		}
		return cerr
	}
	if err := os.Rename(tmp, us.chunkChecksumSidecarPath(uploadID, chunkIndex)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// loadChunkChecksumSidecars 用已落盘的每块校验值补齐/覆盖会话的 `ChunkChecksums`。
// 旧会话（无 sidecar）保持 session.json 原值（向后兼容）。
func (us *UploadStore) loadChunkChecksumSidecars(s *ChunkedUploadSession) {
	if s == nil || s.TotalChunks <= 0 {
		return
	}
	if len(s.ChunkChecksums) < s.TotalChunks {
		grown := make([]string, s.TotalChunks)
		copy(grown, s.ChunkChecksums)
		s.ChunkChecksums = grown
	}
	if len(s.ReceivedChunks) < s.TotalChunks {
		grown := make([]bool, s.TotalChunks)
		copy(grown, s.ReceivedChunks)
		s.ReceivedChunks = grown
	}
	for i := 0; i < s.TotalChunks; i++ {
		b, err := os.ReadFile(us.chunkChecksumSidecarPath(s.UploadID, i))
		if err != nil {
			continue
		}
		if sum := strings.TrimSpace(string(b)); sum != "" {
			s.ChunkChecksums[i] = sum
			// 有 sidecar = 该块已向客户端 ACK ⇒ 先乐观置为已接收；随后 `verifyTempChunks`
			// 用临时文件内容**重新校验**，不匹配再降级为需重传（数据丢失仍安全）。
			s.ReceivedChunks[i] = true
		}
	}
}

func (us *UploadStore) persistSession(uploadID string) {
	us.mu.RLock()
	s, ok := us.sessions[uploadID]
	us.mu.RUnlock()
	if !ok {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	us.mu.RLock()
	snapshot := copySession(s)
	us.mu.RUnlock()

	if err := us.persistSnapshot(uploadID, snapshot); err != nil {
		us.logger.Error("持久化 session 失败", "upload_id", uploadID, "error", err)
	}
}

// CopySession 返回 session 的深拷贝（含两个 slice），调用方需保证持锁或持有稳定副本。
func copySession(s *ChunkedUploadSession) *ChunkedUploadSession {
	cp := *s
	cp.ReceivedChunks = make([]bool, len(s.ReceivedChunks))
	copy(cp.ReceivedChunks, s.ReceivedChunks)
	cp.ChunkChecksums = make([]string, len(s.ChunkChecksums))
	copy(cp.ChunkChecksums, s.ChunkChecksums)
	return &cp
}

// PersistNow 同步持久化指定 session（如 init 写入 tempPath 后立即落盘，供重启恢复）。
// 复用 copySession 快照 + writeSessionJSON；与异步 persistSession 语义一致。
// **不校验身份**（只按 upload_id 查表）；调用方若持有「本次请求的会话对象」，应改用
// PersistNowIfCurrent，否则同 id 已被新会话接管时会把**接管会话**的快照写一遍（跨会话写）。
func (us *UploadStore) PersistNow(uploadID string) error {
	us.mu.RLock()
	s, ok := us.sessions[uploadID]
	us.mu.RUnlock()
	if !ok {
		return fmt.Errorf("upload_id 不存在: %s", uploadID)
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	us.mu.RLock()
	snapshot := copySession(s)
	us.mu.RUnlock()
	return us.persistSnapshot(uploadID, snapshot)
}

// errSessionNotCurrent 表示「本次请求手里的会话对象已不是表内当前注册的那一个」：已被并发删除
// （cancel / 过期清理）或同 id 已被新会话接管。用于 PersistNowIfCurrent 的失效短路。
var errSessionNotCurrent = errors.New("会话已被并发删除或被同 id 新会话接管")

// PersistNowIfCurrent 是 PersistNow 的**身份门控**版本：仅当表内该 id 仍是 **expect 那次注册**
// 的会话时才落盘（按注册世代 gen 判定，故 expect 是 copySession 副本也成立）。
//
// 失效时返回 errSessionNotCurrent（包装）且**不落盘** ⇒ 一个注定要回滚的请求不会去动**接管会话**
// 的持久化文件（RV10-SLICE3 建议 2）。nil 会话同理拒绝（不依赖任何远处不变量）。
func (us *UploadStore) PersistNowIfCurrent(expect *ChunkedUploadSession) error {
	if expect == nil {
		return errSessionNotCurrent
	}
	us.mu.RLock()
	s, ok := us.sessions[expect.UploadID]
	us.mu.RUnlock()
	if !ok {
		return fmt.Errorf("upload_id 不存在: %s", expect.UploadID)
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	us.mu.RLock()
	cur := us.sessions[expect.UploadID]
	us.mu.RUnlock()
	if cur != s {
		return fmt.Errorf("%w: %s", errSessionNotCurrent, expect.UploadID)
	}
	if s.gen != expect.gen {
		return fmt.Errorf("%w: %s", errSessionNotCurrent, expect.UploadID)
	}
	snapshot := copySession(s)
	return us.persistSnapshot(expect.UploadID, snapshot)
}

// persistSnapshot 是「拍完快照之后」的统一写入口：调用方已持会话内嵌锁（s.persistMu）并拍好快照，
// 本函数负责 writeSessionJSON。
//
// 并发持久化的顺序保证（RV10-SLICE3 审计的既有缺陷）：三入口（persistSession / PersistNow /
// PersistNowIfCurrent）都在**会话对象自己的锁**（persistMu）内完成「拍快照 → 落盘」两阶段 ⇒
// 同一会话的持久化串行 ⇒ 快照拍序 == 落盘序 ⇒ 后写者赢 = 更新的快照 ⇒ 旧快照不会覆盖新快照。
// 修改者（MarkChunkReceived 等）仍在锁外，与拍快照的次序由 us.mu.RLock 保证（快照要么含要么
// 不含该修改，都一致）。
func (us *UploadStore) persistSnapshot(uploadID string, snapshot *ChunkedUploadSession) error {
	return us.writeSessionJSON(snapshot)
}

// writeSessionJSON 原子写入 session.json。
// 使用 writeMu 串行化写入，防止 Windows 上 os.CreateTemp + os.Rename 并发竞争。
func (us *UploadStore) writeSessionJSON(s *ChunkedUploadSession) error {
	us.writeMu.Lock()
	defer us.writeMu.Unlock()

	data, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("序列化 session 失败: %w", err)
	}
	dir := filepath.Join(us.baseDir, s.UploadID)
	// **不**在此处 MkdirAll：会话目录只应由会话创建路径建立（saveNewSession /
	// GetOrCreateSession 各自 MkdirAll 后调用本函数）。若在此创建，一次「快照早于删除」的异步
	// 持久化（persistSession/PersistNow）会把**已删除**的会话目录重建并写回陈旧 session.json
	// ⇒ 重启后该会话被复活，C-6 的 TTL 回收与会话删除都被抵消（实测：删除后目录仍存在）。
	// 目录不存在时 CreateTemp 直接失败（返回错误、由调用方记日志），即期望的 fail-closed 行为。
	finalPath := filepath.Join(dir, "session.json")
	tmpFile, err := os.CreateTemp(dir, "session.json.tmp.*")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		tmpFile.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("关闭临时文件失败: %w", err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		// Windows cannot rename over an existing file；先删除已存在的目标文件再重试。
		// 若重试仍失败，回退到 os.WriteFile 覆盖写入，避免"目标文件已被删除但新文件未写入"
		// 造成数据丢失（此时目标文件已不存在）。
		removeErr := os.Remove(finalPath)
		if removeErr == nil || os.IsNotExist(removeErr) {
			if os.Rename(tmpPath, finalPath) == nil {
				return nil
			}
			// 回退：直接覆盖写入目标路径（writeMu 已串行化，不会并发竞争同一文件）。
			if os.WriteFile(finalPath, data, 0644) == nil {
				os.Remove(tmpPath)
				return nil
			}
		}
		os.Remove(tmpPath)
		return fmt.Errorf("重命名失败: %w", err)
	}
	return nil
}
