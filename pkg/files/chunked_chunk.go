// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// chunked_chunk.go 承载 **UploadChunk**：请求解析、块体读取、校验与直写。
package files

import (
	"crypto/sha256"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/internal/shortid"
	"github.com/cocomhub/sproxy/internal/size"
	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// UploadChunk 上传单个分块。
func (s *Service) UploadChunk(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	uploadID, chunkIndex, chunkChecksum, owner, store, session, ok := s.parseChunkRequest(w, r)
	if !ok {
		return
	}

	s.rt.logger().Debug("uploadChunk 请求", "upload_id", uploadID, "chunk_index", chunkIndex, "content_type", r.Header.Get(headerContentType))

	// 合并中屏障 + 幂等预检（锁外先查一次；已回包时直接返回）。
	if !s.checkChunkAcceptable(w, session, uploadID, chunkIndex, chunkChecksum) {
		return
	}

	file, _, err := r.FormFile("chunk")
	if err != nil {
		s.sendJSON(w, ChunkUploadResponse{Success: false, Message: "读取分块文件失败"}, http.StatusBadRequest)
		return
	}
	defer file.Close()

	// 获取 chunk IO 读锁（任务 4：并发分段写各自 seek 固定 offset + BoundWriter 防越界，
	// 锁域仍按 uploadID 划分避免同会话 bitmap 更新与完成读的竞态；complete 用写锁读全文件）。
	unlockIO := store.LockChunkIO(uploadID)
	defer unlockIO()

	// 持锁后重新获取 session，用最新副本做幂等检查
	session = store.GetSession(uploadID)
	if session == nil {
		s.sendJSON(w, ChunkUploadResponse{Success: false, Message: errMsgUploadIDNotFound}, http.StatusNotFound)
		return
	}
	// 持锁后的权威复查（C-3 屏障）：早期检查之后、取锁之前 complete 可能已进入合并阶段。
	if !s.checkChunkAcceptable(w, session, uploadID, chunkIndex, chunkChecksum) {
		return
	}

	// 多卷（AD-5）：temp 整文件在**staging 卷**（本地卷目标 = 目标卷；外部卷目标 = 默认卷
	// staging）的 user 桶，chunk 直写须经该卷租户。
	tnt := s.stagingTenantForSession(session, owner)
	if tnt == nil || tnt.Root() == nil {
		s.sendJSON(w, ChunkUploadResponse{Success: false, Message: "上传会话缺少在途临时文件"}, http.StatusInternalServerError)
		return
	}
	if session.TempPath == "" {
		// 任务 4：会话缺临时名（旧磁盘遗留/篡改）。本分片无法直写——拒绝并提示
		// 客户端重试 init（重新创建临时名），不静默吞掉分片。
		s.sendJSON(w, ChunkUploadResponse{Success: false, ChunkIndex: chunkIndex, ShouldRetry: true, Message: "上传会话缺少在途临时文件，请重新初始化"}, http.StatusInternalServerError)
		return
	}

	// 读请求块到内存并计算 SHA-256（一次性，双用：校验 + 直写数据源）。
	// 所有权语义：data 直接指向池条目（零拷贝），release 在 sha256 + 直写完成后归还
	// （同一 goroutine 顺序执行，归还后无引用 —— 见 readChunkBodyOwned 的说明）。
	data, release, err := readChunkBodyOwned(file)
	if err != nil {
		s.rt.logger().Error(errMsgReadChunk, "upload_id", uploadID, "chunk_index", chunkIndex, "error", err)
		s.sendJSON(w, ChunkUploadResponse{Success: false, ChunkIndex: chunkIndex, ShouldRetry: true, Message: errMsgReadChunk}, http.StatusInternalServerError)
		return
	}
	defer release() // 所有返回路径（含 checksum 不匹配 / 写入失败）都归还池条目，不泄漏

	if closeErr := file.Close(); closeErr != nil {
		s.rt.logger().Error("关闭分块读取句柄失败", "upload_id", uploadID, "chunk_index", chunkIndex, "error", closeErr)
		s.sendJSON(w, ChunkUploadResponse{Success: false, ChunkIndex: chunkIndex, ShouldRetry: true, Message: errMsgReadChunk}, http.StatusInternalServerError)
		return
	}

	// 分片 SHA-256 校验 + seek 直写 + 位图更新（失败语义见 verifyAndWriteChunk）。
	written, ok := s.verifyAndWriteChunk(&chunkWriteCtx{w: w, store: store, session: session, tnt: tnt}, uploadID, chunkIndex, chunkChecksum, data)
	if !ok {
		return
	}

	s.rt.logger().Info("uploadChunk 耗时", "upload_id", uploadID, "chunk_index", chunkIndex,
		"total", time.Since(start).String(), "size", written)
	s.sendJSON(w, ChunkUploadResponse{
		Success:    true,
		ChunkIndex: chunkIndex,
		Message:    fmt.Sprintf("分块 %d 已接收并校验通过", chunkIndex),
	}, http.StatusOK)
}

// parseChunkRequest 解析分块上传请求的前置段：限制请求体 + multipart 解析 + body 校验 +
// 表单参数（upload_id/chunk_index/chunk_checksum）+ 会话获取。任一失败已回包 4xx/5xx 并
// 返回 ok=false。返回 (uploadID, chunkIndex, chunkChecksum, owner, store, session, ok)。
func (s *Service) parseChunkRequest(w http.ResponseWriter, r *http.Request) (uploadID string, chunkIndex int, chunkChecksum, owner string, store *UploadStore, session *ChunkedUploadSession, ok bool) {
	// 限制请求体大小（含 multipart 开销）
	r.Body = http.MaxBytesReader(w, r.Body, size.DefaultChunkBodyLimit)

	// 解析 multipart
	//nolint:gosec // G120 误报：请求体已由 http.MaxBytesReader 限定为 DefaultChunkBodyLimit，并非无界解析。
	if err := r.ParseMultipartForm(size.DefaultChunkBodyLimit); err != nil {
		s.rt.logger().Warn("uploadChunk parse multipart 失败", "error", err.Error(), "content_type", r.Header.Get(headerContentType), "content_length", r.ContentLength)
		s.sendJSON(w, ChunkUploadResponse{Success: false, Message: "解析 multipart 失败"}, http.StatusRequestEntityTooLarge)
		return "", 0, "", "", nil, nil, false
	}
	// I-3：multipart 解析不读到 EOF，读完全部 body 触发 bodyValidator 哈希校验。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		s.sendJSON(w, ChunkUploadResponse{Success: false, Message: "请求体校验失败"}, http.StatusBadRequest)
		return "", 0, "", "", nil, nil, false
	}
	s.rt.logger().Debug("uploadChunk multipart 解析完成", "content_type", r.Header.Get(headerContentType))

	uploadID, chunkIndex, chunkChecksum, ok = parseChunkFormParams(r)
	if !ok {
		s.sendJSON(w, ChunkUploadResponse{Success: false, Message: "缺少 upload_id、chunk_index 或 chunk_checksum 无效"}, http.StatusBadRequest)
		return "", 0, "", "", nil, nil, false
	}

	// 租户隔离靠 per-tenant store：会话只在本租户 chunk/ 桶下创建，跨租户同裸 id 互不可见
	owner = s.rt.actorOf(r)
	store = s.rt.uploadStore(owner)
	if store == nil {
		s.sendJSON(w, ChunkUploadResponse{Success: false, Message: errMsgUploadIDNotFound}, http.StatusNotFound)
		return "", 0, "", "", nil, nil, false
	}

	// 获取 session
	session = store.GetSession(uploadID)
	if session == nil {
		s.sendJSON(w, ChunkUploadResponse{Success: false, Message: errMsgUploadIDNotFound}, http.StatusNotFound)
		return "", 0, "", "", nil, nil, false
	}
	return uploadID, chunkIndex, chunkChecksum, owner, store, session, true
}

