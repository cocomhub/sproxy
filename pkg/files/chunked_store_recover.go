// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_store_recover.go 承载**过期清理、恢复与校验**：CleanupExpired、
// 启动恢复（recoverSessions/restoreSession）、临时分块完整性校验。
package files

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/quota"
)

// cleanupLoop 周期性清理过期 session。
func (us *UploadStore) cleanupLoop() {
	defer us.wg.Done()
	defer func() {
		if r := recover(); r != nil {
			us.logger.Error("cleanupLoop panic", "panic", r)
		}
	}()
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-us.stopCh:
			return
		case <-ticker.C:
			us.CleanupExpired()
		}
	}
}

// CleanupExpired 清理过期会话：未完成的归还预留，已完成的只回收磁盘与会话目录。
//
// 一并处理 Completed 会话（审计 C-6）：complete 后的 5 s 延迟清理若未执行（停机/异常），
// 该会话会被恢复路径长期留在 map 与磁盘上（「永不回收」）。TTL（ExpiresAt）给出有界上界。
// 先持锁收集过期 ID，释放锁后再逐一删除临时文件 / os.RemoveAll，避免长时间持锁执行 I/O；
// 但**产物删除本身**走 cleanupExpiredArtifacts——它在 us.mu 内完成「身份检查 + 删除」，
// 避免解锁后按 id 误删窗口内接管同 id 的新会话（审计 C-7 同族）。
func (us *UploadStore) CleanupExpired() {
	type expiredItem struct {
		id                 string
		session            *ChunkedUploadSession // 供 tempAbsPath 按 Volume 解析（保留引用）
		reservation        *quota.Reservation
		poolRes            *quota.Reservation
		storageMgrReserved int64
	}
	var expired []expiredItem

	us.mu.Lock()
	now := time.Now()
	for id, s := range us.sessions {
		if now.After(s.ExpiresAt) {
			us.logger.Info("清理过期上传会话", "upload_id", id, "file_name", s.Filename,
				"expires_at", s.ExpiresAt, "completed", s.Completed)
			delete(us.sessions, id)
			item := expiredItem{id: id, session: s, reservation: s.Reservation, poolRes: s.PoolRes}
			// P5 回退预留只对**未完成**会话归还（已完成会话的字节已 rename 成正式文件，
			// 释放会让容量账少算 TotalSize，见 DeleteSession）。
			if !s.Completed {
				item.storageMgrReserved = s.StorageMgrReserved
			}
			expired = append(expired, item)
		}
	}
	us.mu.Unlock()

	for _, item := range expired {
		// P4 配额：过期会话（从未完成）归还预留，避免 chunk 字节长期挂账；已完成会话的预留
		// 已被 complete Commit 消费（此 Release 为空操作）。
		// P5：storageMgr 回退预留（quota 未装配时）同样释放（与 Reservation 二选一）。
		// 卷容量池双账本预留（routeUpload，volSet 装配时）随过期 Release（AD-7）。
		if item.reservation != nil {
			item.reservation.Release()
		} else if item.storageMgrReserved > 0 && us.storageMgr != nil {
			us.storageMgr.ReleaseChunked(item.storageMgrReserved)
		}
		if item.poolRes != nil {
			item.poolRes.Release()
		}
		// 在途临时文件 + 会话目录 + per-uploadID 文件锁：复用与 DeleteSession 同源的实现
		// （避免两处口径分叉），但必须过**身份闸门**：收集阶段已把本项移出 map，而解锁后的
		// 删除 I/O 期间同 upload_id 可能已被新会话接管（审计 C-7 同族）。已完成会话的 temp
		// 已被 rename 成正式名，os.Remove 命中 IsNotExist 被忽略。
		us.cleanupExpiredArtifacts(item.id, item.session)
	}
}

// CleanupSessionAfter 在指定延迟后清理 session 目录。
// 受 UploadStore.wg 追踪，支持通过 stopCh 提前中止：
//   - 已在停机中（stopCh 已关）⇒ 不再登记新清理（与 MarkChunkReceived 同形的防御：避免
//     WaitGroup 的 Add 与 Wait 交错）；
//   - 延迟窗口内停机 ⇒ **仍执行一次清理**，否则该会话目录会滞留到 TTL / 下次启动；
//   - 只清理「登记时对应的那个会话对象」：同 upload_id 在窗口内被新 init 复用（审计 C-7；
//     SDK 的 upload_id 由 filename|size|mtime|checksum 派生 ⇒ 同 id 会被复用）时放弃清理，
//     目录与临时名此时归属新会话。
func (us *UploadStore) CleanupSessionAfter(uploadID string, delay time.Duration) {
	select {
	case <-us.stopCh:
		return
	default:
	}
	us.mu.RLock()
	expect := us.sessions[uploadID]
	us.mu.RUnlock()

	us.wg.Go(func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-us.stopCh:
		}
		us.cleanupSessionIfCurrent(uploadID, expect)
	})
}

