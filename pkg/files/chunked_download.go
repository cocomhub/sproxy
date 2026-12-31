// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"

	"github.com/cocomhub/sproxy/internal/size"
	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// parseChunkRange 从查询参数中解析 offset 和 length。
// 返回解析后的 offset、length 和是否解析成功的标志。
// 分块下载的**用户可见错误文案**（唯一来源）。
//
// 为什么提常量：`offset 超出文件大小` 曾在 3 个函数里各写一份 —— 文案重复本身是 S1192 问题，
// 更麻烦的是**变异验证会打错站点**（2026-12-04 实测：改了一个站点测试仍绿，因为被测路径用的是
// 另一处）。列请求的失败面只有这几个结论，集中定义后调用点不会漂移。
const (
	msgChunkOffsetBeyondEOF = "offset 超出文件大小"
	msgChunkBadRange        = "无效的 offset 或 length"
	msgChunkIsDir           = "不能下载目录"
)

func parseChunkRange(r *http.Request, cfgChunkSize int64) (offset, length int64, ok bool) {
	offset = int64(0)
	length = cfgChunkSize
	if length <= 0 {
		length = size.DefaultChunkSize
	}

	if offsetStr := r.URL.Query().Get("offset"); offsetStr != "" {
		parsed, err := strconv.ParseInt(offsetStr, 10, 64)
		if err != nil || parsed < 0 {
			return 0, 0, false
		}
		offset = parsed
	}
	if lengthStr := r.URL.Query().Get("length"); lengthStr != "" {
		parsed, err := strconv.ParseInt(lengthStr, 10, 64)
		if err != nil || parsed <= 0 {
			return 0, 0, false
		}
		length = min(parsed, size.MaxChunkHashBuf)
	}
	return offset, length, true
}

// seekAndReadFile 从已打开的文件句柄 seek 到指定偏移、读取指定长度的数据。
// 返回数据内容和其 SHA-256 checksum。调用方负责打开与关闭文件。
// 普通下载经租户根打开后复用此函数（chunked_download 迁移到 Tenant API）。
// 入参 file 为 *os.File（非加密卷）或解密流（加密卷，见 DownloadChunk）。
func (s *Service) seekAndReadFile(file io.ReadSeeker, offset, length int64) (data []byte, checksum string, release func(), err error) {
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		s.rt.logger().Error("文件 seek 失败", "error", err)
		return nil, "", nil, err
	}

	// 读入缓冲区并计算 hash（4MiB 池化；调用方写完响应后 release，避免每块一次大分配）
	bufp, data := acquireChunkBuf(length)
	release = func() { releaseChunkBuf(bufp, data) }
	if _, err := io.ReadFull(file, data); err != nil {
		if errors.Is(err, io.EOF) {
			releaseChunkBuf(bufp, data)
			return nil, "", nil, nil
		}
		releaseChunkBuf(bufp, data)
		return nil, "", nil, fmt.Errorf("读取分块数据失败: %w", err)
	}

	chunkHash := sha256.Sum256(data)
	return data, hex.EncodeToString(chunkHash[:]), release, nil
}

// readFromStream 从已 Discard 到目标偏移的解密流读取 length 字节并计算 SHA-256。
// 加密卷分块下载专用（解密流无任意 Seek）。
func (s *Service) readFromStream(r io.Reader, length int64) (data []byte, checksum string, release func(), err error) {
	bufp, data := acquireChunkBuf(length)
	n, rerr := io.ReadFull(r, data)
	if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
		releaseChunkBuf(bufp, data)
		return nil, "", nil, fmt.Errorf("读取分块数据失败: %w", rerr)
	}
	data = data[:n]
	chunkHash := sha256.Sum256(data)
	return data, hex.EncodeToString(chunkHash[:]), func() { releaseChunkBuf(bufp, data) }, nil
}

// openChunkReader 优先使用底层的分块专用读取源（Capability：已有逐块校验 ⇒ 免整文件
// VerifyReadSeeker/meta 读），未实现则回落通用 Open（语义不变）。
func (s *Service) openChunkReader(ctx context.Context, dp DownloadPath) (SeekReadCloser, error) {
	if cs, ok := dp.Source.(ChunkSource); ok {
		return cs.OpenChunk(ctx)
	}
	return dp.Source.Open(ctx)
}