// chunkWriteCtx 承载单次分块直写的目标上下文（w + store + session + tnt）。
type chunkWriteCtx struct {
	w       http.ResponseWriter
	store   *UploadStore
	session *ChunkedUploadSession
	tnt     *storage.Tenant
}

// verifyAndWriteChunk 分片 SHA-256 校验（比对失败回 200 让客户端重传）+ 限长 seek 直写 +
// session 位图更新。任一失败已回包并返回 ok=false；成功返回 (实际写入字节数, true)。
func (s *Service) verifyAndWriteChunk(c *chunkWriteCtx, uploadID string, chunkIndex int, chunkChecksum string, data []byte) (int64, bool) {
	serverChecksum := fmt.Sprintf("%x", sha256.Sum256(data))
	if !checksum.Equal(serverChecksum, chunkChecksum) {
		s.rt.logger().Warn("chunk SHA-256 不匹配", "upload_id", uploadID, "chunk_index", chunkIndex,
			"server", shortid.ShortHash(serverChecksum), "client", shortid.ShortHash(chunkChecksum),
			"session_chunk_size", c.session.ChunkSize)
		s.sendJSON(c.w, ChunkUploadResponse{
			Success:     false,
			ChunkIndex:  chunkIndex,
			ShouldRetry: true,
			Message:     "SHA-256 校验不匹配",
		}, http.StatusOK)
		return 0, false
	}

	// 限长分片直写：limit=该分片实际长度（末片短于 chunk_size）。
	offset := int64(chunkIndex) * c.session.ChunkSize
	limit := chunkLenAt(c.session, chunkIndex)
	written, err := s.writeChunkDirect(c.session, c.tnt, offset, limit, data)
	if err != nil {
		s.rt.logger().Error("写入在途临时文件失败", "upload_id", uploadID, "chunk_index", chunkIndex, "error", err)
		s.sendJSON(c.w, ChunkUploadResponse{Success: false, ChunkIndex: chunkIndex, ShouldRetry: true, Message: "写入分块失败"}, http.StatusInternalServerError)
		return 0, false
	}

	// 更新 c.session
	if err := c.store.MarkChunkReceived(uploadID, chunkIndex, serverChecksum); err != nil {
		s.rt.logger().Error("标记分块已接收失败", "upload_id", uploadID, "chunk_index", chunkIndex, "error", err)
		s.sendJSON(c.w, ChunkUploadResponse{Success: false, ChunkIndex: chunkIndex, ShouldRetry: true, Message: "更新状态失败"}, http.StatusInternalServerError)
		return 0, false
	}
	return written, true
}

