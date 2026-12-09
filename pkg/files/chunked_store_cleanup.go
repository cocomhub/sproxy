// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_store_cleanup.go 承载**配额释放与产物清理**：会话预留释放、
// 产物删除（含按路径）与过期产物清理。
package files

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// releaseSessionReservations 归还会话自己的配额/容量预留：P4 Scope（Reservation）、P5 storageMgr
// 回退（StorageMgrReserved）、AD-7 卷容量池（PoolRes）。
//
// 只操作**该会话对象自己的句柄**，与 upload_id 当前归属无关 ⇒ 可在释放 us.mu 之后调用（刻意不
// 放进身份闸门临界区：CleanupExpired 亦在锁外归还，避免持锁调用外部组件）。
func (us *UploadStore) releaseSessionReservations(s *ChunkedUploadSession) {
	if s == nil {
		return
	}
	// 与持久化路径（persistSession / PersistNow / PersistNowIfCurrent 的 copySession 快照）
	// 互斥：本函数写 s.StorageMgrReserved / s.PoolRes 字段，而快照是 cp := *s 整结构读取 ⇒
	// 不持锁并发 = DATA RACE（CI 实证：CleanupSessionAfter 的 5s 延迟清理与 Stop() 排空
	// persistCh 的持久化在测试关停时交错）。句柄 Release 调用（Reservation/PoolRes）操作的是
	// 外部 quota 对象，不写 session 字段，但一并放在锁内简化心智。
	// 锁序：本函数在 us.mu 解锁后调用（见调用点），持 persistMu 期间不取 us.mu ⇒ 与
	// persistSession 的 persistMu → us.mu.RLock 无环。
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	// P4 配额：清理会话时释放未落地的预留。已完成会话的预留已被 complete Commit
	// 消费（Commit 原子生效一次），此 Release 为空操作；未完成会话则归还 reserved。
	// P5 回退预留（quota 未装配时）与此**不同**：complete 没有对应的 Commit，字节已成
	// 正式文件 ⇒ 只有**未完成**会话才释放（审计 C-4：无条件释放会让 capacity 的 totalUsage
	// 少算 TotalSize，直到下一次全量扫描才校正，期间放宽 max_storage_bytes 门禁）。
	// 卷容量池双账本预留（routeUpload，volSet 装配时）随会话删除 Release（AD-7）。
	if s.Reservation != nil {
		s.Reservation.Release()
	} else if s.StorageMgrReserved > 0 && !s.Completed {
		if us.storageMgr != nil {
			us.storageMgr.ReleaseChunked(s.StorageMgrReserved)
		}
		s.StorageMgrReserved = 0
	}
	if s.PoolRes != nil {
		s.PoolRes.Release()
		s.PoolRes = nil
	}
}

// deleteSessionArtifacts 删除会话的磁盘产物（在途临时文件 + 会话目录 + per-uploadID 文件锁），
// **不依赖 us.sessions**：恢复期发现的过期/损坏会话从未进入 map，走 DeleteSession 永不触达
// ⇒ 临时名与会话目录永久孤儿（审计 C-5：磁盘泄漏 + 列表里看不到的幽灵占用）。
// session 为 nil（session.json 缺失/损坏 ⇒ TempPath 未知）时只删会话目录。
//
// 本函数按 upload_id 定位，**不校验该 id 是否已被新会话接管**——需要该保护的调用点走
// cleanupExpiredArtifacts；本函数供「该 id 的所有权已确定」的路径使用：DeleteSession（语义就是
// 清掉这个 id）、恢复期就地回收（构造期单 goroutine，map 尚未对外发布）。
//
// 锁序：本函数只取 writeMu（调用方均不持 us.mu 调用它），与 GetOrCreateSession 的
// us.mu → writeMu 同向，不成环。
func (us *UploadStore) deleteSessionArtifacts(uploadID string, session *ChunkedUploadSession) {
	tempAbs, hasTemp := us.tempAbsPath(session)
	us.deleteSessionArtifactsAt(uploadID, tempAbs, hasTemp)
}