// serveExternalChunk 服务外部卷（secretdata/私密外部卷）的分块下载：经服务端读取源
// Seek 到 offset 后读 length 字节（RangeSeeker 明文逻辑 offset，段级解密）。外部卷
// 无 per-tenant checksum 台账，X-File-Checksum 不回（与本地卷语义差异，文档明示）。
func (s *Service) serveExternalChunk(w http.ResponseWriter, r *http.Request, dp DownloadPath, offset, length int64) {
	start := time.Now()
	info, serr := dp.Source.Stat(r.Context())
	if serr != nil {
		s.rt.logger().Error("外部卷 chunk stat 失败", "file_name", dp.Filename, "volume", dp.VolumeName, "error", serr.Error())
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgOpenFileFailed}, http.StatusInternalServerError)
		return
	}
	if info.IsDir() {
		s.sendJSON(w, UploadResponse{Success: false, Message: msgChunkIsDir}, http.StatusBadRequest)
		return
	}
	fileSize := info.Size()
	if offset >= fileSize {
		if fileSize == 0 && offset == 0 {
			// 空文件：200 + 0 字节，**不发 Content-Range**（与本地路径 chunkReadParams 同口径）。
			// 历史缺陷（2026-12-04 同一批）：这里曾调 `setChunkResponseHeaders(…,0,0,0)` ⇒
			// `Content-Range: bytes 0--1/0`（first>last 且 /0，RFC 7233 非法）；本地路径已改用
			// setEmptyChunkHeaders，外部卷路径被漏掉。
			setEmptyChunkHeaders(w, dp.Filename)
			w.WriteHeader(http.StatusOK)
			return
		}
		s.sendJSON(w, UploadResponse{Success: false, Message: msgChunkOffsetBeyondEOF}, http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if offset+length > fileSize {
		length = fileSize - offset
	}
	if length > size.MaxChunkHashBuf {
		length = size.MaxChunkHashBuf
	}
	seeker, oerr := s.openChunkReader(s.chunkRangeContext(r, dp, offset, length), dp)
	if oerr != nil {
		s.rt.logger().Error("外部卷 chunk 打开失败", "file_name", dp.Filename, "volume", dp.VolumeName, "error", oerr.Error())
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgOpenFileFailed}, http.StatusInternalServerError)
		return
	}
	defer seeker.Close()
	if _, serr := seeker.Seek(offset, io.SeekStart); serr != nil {
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgFileReadFailed}, http.StatusInternalServerError)
		return
	}
	// 精确长度 + 池化缓冲：`io.ReadAll` 曾从 512B 指数扩容并多次复制（4MiB 块 ≈ 30 次分配）；
	// 现在按 length 取缓冲（≤4MiB 从池复用，超出则精确分配），写完后清零归还（明文不跨请求残留）。
	bufp, buf := acquireChunkBuf(length)
	defer releaseChunkBuf(bufp, buf)
	n, rerr := io.ReadFull(seeker, buf)
	if rerr != nil && !errors.Is(rerr, io.ErrUnexpectedEOF) && !errors.Is(rerr, io.EOF) {
		s.logReadFailureThrottled(dp.Filename, "", rerr)
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgFileReadFailed}, http.StatusInternalServerError)
		return
	}
	data := buf[:n]
	// **短读必须报错（2026-12-03 实测缺陷）**：`Content-Length` 写的是请求的 `length`，
	// 若底层提前 EOF（窗口流结束/对象被截断）而这里放行，响应体就比头短 ⇒ 客户端在
	// **末块**会按 EOF 收尾 ⇒ **静默产出损坏文件**（大小对、内容缺）。宁可 500 让客户端重试。
	if int64(len(data)) != length {
		s.rt.logger().Error("外部卷分块短读（拒绝返回不完整数据）",
			"file_name", dp.Filename, "volume", dp.VolumeName,
			"offset", offset, "want", length, "got", len(data))
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgFileReadFailed}, http.StatusInternalServerError)
		return
	}
	// 外部卷无 checksum 台账：仅回本块 X-Chunk-Checksum（本地计算）。
	chunkHash := sha256.Sum256(data)
	setChunkResponseHeaders(w, dp.Filename, offset, length, fileSize)
	w.Header().Set("X-Chunk-Checksum", hex.EncodeToString(chunkHash[:]))
	s.writeExternalChunkBody(w, r, dp, data, start)
}