// cleanupSessionIfCurrent 仅在 map 中 uploadID 仍指向 expect 时删除该会话（身份闸门）。
// expect 为 nil（登记时会话已不存在）或已被替换（同 id 新会话）时放弃，避免误删新会话的
// 目录与临时名（审计 C-7）。
//
// 「身份判定」与「产物删除」必须在**同一个 us.mu 临界区**内完成（RV9-CHUNK-FINAL F-1）：此前是
// 「RLock 读 → RUnlock → 比较 → DeleteSession(id)」，而 DeleteSession 自己加锁后**按 id 重新取值**，
// 因此两次加锁之间存在窗口——期间若 expect 被并发删除（cancel / 过期清理）且同 id 被新 init 接管，
// DeleteSession 会删掉**新会话**的 map 条目、预留与产物，正是本函数要避免的事。登记路径
// GetOrCreateSession 全程持 us.mu（建目录 / 写 session.json / 写 map 都在其中）⇒ 判定与删除同
// 临界区即与登记互斥，窗口消失。代价是产物删除 I/O 期间持 us.mu（短暂），与
// cleanupExpiredArtifacts 同形；锁序 us.mu → writeMu 与 GetOrCreateSession 同向。
//
// 预留归还**不在此临界区内**（见 releaseSessionReservations：只操作 expect 自己的句柄，与 id
// 归属无关）。
//
// 调用点：complete 后的延迟清理（CleanupSessionAfter，审计 C-7）与 init 的**错误路径**
// （清掉「本次刚创建、且仍归本请求」的会话；按 id 直删会在并发接管时误删新会话，
// RV9-CHUNK-FINAL F-2 同族）。
func (us *UploadStore) cleanupSessionIfCurrent(uploadID string, expect *ChunkedUploadSession) {
	if expect == nil {
		return
	}
	// 必须在取 us.mu 写锁前解析（tempAbsPath → tenantRootFor 取 us.mu.RLock，不可重入）。
	tempAbs, hasTemp := us.tempAbsPath(expect)

	us.mu.Lock()
	if us.sessions[uploadID] != expect {
		us.mu.Unlock()
		return
	}
	delete(us.sessions, uploadID)
	us.deleteSessionArtifactsAt(uploadID, tempAbs, hasTemp)
	us.mu.Unlock()

	us.releaseSessionReservations(expect)
}

// cleanupOrphanPersistTemps 清理上次进程崩溃遗留的 session 持久化临时文件。
//
// #2158 把 WriteWithCommitIn 的临时文件从 session 目录移到 baseDir 根（避免清理目录
// 撞 Windows 占用）；这些点文件不是目录 ⇒ recoverSessions 不会处理，若不主动清理会永久
// 残留。启动时本进程尚未接受请求，baseDir 内的 `.session.json.tmp*` 必为孤儿。
func (us *UploadStore) cleanupOrphanPersistTemps() {
	entries, err := os.ReadDir(us.baseDir)
	if err != nil {
		us.logger.Warn("清理持久化临时文件：读取目录失败", "error", err)
		return
	}
	removed := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), ".session.json.tmp") {
			continue
		}
		if rerr := os.Remove(filepath.Join(us.baseDir, e.Name())); rerr != nil && !os.IsNotExist(rerr) {
			us.logger.Warn("清理持久化临时文件失败", "name", e.Name(), "error", rerr)
			continue
		}
		removed++
	}
	if removed > 0 {
		us.logger.Info("清理持久化临时文件", "count", removed)
	}
}

// recoverSessions 从磁盘恢复未完成的 session。
// per-tenant baseDir（租户 chunk 桶）下直接是会话目录，单层恢复即可。
func (us *UploadStore) recoverSessions() {
	entries, err := os.ReadDir(us.baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		us.logger.Warn("读取分块上传目录失败", "error", err)
		return
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		uploadID := entry.Name()
		sessionDir := filepath.Join(us.baseDir, uploadID)
		sessionPath := filepath.Join(sessionDir, "session.json")

		data, err := os.ReadFile(sessionPath)
		if err != nil {
			// 会话目录存在但 session.json 读不到/缺失（init 期间进程被杀，含 writeSessionJSON
			// 的 Windows 回退窗口）⇒ 该会话无法恢复，回收其会话目录（审计 C-5：此前只 continue
			// ⇒ 目录永久孤儿）。在途临时名无法从损坏记录推导，故不在本分支回收（已知窄口）。
			us.logger.Warn("读取 session.json 失败，回收会话目录", "upload_id", uploadID, "error", err)
			us.deleteSessionArtifacts(uploadID, nil)
			continue
		}

		us.restoreSession(uploadID, sessionDir, data)
	}
}

