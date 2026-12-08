// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_store_publish.go 承载**会话获取与发布**：GetOrCreateSession、
// publishSession（含 IfCurrent）、代际递增与各字段的「仅当前」setter。
package files

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/cocomhub/sproxy/pkg/quota"
)

// GetOrCreateSession 根据 uploadID 或文件名查找已有未完成的 session，或创建新 session。
//
// 返回的会话**可能与 store 内部对象是同一对象**（新建路径；复用路径返回副本）。该对象会被
// 并发请求经 GetSession / GetSessionByFilename / PersistNow 整结构深拷贝 ⇒ 对它的写入必须
// 经 SetSessionRoute / SetSessionStorageMgrReserved / SetSessionTempPath 这类锁内 setter，
// **不得直接改返回值上的字段**（否则与读者构成数据竞争，且 string 头/指针可能出现 torn read）。
func (us *UploadStore) GetOrCreateSession(uploadID, filename string, totalSize, chunkSize int64, totalChunks int, fileChecksum string, fileModTime int64) (*ChunkedUploadSession, bool, error) {
	us.mu.Lock()
	defer us.mu.Unlock()

	// 按 uploadID 查找
	if uploadID != "" {
		if s, ok := us.sessions[uploadID]; ok && !s.Completed {
			// 审查 F4：按 key 复用前强制校验 filename/checksum/大小一致——否则攻击者可
			// 预置同 key 会话（伪造 owner 前缀或碰撞）劫持本次续传，篡改目标文件名。
			if s.Filename != filename || s.FileChecksum != fileChecksum || s.TotalSize != totalSize {
				us.logger.Warn("upload_id 冲突且元数据不符，拒绝复用旧会话",
					"upload_id", uploadID, "old_file", s.Filename, "new_file", filename)
				return nil, false, fmt.Errorf("upload_id 已存在但文件元数据不一致")
			}
			us.logger.Info("找到可续传的 session", "upload_id", s.UploadID, "file_name", s.Filename)
			return copySession(s), true, nil
		}
	}

	// 按文件名查找（兼容旧版本 / 无 upload_id 场景）
	for _, s := range us.sessions {
		if s.Filename == filename && !s.Completed && s.FileChecksum == fileChecksum && s.TotalSize == totalSize {
			us.logger.Info("找到可续传的 session（按文件名匹配）", "upload_id", s.UploadID, "file_name", filename)
			return copySession(s), true, nil
		}
	}

	// 创建新 session
	if uploadID == "" {
		return nil, false, fmt.Errorf("upload_id 不能为空")
	}
	session := newSession(newSessionParams{UploadID: uploadID, Filename: filename, TotalSize: totalSize, ChunkSize: chunkSize, TotalChunks: totalChunks, FileChecksum: fileChecksum, FileModTime: fileModTime, SessionTTL: us.sessionTTL})

	us.logger.Info("创建上传会话", "upload_id", uploadID, "file_name", filename,
		"total_size", totalSize, "chunk_size", chunkSize, "total_chunks", totalChunks)

	// 创建会话目录
	sessionDir := filepath.Join(us.baseDir, uploadID)
	if err := os.MkdirAll(sessionDir, 0755); err != nil {
		return nil, false, fmt.Errorf("创建会话目录失败: %w", err)
	}
	if err := us.writeSessionJSON(session); err != nil {
		us.cleanupNewSessionDir(sessionDir, uploadID)
		return nil, false, err
	}

	// 已在 us.mu 临界区内（本函数顶部加锁）⇒ 只赋值：**不可**再 Lock（sync.Mutex 非重入，
	// 重复 Lock 会自死锁；RWMutex 的递归 RLock 在有等待写者时同样会死锁）。
	session.gen = us.nextGenLocked()
	us.sessions[uploadID] = session
	return session, false, nil
}

// publishSession 是「按 id 查表 +（可选）身份门控 + 锁内写字段」的唯一实现，三处发布共用。
//
// **传 nil 的语义只有一种合法用途**：导出方法 `SetSessionX`（调用方只交 upload_id、手里没有会话
// 对象，兼容语义）⇒ expect == nil 时不校验身份。**门控变体不得走本入口**：它们必须传非 nil，
// 且 nil 被显式拒绝（见 publishSessionIfCurrent）。
// expect != nil ⇒ 仅当表内该 id 仍是 **expect 那次注册**的会话时才写（按注册世代 gen 判定，
// 故 expect 是 copySession 副本也成立），否则返回 false 且**不改动**表内对象。
//
// 锁纪律：取 us.mu 写锁后只做内存字段写入——apply **不得**再取 us.mu（sync.Mutex 非重入），也不得
// 调用 GetSession/PersistNow/tempAbsPath/tenantRootFor 等会取锁的函数。因此调用方必须确保调用前
// **未持有** us.mu；当前调用点只有 UploadInit 的发布路径（HTTP handler 层，不持 store 锁）与测试。
func (us *UploadStore) publishSession(uploadID string, expect *ChunkedUploadSession, apply func(*ChunkedUploadSession)) bool {
	us.mu.Lock()
	defer us.mu.Unlock()
	s, ok := us.sessions[uploadID]
	if !ok {
		return false
	}
	if expect != nil && s.gen != expect.gen {
		return false
	}
	apply(s)
	return true
}