// writeExternalChunkBody 写出外部卷分块响应体（限速 + 字节计数）并按与整文件 /download
// 同口径记成功计量：全局字节 + **per-owner 字节**（计量报告 owner 维度，roadmap 11.10-⑩
// 片 2）+ 卷 IO。
//
// 独立成函数（其一为收敛 serveExternalChunk 的 gocognit）：per-owner 归属是成功计量的
// 一部分，此前本条路径只记全局 + 卷 IO ⇒ 经 `/download/chunk` 拉取外部卷（secretdata 加密
// 卷 / 私密外部卷）的字节在 owner 维度被整段漏计。
func (s *Service) writeExternalChunkBody(w http.ResponseWriter, r *http.Request, dp DownloadPath, data []byte, start time.Time) {
	cw := &countingWriter{ResponseWriter: w}
	limited := limitResponseWriter(s.rt.bandwidthLimiter(), normalizeOwner(s.rt.actorOf(r)), cw)
	w.WriteHeader(http.StatusOK)
	_, _ = limited.Write(data)
	mr := s.rt.metricsRecorder()
	if mr == nil {
		return
	}
	written := cw.count.Load()
	mr.RecordDownload(written)
	if owner := s.rt.actorOf(r); owner != "" {
		mr.RecordDownloadForOwner(owner, written)
	}
	mr.RecordVolumeIO(dp.VolumeName, "download", time.Since(start), true)
}

// setChunkResponseHeaders 设置分块下载的响应头。
func setChunkResponseHeaders(w http.ResponseWriter, filename string, offset, length, fileSize int64) {
	w.Header().Set(headerContentType, httpx.ContentTypeForName(filename))
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, fileSize))
	w.Header().Set("Content-Disposition", httpx.ContentDisposition(filename))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", length))
}

// setEmptyChunkHeaders 设置**零长度**分块响应的头（不带 Content-Range）。
//
// 为什么不发 Content-Range：`bytes 0--1/0` 非法（first>last）；而 `bytes */0` 只允许出现在
// 416 响应里。零长度 200 响应按 RFC 只需 Content-Length: 0。
func setEmptyChunkHeaders(w http.ResponseWriter, filename string) {
	w.Header().Set(headerContentType, httpx.ContentTypeForName(filename))
	w.Header().Set("Content-Disposition", httpx.ContentDisposition(filename))
	w.Header().Set("Content-Length", "0")
}