// restoreSession 从磁盘恢复单个会话（解析 + 过期/完成判断 + 临时文件分片校验）。
func (us *UploadStore) restoreSession(uploadID, sessionDir string, data []byte) {
	var session ChunkedUploadSession
	if err := json.Unmarshal(data, &session); err != nil {
		// 解析失败 ⇒ 无法恢复该会话，回收其会话目录（审计 C-5；同理无法定位在途临时名）。
		us.logger.Warn("解析 session.json 失败，回收会话目录", "upload_id", uploadID, "error", err)
		us.deleteSessionArtifacts(uploadID, nil)
		return
	}
	// 已过期：不恢复，并**就地回收**磁盘产物（在途临时文件 + 会话目录）。审计 C-5：原注释称
	// 「后续由 cleanupExpired 清理」，但 CleanupExpired 只遍历内存 map，而该会话从未进入
	// map ⇒ temp 名（init 已 Truncate(TotalSize)）与会话目录永久孤儿。
	// 预留句柄（Reservation/PoolRes/StorageMgrReserved）均为 json:"-" ⇒ 重启后为 nil/0，
	// 无预留需归还（上游扫描对账另行补齐）。
	if time.Now().After(session.ExpiresAt) {
		us.logger.Info("回收已过期上传会话产物", "upload_id", uploadID, "file_name", session.Filename,
			"expires_at", session.ExpiresAt)
		us.deleteSessionArtifacts(uploadID, &session)
		return
	}
	// 已完成的跳过（保留供 complete 查询）
	if session.Completed {
		session.persistMu = &sync.Mutex{}
		us.mu.Lock()
		session.gen = us.nextGenLocked()
		us.sessions[uploadID] = &session
		us.mu.Unlock()
		return
	}
	// 任务 4：按临时名（user 桶在途整文件）逐分片重算校验，校准 bitmap——
	// 内容与 checksum 表匹配的分片保留，不匹配/缺失的分片需重传（bitmap 置 false）。
	// 先采信「确认即持久化」的每块校验 sidecar（session.json 可能落后于最近 ACK 的块）。
	us.loadChunkChecksumSidecars(&session)
	// 任务 4：按临时名（user 桶在途整文件）逐分片重算校验，校准 bitmap——
	if session.TempPath != "" {
		us.verifyTempChunks(&session)
	}
	us.mu.Lock()
	session.persistMu = &sync.Mutex{}
	session.gen = us.nextGenLocked()
	us.sessions[uploadID] = &session
	us.mu.Unlock()
	us.logger.Info("恢复上传会话", "upload_id", uploadID, "file_name", session.Filename,
		"received", countReceived(session.ReceivedChunks), "total", session.TotalChunks)
}

// tempAbsPath 把在途临时文件的存储根相对路径（user/...，相对**目标卷**租户根）派生为绝对路径。
// baseDir 恒为 <默认卷根>/<owner>/chunk（per-tenant store 只归属一个租户），默认卷租户根 =
// 其父目录；多卷会话（session.Volume 非空）按 volTenantRoots 解析目标卷租户根（AD-5：
// temp 与 user 文件同卷）。再拼 user/ 桶相对段。非 user/ 桶（被篡改/异常）返回 ok=false。
func (us *UploadStore) tempAbsPath(session *ChunkedUploadSession) (string, bool) {
	if session == nil || !strings.HasPrefix(session.TempPath, "user/") {
		return "", false
	}
	tenantRoot := us.tenantRootForStaging(session)
	abs := filepath.Join(tenantRoot, filepath.FromSlash(session.TempPath))
	// 纵深防御：clean 后必须仍在该租户根内（防 session.json 篡改逃逸）。
	clean := filepath.Clean(abs)
	if clean != tenantRoot && !strings.HasPrefix(clean, tenantRoot+string(filepath.Separator)) {
		return "", false
	}
	return clean, true
}