// deleteSessionArtifactsAt 是产物删除的实际执行体。tempAbs/hasTemp 由调用方**预先解析**：
// tempAbsPath → tenantRootFor 内部取 us.mu.RLock，持 us.mu 写锁时调用会自死锁
// （cleanupExpiredArtifacts 与 cleanupSessionIfCurrent 都需要在持 us.mu 临界区内完成删除）。
//
// 调用方分两类，产物删除的**原子性口径**不同：
//   - 持 us.mu 调用（cleanupExpiredArtifacts / cleanupSessionIfCurrent）：与登记路径互斥 ⇒
//     可作为「身份判定 + 删除」的原子单元；
//   - 不持 us.mu 调用（DeleteSession / 恢复期就地回收）：语义上该 id 的所有权已确定，
//     不需要与登记互斥。
//
// 整个删除过程持 writeMu，与 session.json 的在途写入（writeSessionJSON 的 tmp+rename）互斥：
// Windows 上 os.RemoveAll 撞到被持久化打开着的 session.json.tmp.* 会以「目录非空」失败，
// 留下无 session.json 的空目录（实测：重命名 Access is denied + unlinkat 目录非空并存）。
func (us *UploadStore) deleteSessionArtifactsAt(uploadID, tempAbs string, hasTemp bool) {
	if probe := us.artifactsProbe; probe != nil {
		probe(uploadID)
	}
	us.writeMu.Lock()
	defer us.writeMu.Unlock()

	// 任务 4：删除 in-flight 临时文件（在 user 桶，独立于 session 目录；tempAbs 来自
	// session.TempPath，由 init/恢复写入）。多卷会话按 session.Volume 在目标卷租户根解析
	// （AD-5 temp 与 user 文件同卷）。
	//
	// 纵深防御：只删**我们自己的在途临时名形态**，且内嵌 upload_id 必须属于本会话
	// （IsInflightTempNameFor：形态 + 归属，见 F-3）。tempAbsPath 只校验「user/ 前缀 +
	// 租户根容器」，因此一份陈旧/被篡改的 session.json 把 TempPath 写成 user/important.txt
	// 时，删除路径会删掉一个**正式用户文件**（实测复现）；不校验内嵌 id 则会删掉**另一个
	// 会话**的在途文件。本片新增的「恢复期就地回收」（会话从未入 map 也要删临时名）把该逻辑
	// 集中到这里，正是加闸门的位置。读路径不加此闸门：verifyTempChunks/findMismatchChunks
	// 仍须按记录解析，形态不符时按「不可读」保守处理（重传）而非拒绝读取。
	switch {
	case !hasTemp:
	case IsInflightTempNameFor(filepath.Base(tempAbs), uploadID):
		if err := os.Remove(tempAbs); err != nil && !os.IsNotExist(err) {
			us.logger.Warn("删除在途临时文件失败", "upload_id", uploadID, "error", err)
		}
	default:
		us.logger.Warn("会话记录的在途临时名形态或归属非法，拒绝按该路径删除",
			"upload_id", uploadID, "temp_path", tempAbs)
	}

	us.locker.DeleteLock(uploadID)

	dir := filepath.Join(us.baseDir, uploadID)
	if err := removeSessionDirDataFirst(dir); err != nil {
		us.logger.Warn("删除会话目录失败", "upload_id", uploadID, "error", err)
	}
}

// removeSessionDataEntries 删除会话目录内除 session.json 外的全部数据/临时文件。
//
// 两类「删不掉」必须**区别对待**（2026-12-09 修 Windows flake）：
//   - 会话数据（分块/staging 等）：删不掉 ⇒ 返回错误、保留 session.json（重启可识别/重试）；
//   - **原子写的在途临时名**（`.session.json.tmp*`）：它是 `internal/atomicfile` 的中间产物，
//     不是会话数据；Windows 上杀毒/索引器可能短暂持有句柄（实测 CI：`being used by another
//     process`），把它当成致命错误会让**整个会话目录留在磁盘上**（清理被一次瞬时占用打败，
//     `TestUploadStore_CleanupSessionIfCurrent_KeepsReplacedSession` 因此在 Windows 上红灯）。
//     这里对临时名做**有界重试**，仍失败则跳过（记 Warn），继续删 session.json 与目录。
func removeSessionDataEntries(dir string, entries []os.DirEntry) error {
	for _, e := range entries {
		if e.Name() == chunkSessionJSONName {
			continue
		}
		full := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if rerr := os.RemoveAll(full); rerr != nil && !os.IsNotExist(rerr) {
				return fmt.Errorf("删除会话数据文件 %q: %w", full, rerr)
			}
			continue
		}
		rerr := removeFileWithRetry(full)
		if rerr == nil || os.IsNotExist(rerr) {
			continue
		}
		if isAtomicTmpName(e.Name()) {
			// 在途临时名：不在本次清理的职责内，跳过（避免一次瞬时占用让清理整体失败）。
			continue
		}
		return fmt.Errorf("删除会话数据文件 %q: %w", full, rerr)
	}
	return nil
}

// isAtomicTmpName 判断是否 `internal/atomicfile` 的在途临时名（`.` + 目标名 + `.tmp` + 随机后缀）。
func isAtomicTmpName(name string) bool {
	return strings.HasPrefix(name, "."+chunkSessionJSONName+".tmp")
}