// DownloadChunk 下载文件的指定分块。
//
// 参数：
//   - filename: 文件名（普通下载经 ValidateFilePath 校验；kind=cloud_archive 时为归档名）
//   - kind: 可选（cloud_archive 走归档目录拼接）
//   - offset: 起始偏移量（默认 0）
//   - length: 分块长度（默认 4 MiB）
//
// 响应头：
//   - Content-Range: bytes offset-(offset+length-1)/fileSize
//   - X-Chunk-Checksum: 本块的 SHA-256
//   - X-File-Checksum: 完整文件的 SHA-256（若 ChecksumStore 有记录）
func (s *Service) DownloadChunk(w http.ResponseWriter, r *http.Request) {
	dp, err := s.rt.resolveDownloadPath(r)
	if err != nil {
		s.writeDownloadPathError(w, err)
		return
	}

	// 解析 offset 和 length
	offset, length, ok := parseChunkRange(r, s.rt.chunkSize())
	if !ok {
		s.sendJSON(w, UploadResponse{Success: false, Message: msgChunkBadRange}, http.StatusBadRequest)
		return
	}

	// **外部卷分块（2026-10-05 评审 Critical 修复）**：外部卷命中时 dp.Tenant 为 nil
	// （无 *storage.Root），原 `root := dp.Tenant.Root()` 会 nil panic。按 A/B/C 态：
	//   - RedirectURL 非空（明文外部卷未私密）→ 302 直链（客户端跟随后 Range 直取）。
	//   - Source 非 nil（secretdata 加密卷 / 私密外部卷）→ 经服务端读取源 Seek+Read
	//     指定段（RangeSeeker 明文逻辑 offset，段级解密）。
	//   - 否则（本地卷）→ 走既有 Tenant.Root() 路径。
	if dp.RedirectURL != "" {
		http.Redirect(w, r, dp.RedirectURL, http.StatusFound)
		return
	}
	if dp.Source != nil {
		s.serveExternalChunk(w, r, dp, offset, length)
		return
	}

	// 所有下载 kind 均经租户根打开（root 相对，防符号链接逃逸）。
	root := dp.Tenant.Root()
	// 显式请求密文（?ciphertext=1）时按原始字节走「非加密」分块路径（offset/length/size
	// 均为密文坐标，与存量 meta sidecar 口径一致）；否则加密卷走解密流。
	encrypted := root.IsEncrypted() && !dp.Ciphertext
	// 先定分块边界（offset/length/fileSize）再打开句柄：加密卷的 fileSize 需为**明文**
	// 长度，offset 越界才能先回 416（原顺序先打开+丢弃 offset → 越界时 500）。
	length, fileSize, ok := s.chunkReadParams(w, root, dp, offset, length)
	if !ok {
		return
	}
	file, fcloser, ok := s.openChunkSource(w, root, dp, encrypted, offset)
	if !ok {
		return
	}
	// P2-3 修复：本地（非加密）分块下载也接 meta 逐分块校验（与 /download 一致）。
	file, fcloser, ok = s.maybeWrapChunkVerify(w, r, root, dp, file, fcloser, encrypted)
	if !ok {
		return
	}
	defer func() {
		if fcloser != nil {
			_ = fcloser.Close()
		}
	}()

	data, serverChecksum, release, ok := s.readChunkData(w, dp, file, encrypted, offset, length)
	if !ok {
		return
	}
	if release != nil {
		defer release()
	}

	s.writeChunkSuccess(&chunkResp{w: w, r: r, dp: dp}, offset, length, fileSize, serverChecksum, data)
}

// openChunkSource 按是否加密卷打开可随机读的数据源并错误回包。
// 加密卷走 OpenDecrypted 解密流（丢弃 offset 字节 + Seek 重开），普通卷直接 Open。
// 失败时已写好 JSON 响应，返回 ok=false。
func (s *Service) openChunkSource(w http.ResponseWriter, root *storage.Root, dp DownloadPath, encrypted bool, offset int64) (io.ReadSeeker, io.Closer, bool) {
	if encrypted {
		return s.openEncryptedChunkSource(w, root, dp, offset)
	}
	return s.openPlainChunkSource(w, root, dp)
}

// maybeWrapChunkVerify 给本地非加密分块源接 meta 逐分块校验（P2-3）。返回
// (file, closer, ok)：ok=false = 已写错误响应（调用方直接 return）；加密卷/未装配/无
// meta → 原值直通零回归。构造时 extent 探测 + 读入时凡完整覆盖的 meta 分块逐块比对。
func (s *Service) maybeWrapChunkVerify(w http.ResponseWriter, r *http.Request, root *storage.Root, dp DownloadPath, file io.ReadSeeker, fcloser io.Closer, encrypted bool) (io.ReadSeeker, io.Closer, bool) {
	if encrypted {
		// 加密流由卷内 GCM 自校验，且解密流不支持任意 Seek（仅 0 重开）。
		return file, fcloser, true
	}
	vf, verr := s.rt.verifyDownload(r.Context(), root, dp.Rel, seekReadCloser{ReadSeeker: file, Closer: fcloser})
	if verr != nil {
		s.rt.logger().Error("分块下载校验装配失败", "file_name", dp.Filename, "error", verr.Error())
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgOpenFileFailed}, http.StatusInternalServerError)
		if fcloser != nil {
			_ = fcloser.Close()
		}
		return nil, nil, false
	}
	if vf != nil {
		return vf, vf, true // 包装器 Close 委托底层，避免重复关原句柄
	}
	return file, fcloser, true
}