// publishSessionIfCurrent 是 publishSession 的**身份门控入口**：expect 必须非 nil。
//
// 显式拒绝 nil 把「门控变体的 expect 必须非 nil」变成**结构保证**，而不是依赖「空 id 永不入表」
// 这一远处运行时不变量：若将来新增一条能插入空 id 的注册路径，`sessionIDOf(nil) == ""` 会命中它，
// 且 expect == nil 会跳过世代比较 ⇒ **fail-open**（实测：三个门控变体全部返回 true 并把状态写到
// 该空 id 会话上；见 TestUploadStore_GatedPublish_RejectsNilExpectStructurally）。
func (us *UploadStore) publishSessionIfCurrent(expect *ChunkedUploadSession, apply func(*ChunkedUploadSession)) bool {
	// expect 必须非 nil 且带**非空 upload_id**：门控变体的前置条件在此**结构性**成立，不依赖
	// 「空 id 永不入表」这一远处的运行时不变量（否则 nil / 空 id 的 expect 会命中 id=="" 的
	// 幽灵会话，且跳过世代比较 ⇒ fail-open，见 chunked_init_takeover_publish_test.go 的判别性用例）。
	if expect == nil || expect.UploadID == "" {
		return false
	}
	return us.publishSession(expect.UploadID, expect, apply)
}

// nextGenLocked 分配下一个会话注册世代（调用方须持 us.mu 写锁）。
func (us *UploadStore) nextGenLocked() uint64 {
	us.nextGen++
	return us.nextGen
}

// setSessionRouteIfCurrent 是 SetSessionRoute 的**身份门控**版本，供 UploadInit 的生产发布路径使用。
//
// 返回 false 精确表示「本次 init 的会话已不在表中」：已被并发删除（cancel / 过期清理，见
// SetSessionRoute 的既有语义）**或**同 id 已被新会话接管（世代不同）。两种情况都必须 fail-closed：
// UploadInit 会删掉刚创建的在途临时文件（若其未被新会话认领）、归还本次 routeUpload 的预留与
// （未曾登记进会话的）P5 回退预留，并回 409 Success:false（见 abortInitOrphanRollback）。
func (us *UploadStore) setSessionRouteIfCurrent(expect *ChunkedUploadSession, volume string, res *quota.Reservation, pool *quota.Pool, poolRes *quota.Reservation) bool {
	return us.publishSessionIfCurrent(expect, func(s *ChunkedUploadSession) {
		s.Volume = volume
		s.Reservation = res
		s.Pool = pool
		s.PoolRes = poolRes
	})
}

// setSessionStagingVolumeIfCurrent 发布会话的 staging 落点卷（身份门控，语义同
// setSessionRouteIfCurrent）。外部卷目标时把分块内容落点钉在**默认卷**——temp 解析
// （tenantRootForStaging）据此定位本地 staging 租户根。
func (us *UploadStore) setSessionStagingVolumeIfCurrent(expect *ChunkedUploadSession, stagingVolume string) bool {
	return us.publishSessionIfCurrent(expect, func(s *ChunkedUploadSession) { s.StagingVolume = stagingVolume })
}

// setSessionExternalTargetIfCurrent 发布会话的「外部卷目标」标记（身份门控，语义同
// setSessionRouteIfCurrent）。complete 据此决定走「本地 rename」还是「staging 转存外部卷」。
func (us *UploadStore) setSessionExternalTargetIfCurrent(expect *ChunkedUploadSession) bool {
	return us.publishSessionIfCurrent(expect, func(s *ChunkedUploadSession) { s.ExternalTarget = true })
}

// setSessionStorageMgrReservedIfCurrent 是 SetSessionStorageMgrReserved 的身份门控版本
// （语义见 setSessionRouteIfCurrent）。
func (us *UploadStore) setSessionStorageMgrReservedIfCurrent(expect *ChunkedUploadSession, bytes int64) bool {
	return us.publishSessionIfCurrent(expect, func(s *ChunkedUploadSession) { s.StorageMgrReserved = bytes })
}

// setSessionTempPathIfCurrent 是 SetSessionTempPath 的身份门控版本（语义见 setSessionRouteIfCurrent）。
func (us *UploadStore) setSessionTempPathIfCurrent(expect *ChunkedUploadSession, tempRel string) bool {
	return us.publishSessionIfCurrent(expect, func(s *ChunkedUploadSession) { s.TempPath = tempRel })
}

// RemoveUnclaimedTemp 在一次 us.mu.RLock 临界区内完成「身份判定 + 删除」，供 init 回滚删除本次
// 遗留的在途临时文件：仅当当前会话记录**未**把 tempRel 记为在途临时名（该文件尚无人认领）时才
// 调用 remove。
//
// 判定与删除必须同临界区（RV9-CHUNK-FINAL 建议①）：若先 GetSession 取副本、放锁后再删，两步之间
// 新会话可能恰好发布同一 TempPath（新会话可能已建同名文件但尚未发布）⇒ 会删掉它的在途文件。
// 判定通过时 remove 在本临界区内执行 ⇒ 与新会话「发布 TempPath」（持写锁）互斥。
// 注意：临界区内**不得**调用会二次取锁的函数（GetSession / tempAbsPath —— RWMutex 在有等待写者
// 时递归 RLock 会死锁），故路径解析由调用方在外层完成并以闭包传入。
//
// 返回 claimed=true 表示该 id 的会话已认领同一临时名（调用方应跳过删除并告警）；claimed=false
// 表示已执行 remove（其错误原样返回）。
func (us *UploadStore) RemoveUnclaimedTemp(uploadID, tempRel string, remove func() error) (claimed bool, err error) {
	us.mu.RLock()
	defer us.mu.RUnlock()
	if s, ok := us.sessions[uploadID]; ok && s.TempPath == tempRel {
		return true, nil
	}
	return false, remove()
}

// MissingChunks 返回缺失的分块索引列表。
func MissingChunks(session *ChunkedUploadSession) []int {
	var missing []int
	for i, received := range session.ReceivedChunks {
		if !received {
			missing = append(missing, i)
		}
	}
	return missing
}