// removeFileWithRetry 删除文件，对 Windows 的瞬时占用做**有界重试**（3 次 × 10ms）。
//
// 为什么需要：CI 的 Windows runner 上杀毒/索引器会短暂持有刚写入的文件句柄，
// `os.Remove` 立刻返回 `The process already in use`。这类占用是毫秒级且与内容无关，
// 重试即可；持续性失败（权限/目录）仍会如实返回给调用方。
func removeFileWithRetry(path string) error {
	var err error
	for i := 0; i < 3; i++ {
		err = os.Remove(path)
		if err == nil || os.IsNotExist(err) {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return err
}

// cleanupNewSessionDir 回滚新会话目录：数据文件优先、session.json 最后；失败仅告警。
func (us *UploadStore) cleanupNewSessionDir(dir, uploadID string) {
	if err := removeSessionDirDataFirst(dir); err != nil {
		us.logger.Warn("回滚会话目录失败（数据文件优先已尝试）", "upload_id", uploadID, "error", err)
	}
}

// chunkSessionJSONName 是会话目录中的持久化 meta 文件；它必须**最后删**（数据文件先删）。
const chunkSessionJSONName = "session.json"

// removeSessionDirDataFirst 删除会话目录：先删数据/临时文件，最后删 session.json 与目录。
// 若某数据文件删除失败，保留 session.json（重启仍可识别/重试），避免 meta 先清后数据残留。
func removeSessionDirDataFirst(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取会话目录: %w", err)
	}
	if err := removeSessionDataEntries(dir, entries); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, chunkSessionJSONName)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("删除会话 meta: %w", err)
	}
	if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("删除会话目录: %w", err)
	}
	return nil
}

// cleanupExpiredArtifacts 删除一个**已从 map 摘除**的过期会话的磁盘产物，并保证不误删
// 「同 upload_id 已被新会话接管」时的产物（审计 C-7 同族；RV8-CHUNK must-fix）。
//
// 为什么需要闸门：CleanupExpired 的收集阶段已把过期项移出 map，**解锁后**才逐项做删除 I/O
// （每项都受 writeMu 阻塞 ⇒ 后面项的窗口可被拉长）。该窗口内客户端可用同一 upload_id 重新
// init（SDK 的 upload_id 由 filename|size|mtime|checksum 派生 ⇒ 同文件重试即同 id），新会话的
// 会话目录与在途临时名与旧会话同路径；若旧清理此时按 id 删除，会删掉**新会话**的 session.json
// 与在途临时文件（complete 随后 fail-closed，但重启后该上传不可恢复）。
//
// 判据是「该 id 当前是否被**另一个**会话对象占用」。**不能**用「表内是否仍是本对象」：收集
// 阶段已把本项摘除，正常情形 sessions[id] 就是 nil，用后者会把**所有**正常清理挡掉（即 C-5/C-6
// 刚修好的产物回收反向失效）。
//
// 检查与删除在**同一个 us.mu 临界区**内完成：登记路径（GetOrCreateSession）全程持 us.mu，
// 建目录 / 写 session.json / 写 map 都在其中 ⇒ 与本次检查互斥，不存在「查完再删」的残留窗口。
// 代价是删除 I/O 期间持 us.mu（短暂阻塞 store 的其它操作），这是为原子性付的必要代价；
// 锁序 us.mu → writeMu 与 GetOrCreateSession 同向（全包不存在 writeMu → us.mu 的反向路径）。
//
// 接管时**整项跳过**（宁可让旧临时名成为孤儿，也不删新会话的在途文件）：SDK 派生 id 下同 id
// 意味着同元数据 ⇒ 新旧临时名相同，本就不存在额外孤儿；元数据不同而复用同 id 的调用（如
// CreateSession）目前仅测试使用。
//
// 预留的释放不在此处：Reservation/PoolRes/StorageMgrReserved 操作的是**旧对象自己的句柄**，
// 与该 id 是否换主无关，仍由 CleanupExpired 无条件执行。
func (us *UploadStore) cleanupExpiredArtifacts(uploadID string, session *ChunkedUploadSession) bool {
	// 必须在取 us.mu 前解析（tempAbsPath → tenantRootFor 取 us.mu.RLock，不可重入）。
	tempAbs, hasTemp := us.tempAbsPath(session)

	us.mu.Lock()
	defer us.mu.Unlock()
	if cur := us.sessions[uploadID]; cur != nil && cur != session {
		us.logger.Info("过期会话的产物已被新会话接管，跳过删除", "upload_id", uploadID)
		return false
	}
	us.deleteSessionArtifactsAt(uploadID, tempAbs, hasTemp)
	return true
}

// LockChunkIO 获取 chunk IO 读锁（任务 4：并发分段 seek 直写整临时文件，锁域按 uploadID
// 划分，避免同会话 bitmap 更新/MarkChunkReceived 与 complete 读全文件间的竞态；读锁允许多
// 分片并发写，complete 用 LockChunkMerge 写锁排他读整文件）。
func (us *UploadStore) LockChunkIO(uploadID string) func() {
	return us.locker.LockChunkIO(uploadID)
}

// LockChunkMerge 获取 chunk 合并写锁（排他）。
// complete 在读取整临时文件前调用，等待所有正在写入的分片完成后才允许读取，
// 同时阻塞新的分片写入，避免读到不完整的临时文件。
func (us *UploadStore) LockChunkMerge(uploadID string) func() {
	return us.locker.LockChunkMerge(uploadID)
}