// openEncryptedChunkSource 打开加密卷解密流并定位到明文 offset。
//
// 解密流现在支持正偏移 SeekStart（`encReadCloser.seekStart` 走 `SeekPlain`：只读每块 4B
// 长度头并 Seek，不解密前缀块）。旧实现 `io.CopyN(io.Discard, rc, offset)` 会把 offset
// 之前的所有块都解密——16 GiB 文件的末尾 4 MiB 分块要解密 16 GiB（O(offset)），分块下载
// 在越靠后越慢。定位统一交给 Seek，保持与整文件 Range/播放器拖动同一快速路径。
func (s *Service) openEncryptedChunkSource(w http.ResponseWriter, root *storage.Root, dp DownloadPath, offset int64) (io.ReadSeeker, io.Closer, bool) {
	rc, oerr := root.OpenDecrypted(dp.Rel)
	if oerr != nil {
		if os.IsNotExist(oerr) {
			s.sendJSON(w, UploadResponse{Success: false, Message: errMsgFileNotFound}, http.StatusNotFound)
		} else {
			s.sendJSON(w, UploadResponse{Success: false, Message: errMsgAccessFile}, http.StatusInternalServerError)
		}
		return nil, nil, false
	}
	rs, ok := rc.(io.ReadSeeker)
	if !ok {
		_ = rc.Close()
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgAccessFile}, http.StatusInternalServerError)
		return nil, nil, false
	}
	// 偏移超出明文长度（并发截断/越界）→ 416（与 chunkReadParams 同语义）。
	if serr := seekDecryptedStart(rs, offset); serr != nil {
		_ = rc.Close()
		s.sendJSON(w, UploadResponse{Success: false, Message: msgChunkOffsetBeyondEOF}, http.StatusRequestedRangeNotSatisfiable)
		return nil, nil, false
	}
	return rs, rc, true
}

// seekDecryptedStart 把解密流定位到明文 offset：offset<=0 不重开；正偏移走 Seek
// （OpenDecrypted 实现为块头跳过），绝不能 Read/CopyN 丢弃前缀。
func seekDecryptedStart(rs io.ReadSeeker, offset int64) error {
	if offset <= 0 {
		return nil
	}
	_, err := rs.Seek(offset, io.SeekStart)
	return err
}

// openPlainChunkSource 打开普通（非加密）卷文件句柄。
func (s *Service) openPlainChunkSource(w http.ResponseWriter, root *storage.Root, dp DownloadPath) (io.ReadSeeker, io.Closer, bool) {
	f, oerr := root.Open(dp.Rel)
	if oerr != nil {
		if os.IsNotExist(oerr) {
			s.sendJSON(w, UploadResponse{Success: false, Message: errMsgFileNotFound}, http.StatusNotFound)
		} else {
			s.sendJSON(w, UploadResponse{Success: false, Message: errMsgAccessFile}, http.StatusInternalServerError)
		}
		return nil, nil, false
	}
	return f, f, true
}

// chunkReadParams 校验并截断分块边界：**加密卷明文路径**取逻辑（明文）大小作越界判断
// 与 `Content-Range` 总量（`root.Stat` 是密文长度，会让响应声明 > 实际写出字节——
// 第 5 轮对抗评审 P1）；`?ciphertext=1` 时按密文坐标（与存量 sidecar 一致）。
// 空文件（size 0 且 offset 0）返回 200 + 0 字节；offset 越界回 416；length 截断到
// 文件剩余长度与保护上限。失败时已写好响应，返回 ok=false。
func (s *Service) chunkReadParams(w http.ResponseWriter, root *storage.Root, dp DownloadPath, offset, length int64) (int64, int64, bool) {
	var fileSize int64
	if dp.Ciphertext {
		if st, e := root.Stat(dp.Rel); e == nil {
			fileSize = st.Size()
		} else if os.IsNotExist(e) {
			s.sendJSON(w, UploadResponse{Success: false, Message: errMsgFileNotFound}, http.StatusNotFound)
			return 0, 0, false
		} else {
			s.rt.logger().Error("分块下载 stat（密文）失败", "file_name", dp.Filename, "error", e.Error())
			s.sendJSON(w, UploadResponse{Success: false, Message: errMsgAccessFile}, http.StatusInternalServerError)
			return 0, 0, false
		}
	} else if ls, e := root.LogicalSize(dp.Rel); e == nil {
		fileSize = ls
	} else if os.IsNotExist(e) {
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgFileNotFound}, http.StatusNotFound)
		return 0, 0, false
	} else {
		s.rt.logger().Error("分块下载 stat（逻辑大小）失败", "file_name", dp.Filename, "error", e.Error())
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgAccessFile}, http.StatusInternalServerError)
		return 0, 0, false
	}
	if offset >= fileSize {
		if fileSize == 0 && offset == 0 {
			// 空文件：200 + 0 字节，**不发 Content-Range**。
			//
			// 历史缺陷（2026-12-04 实测）：这里曾调 `setChunkResponseHeaders(…,0,0,0)` ⇒
			// `Content-Range: bytes 0--1/0`（first > last，且 `/0` 是零长度）—— RFC 7233 非法，
			// 部分客户端会解析失败或把它当成「有 0 字节区间」。零长度响应不需要 Content-Range。
			setEmptyChunkHeaders(w, dp.Filename)
			w.WriteHeader(http.StatusOK)
			return 0, 0, false
		}
		s.sendJSON(w, UploadResponse{Success: false, Message: msgChunkOffsetBeyondEOF}, http.StatusRequestedRangeNotSatisfiable)
		return 0, 0, false
	}
	// 截断 length 使其不超过文件剩余长度和保护上限
	if offset+length > fileSize {
		length = fileSize - offset
	}
	if length > size.MaxChunkHashBuf {
		length = size.MaxChunkHashBuf
	}
	return length, fileSize, true
}