// verifyTempChunks 打开在途临时文件，逐分片按 checksum 表重算校验：
// 匹配保留 bitmap，不匹配清除（需重传）。临时文件不存在/打不开时全部清除。
func (us *UploadStore) verifyTempChunks(session *ChunkedUploadSession) {
	abs, ok := us.tempAbsPath(session)
	if !ok {
		us.logger.Warn("恢复会话临时文件路径非法，分片全部重传", "upload_id", session.UploadID)
		clear(session.ReceivedChunks)
		return
	}
	f, err := os.Open(abs)
	if err != nil {
		us.logger.Warn("恢复会话临时文件不可读，分片全部重传", "upload_id", session.UploadID, "error", err)
		clear(session.ReceivedChunks)
		return
	}
	defer f.Close()

	chunkSize := session.ChunkSize
	for i := 0; i < session.TotalChunks; i++ {
		offset := int64(i) * chunkSize
		want := session.ChunkChecksums[i]
		if want == "" {
			// 无 checksum 记录：无法校验，视为需重传（旧会话/异常状态）。
			session.ReceivedChunks[i] = false
			continue
		}
		// 该分片的实际长度（末片短于 chunk_size），与写侧 chunkLenAt 一致。
		length := chunkSize
		if remaining := session.TotalSize - offset; remaining < chunkSize {
			length = remaining
		}
		ok, err := us.verifyChunkChecksum(f, offset, length, want)
		if err != nil {
			us.logger.Warn("临时文件分片校验失败，需重传", "upload_id", session.UploadID, "chunk_index", i, "error", err)
			session.ReceivedChunks[i] = false
			continue
		}
		if !ok {
			session.ReceivedChunks[i] = false
		}
	}
}

// verifyChunkChecksum 从 f 的 offset 起计算 length 字节的 SHA-256 并与 want 比较。
// 与 pkg/testutil.ChecksumAt 语义一致（分片限定校验工具层次：testutil 为通用无状态版，
// 此处为 server 内部带 logger 版？——实际 ChecksumAt 已够用，但保留本地实现避免与
// testutil 的强耦合，且返回错误经其中间态语义一致）。
func (us *UploadStore) verifyChunkChecksum(f *os.File, offset, length int64, want string) (bool, error) {
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return false, err
	}
	lim := io.LimitReader(f, length)
	h := sha256.New()
	if _, err := io.Copy(h, lim); err != nil {
		return false, err
	}
	return hex.EncodeToString(h.Sum(nil)) == want, nil
}

// findMismatchChunks 对临时文件逐分片 seek 重算校验，返回与保存 checksum 表不一致的
// 分片索引（升序）。与恢复期 verifyTempChunks 相同的带长度语义（offset=i*ChunkSize、
// length=chunkLenAt）：临时文件缺失/不可读/读取错误时全部标为 mismatch（客户端整文件重传）。
// 仅对已接收分片（ChunkChecksums[i] 非空）做比对；未接收分片不支持（complete 前置
// AllChunksReceived 已保证全接收，此处防御性跳过空 checksum 分片）。
// 任务 5 I-2：重叠/越界写坏单个分片 → 该单片被精确识别为 mismatch（而非泛化 400）。
func (us *UploadStore) findMismatchChunks(session *ChunkedUploadSession) []int {
	abs, ok := us.tempAbsPath(session)
	if !ok {
		us.logger.Warn("complete 校验临时文件路径非法，全部分片视为 mismatch", "upload_id", session.UploadID)
		return allMismatchIndices(session)
	}
	f, err := os.Open(abs)
	if err != nil {
		us.logger.Warn("complete 校验临时文件不可读，全部分片视为 mismatch", "upload_id", session.UploadID, "error", err)
		return allMismatchIndices(session)
	}
	defer f.Close()

	chunkSize := session.ChunkSize
	var mismatch []int
	for i := 0; i < session.TotalChunks; i++ {
		want := session.ChunkChecksums[i]
		if want == "" {
			continue // 未接收分片：complete 前置已保证全接收，此处防御性跳过
		}
		ok, err := us.verifyChunkChecksum(f, int64(i)*chunkSize, chunkLenAt(session, i), want)
		if err != nil {
			us.logger.Warn("complete 校验临时文件分片失败，全部分片视为 mismatch",
				"upload_id", session.UploadID, "chunk_index", i, "error", err)
			return allMismatchIndices(session)
		}
		if !ok {
			us.logger.Warn("complete 校验分片不匹配（需重传）",
				"upload_id", session.UploadID, "chunk_index", i)
			mismatch = append(mismatch, i)
		}
	}
	return mismatch
}

// allMismatchIndices 返回全部分片索引（0..TotalChunks-1，升序）。
func allMismatchIndices(session *ChunkedUploadSession) []int {
	out := make([]int, session.TotalChunks)
	for i := range out {
		out[i] = i
	}
	return out
}

// countReceived 返回 bitmap 中已置位的数量。
func countReceived(bitmap []bool) int {
	count := 0
	for _, b := range bitmap {
		if b {
			count++
		}
	}
	return count
}