// checkChunkAcceptable 检查会话是否可接受该分块：已完成 410 / 合并中 409（ShouldRetry，
// 瞬态窗口让 SDK 退避重试而非判死）/ 索引越界 400 / 幂等命中（同 checksum 已接收）→
// 200 跳过。任一情形已回包，返回 false；可接受返回 true。
func (s *Service) checkChunkAcceptable(w http.ResponseWriter, session *ChunkedUploadSession, uploadID string, chunkIndex int, chunkChecksum string) bool {
	if session.Completed {
		s.sendJSON(w, ChunkUploadResponse{Success: false, Message: "上传已完成，不接受新分块"}, http.StatusGone)
		return false
	}
	// 合并中屏障（C-3）：complete 的「全文件校验 → rename」期间不得再接受分块，
	// 否则该分块可能在 rename 之后改写临时文件（落盘内容 != 刚校验通过的内容）。
	// 此处必须**立即**拒绝（而非在 merge 锁上排队）。
	// ShouldRetry：合并是**瞬态**窗口（通常毫秒级），必须置 true 让 SDK 退避重试——否则 SDK
	// （pkg/client/chunked.go 仅在 should_retry=true 时重试）会把它当永久失败直接判死整个上传。
	// 该窗口在多进程共用同一会话时可达：SDK 的 uploadID 是 filename|size|mtime|checksum 的确定性散列。
	if session.Completing {
		s.sendJSON(w, ChunkUploadResponse{Success: false, ShouldRetry: true, Message: "上传正在合并中，暂不接受新分块"}, http.StatusConflict)
		return false
	}

	if chunkIndex < 0 || chunkIndex >= session.TotalChunks {
		s.sendJSON(w, ChunkUploadResponse{Success: false, Message: fmt.Sprintf("chunk_index %d 超出范围 [0, %d)", chunkIndex, session.TotalChunks)}, http.StatusBadRequest)
		return false
	}

	// 幂等：如果该块已接收且 checksum 匹配，直接返回成功
	if session.ReceivedChunks[chunkIndex] && session.ChunkChecksums[chunkIndex] == chunkChecksum {
		s.rt.logger().Debug("chunk 已存在，跳过", "upload_id", uploadID, "chunk_index", chunkIndex, "checksum", shortid.ShortHash(chunkChecksum))
		s.sendJSON(w, ChunkUploadResponse{Success: true, ChunkIndex: chunkIndex, Message: "分块已存在，跳过"}, http.StatusOK)
		return false
	}
	return true
}