// readChunkData 读取分块数据（加密卷走解密流、普通卷走 seek+读），失败回包 JSON。
func (s *Service) readChunkData(w http.ResponseWriter, dp DownloadPath, file io.ReadSeeker, encrypted bool, offset, length int64) ([]byte, string, func(), bool) {
	var data []byte
	var serverChecksum string
	var release func()
	var err error
	if encrypted {
		data, serverChecksum, release, err = s.readFromStream(file, length)
	} else {
		data, serverChecksum, release, err = s.seekAndReadFile(file, offset, length)
	}
	if err == nil && int64(len(data)) != length {
		// 底层提前 EOF/截断：不得 200 + 短体（客户端会按 Content-Length 取到 EOF、静默产出损坏文件）。
		if release != nil {
			release()
		}
		err = fmt.Errorf("分块短读: want=%d got=%d", length, len(data))
	}
	if err != nil {
		s.logReadFailureThrottled(dp.Filename, "", err)
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgFileReadFailed}, http.StatusInternalServerError)
		return nil, "", nil, false
	}
	return data, serverChecksum, release, true
}

// seekReadCloser 把分离的 io.ReadSeeker + io.Closer 组合为 files.SeekReadCloser
// （分块下载接 meta 校验包装用；Open 返回的普通卷文件即此形态）。
type seekReadCloser struct {
	io.ReadSeeker
	io.Closer
}

// chunkResp 承载一次分块下载响应的写上下文（S107：收敛 writeChunkSuccess 的 w/r/dp 参数）。
type chunkResp struct {
	w  http.ResponseWriter
	r  *http.Request
	dp DownloadPath
}

// writeChunkSuccess 写分块下载成功响应：响应头 + 完整文件 checksum + 数据 + 计量。
func (s *Service) writeChunkSuccess(c *chunkResp, offset, length, fileSize int64, serverChecksum string, data []byte) {
	setChunkResponseHeaders(c.w, c.dp.Filename, offset, length, fileSize)
	// 完整文件 checksum（per-tenant + 根内相对 key）。
	// **密文导出模式（?ciphertext=1）必须跳过**：台账里存的是**明文** sha256（上传时对明文流计算），
	// 而本响应的实体是**密文**字节 —— 回明文哈希 = 坐标混用（客户端按该头校验必然失配、误判损坏），
	// 且与整文件密文导出面（openCiphertext 刻意不返回 checksum）语义相反。
	if !c.dp.Ciphertext {
		if csStore, csKey := s.checksumStoreForRead(c.dp); csStore != nil {
			if cs, ok := checksumGet(csStore, c.dp.VolumeName, csKey); ok {
				c.w.Header().Set(headerFileChecksum, cs)
				// 与 /download 一致：强校验器 ETag ⇒ 客户端可校验「同一文件」（分块面
				// 每次响应都带，变化可被及早发现，不必等到整文件收尾校验）。
				c.w.Header().Set("ETag", `"`+cs+`"`)
			}
		}
	}
	c.w.Header().Set("X-Chunk-Checksum", serverChecksum)
	c.w.WriteHeader(http.StatusOK)
	// **带宽限速**（与整文件 /download、外部卷 serveExternalChunk 一致）：本地分块路径
	// 此前直写 c.w ⇒ 开启 rate_limit.bandwidth 时 /download/chunk 完全绕过限速（公平性缺口）。
	cw := &countingWriter{ResponseWriter: c.w}
	limited := limitResponseWriter(s.rt.bandwidthLimiter(), normalizeOwner(s.rt.actorOf(c.r)), cw)
	n, writeErr := limited.Write(data)
	if writeErr != nil {
		s.rt.logger().Warn("写入分块响应失败", "error", writeErr)
	}
	if writeErr == nil && s.rt.metricsRecorder() != nil {
		s.rt.metricsRecorder().RecordDownload(int64(n))
		// 计量报告归属 owner 维度（roadmap 11.10-⑩）：成功分块下载按请求主体记 per-owner 字节。
		if owner := s.rt.actorOf(c.r); owner != "" {
			s.rt.metricsRecorder().RecordDownloadForOwner(owner, int64(n))
		}
	}
}

// writeDownloadPathError 把 ResolveDownloadPath 返回的错误映射为统一 JSON 响应。
// 与 pkg/server.writeDownloadPathError 语义一致：带 HTTP 状态码的解析错误（装配层经
// HTTPError 传入，对应 pkg/server 的 *downloadPathError）按其状态码与文案回包；其余一律
// 400 + 无效文件名。
func (s *Service) writeDownloadPathError(w http.ResponseWriter, err error) {
	if he, ok := errors.AsType[*HTTPError](err); ok {
		s.sendJSON(w, UploadResponse{Success: false, Message: he.Message}, he.Status)
		return
	}
	s.sendJSON(w, UploadResponse{Success: false, Message: errMsgInvalidFilename}, http.StatusBadRequest)
}

// checksumStoreForRead 返回分块下载的 checksum 存储与 key。
// 所有下载 kind 均走 per-tenant store + 根内相对路径（无 owner 前缀；store 按 dp.Tenant.ID 取，
// 与写端 ChecksumStoreFor(owner) 一致）。per-tenant store 不可用时返回 nil（调用方跳过
// checksum 响应头）。
//
// 按接缝判据「可派生能力不新增字段」，本方法由 ChecksumStoreFor 派生（原
// pkg/server.checksumStoreForRead 仅做同一件事 + 取 dp.rel）。
func (s *Service) checksumStoreForRead(dp DownloadPath) (checksum.ChecksumStoreIface, string) {
	if dp.Tenant == nil {
		return nil, ""
	}
	cs := s.rt.checksumStore(dp.Tenant.ID)
	if cs == nil {
		return nil, ""
	}
	return cs, dp.Rel
}

// ---- 分块读取缓冲池（4MiB 窗口）----
//
// 4MiB 块在并发下载下频繁分配会造成 GC 压力；池化 + 归还前清零（明文不得跨请求残留）。
// 超过池容量的块仍精确分配（不把超大块塞回池，避免常驻大内存）。
const chunkBufPoolCap = 4 << 20

var chunkBufPool = sync.Pool{New: func() any {
	b := make([]byte, chunkBufPoolCap)
	return &b
}}

func acquireChunkBuf(n int64) (*[]byte, []byte) {
	p, ok := chunkBufPool.Get().(*[]byte)
	if !ok {
		b := make([]byte, chunkBufPoolCap)
		p = &b
	}
	if int64(cap(*p)) < n {
		return nil, make([]byte, n)
	}
	return p, (*p)[:n]
}

func releaseChunkBuf(p *[]byte, b []byte) {
	if p == nil {
		return
	}
	// 清零整个池块（不只是本次长度）：此前更长的读可能留下明文尾巴。
	clear((*p)[:cap(*p)])
	*p = (*p)[:cap(*p)]
	chunkBufPool.Put(p)
}