// readChunkBodyOwned 读取 multipart 分块文件到内存（供 SHA-256 校验与直写数据源），
// **返回池条目所有权**而非独立拷贝：data 直接指向池条目底层数组（零拷贝返回），
// release() 归还池条目（调用方在**同一 goroutine 顺序**完成 sha256 与直写后调用，
// 归还后不得再持有对 data 的任何引用）。
//
// 与 #457（先拷贝后归还）的关系：当年为修 DATA RACE 引入「append 拷贝 + 立即归还」，
// 代价是每 chunk 多一次整块拷贝且池条目在 UploadChunk 内从不归还（返回值是独立拷贝，
// 调用方的 putChunkBody(&data) 是双重归还被删——池条目从此泄漏，仅靠 GC 回收）。
// 本实现把「归还时机」交给唯一使用方（UploadChunk 单 goroutine 顺序执行）：sha256 与
// writeChunkDirect 完成后才 release，归还后无引用 —— race 安全性与 #457 等价，且
// 消除每 chunk 的整块拷贝（Benchmark ChunkedUpload B/op 4MiB/op 级下降）并让池真正复用。
func readChunkBodyOwned(file multipart.File) (data []byte, release func(), err error) {
	bufp, _ := chunkBodyPool.Get().(*[]byte) //nolint:errcheck // pool 无错误返回，断言防御
	if bufp == nil {
		bufp = new([]byte)
		*bufp = make([]byte, 0, 64*1024)
	}
	buf := (*bufp)[:0]
	for {
		// 复用缓冲逐段读取；cap 不足时扩容（与 bytes.Buffer 同策略，避免逐字节增长）。
		// 扩容**原地更新池条目指向的切片**（*bufp = nb），始终只存在一个切片头——
		// 归还时 Put 同一个 bufp 指针，池内不会出现指向同一底层数组的多个切片（并发
		// Get 拿到不同条目即不同数组，无 race；曾因 Put(&buf) 存局部变量地址导致
		// 同数组被两个 goroutine 并发读写，CI -race 实测 DATA RACE）。
		if len(buf) == cap(buf) {
			nb := make([]byte, len(buf), 2*cap(buf))
			copy(nb, buf)
			buf = nb
			*bufp = nb
		}
		n, rerr := file.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			putChunkBody(bufp)
			return nil, nil, rerr
		}
	}
	// 所有权交给调用方：release 归还池条目（调用方用毕后调用，归还后无引用）。
	// 注意 data 的 len 与 cap：cap 可能 > len（扩容余量），release 后池条目可能被
	// 另一 goroutine Get 并复用底层数组 —— 调用方必须保证 release 前不再读 data。
	return buf, func() { putChunkBody(bufp) }, nil
}

// putChunkBody 归还 readChunkBodyOwned 分配的缓冲到 chunkBodyPool。
// bufp 恒为 readChunkBodyOwned 持有的**池条目指针**（Get 所得、扩容后仍同指针），
// 故每个池条目唯一对应一个底层数组，并发 Get 不会共享数组。
// 未清零：池内缓冲被再次取出时按长度切片使用，读取的数据会覆盖旧内容。
func putChunkBody(bufp *[]byte) {
	if bufp != nil {
		chunkBodyPool.Put(bufp)
	}
}

// chunkBodyPool 复用以 readChunkBodyOwned 为主的分块读取缓冲（默认 64 KiB 起步，自动增长
// 到分块实际大小）。池化避免每个分块请求都从零分配整块缓冲。
var chunkBodyPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 64*1024)
		return &b
	},
}

// writeChunkDirect 把已通过 checksum 校验的分片数据 seek 直写进在途整临时文件。
// root 相对 TempPath → Abs 派生绝对路径（防符号链接逃逸）+ os.OpenFile O_WRONLY；
// NewBoundWriter(offset, limit) 在 [offset, offset+limit) 限长写入（超限 io.EOF，防越界
// 写坏相邻分片），offset 保证乱序直写互不覆盖。返回实际写入字节数；data 超长时截断，
// 不足 limit 时按实际写（末片短于 chunk_size 属正常）。
func (s *Service) writeChunkDirect(session *ChunkedUploadSession, tnt *storage.Tenant, offset, limit int64, data []byte) (int64, error) {
	tmpFile, err := s.openSessionTempWrite(tnt, session)
	if err != nil {
		return 0, err
	}
	defer tmpFile.Close()

	bw := quota.NewBoundWriter(tmpFile, offset, limit, 0)
	n, err := bw.Write(data)
	if err != nil && err != io.EOF {
		return int64(n), fmt.Errorf("限长写入分片失败: %w", err)
	}
	return int64(n), nil
}
