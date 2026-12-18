// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// write.go 是文件服务**写面**的单次上传族（`POST /upload` 处理器及其私有辅助），自
// `pkg/server/upload_handler.go` 整族迁入（接收者由 *Handlers 改为 *Service，方法体只换
// 接收者与限定名）。批量的写面族见 rename.go / delete.go；目录族见 dirs.go。
//
// 跨族共享的纯函数 `atomicRenameRoot` 留在装配层（委托 `storage.Root.AtomicRename`）；
// `copyWithContext` 已收敛为 `internal/iocopy.CopyWithContext`（此前 pkg/files 与
// pkg/server 各有一份逐字相同的实现）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/internal/httpx"

	"github.com/cocomhub/sproxy/internal/iocopy"
	"github.com/cocomhub/sproxy/internal/size"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// hashPool 复用 SHA-256 hash 对象，减少每次上传的分配。
var hashPool = sync.Pool{
	New: func() any { return sha256.New() },
}

// headerVolume 是上传成功响应头：落盘目标卷名（多卷路由断言/客户端定位用；单卷向后兼容）。
const headerVolume = httpx.HeaderVolume

// uploadingLockUpload 是 FileLocks 锁池中「单次（非分块）上传」条目的值标记。
// 与 pkg/server.uploadingLockUpload 同值——该字面量是**跨层值契约**：装配层的
// isUploadingLockMarker 按它判定「条目是锁标记而非 upload_id」并在过期清理时跳过。值一旦
// 不被识别，长上传（>10 分钟）的锁条目会被当成过期会话删除，同 rel 并发上传重新放行。
// 两侧字面量相等由 `pkg/server/helper_impl_drift_test.go` 的源码级断言守卫。
const uploadingLockUpload = "upload"

// errMsgMissingChecksum 是缺少 X-File-Checksum 请求头时的响应文案（随写面自
// pkg/server/errors.go 迁入；该常量在 pkg/server 已无其他使用者）。
const errMsgMissingChecksum = "缺少 X-File-Checksum 请求头"

// parseUploadMultipart 解析上传请求的 multipart 表单，返回文件、文件信息、期望的 checksum 和错误。
// 请求体上限取配置 max_upload_bytes（roadmap P0；<=0 回落 1 GiB 默认）。
func (s *Service) parseUploadMultipart(w http.ResponseWriter, r *http.Request, logger *slog.Logger) (file multipart.File, handler *multipart.FileHeader, expectedChecksum string, ok bool) {
	limit := s.rt.uploadBodyLimit()
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	//nolint:gosec // G120 误报：请求体已由上一行 http.MaxBytesReader 限定为 size.UploadBodyLimit
	if err := r.ParseMultipartForm(size.MultipartBufSize); err != nil {
		// 请求体超限（max_upload_bytes）：标记 X-Auto-Chunked 头——客户端收到后
		// 自动转分块上传（roadmap 2.3 P0 大文件上限演进）。Go 1.26 的 MaxBytesReader
		// 超限返回 *http.MaxBytesError；解析失败（非超限）保持原 413 无头。
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			w.Header().Set(headerAutoChunk, "true")
		}
		logger.WarnContext(r.Context(), "解析 multipart 失败", "error", err.Error())
		s.sendJSON(w, UploadResponse{Success: false, Message: "请求体过大或解析失败"}, http.StatusRequestEntityTooLarge)
		return nil, nil, "", false
	}
	// I-3：multipart 解析不读到 EOF，读完全部 body 触发 bodyValidator 哈希校验。
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		s.sendJSON(w, UploadResponse{Success: false, Message: "请求体校验失败"}, http.StatusBadRequest)
		return nil, nil, "", false
	}

	file, handler, err := r.FormFile("file")
	if err != nil {
		logger.ErrorContext(r.Context(), "读取文件失败", "error", err.Error())
		s.sendJSON(w, UploadResponse{Success: false, Message: "读取文件失败"}, http.StatusBadRequest)
		return nil, nil, "", false
	}

	expectedChecksum = r.Header.Get(headerFileChecksum)
	if expectedChecksum == "" {
		file.Close()
		logger.WarnContext(r.Context(), "缺少 X-File-Checksum 请求头")
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgMissingChecksum}, http.StatusBadRequest)
		return nil, nil, "", false
	}
	return file, handler, expectedChecksum, true
}

// Upload 处理 POST /upload。
// 多卷（T4/T5）：卷路由选目标卷（ACL/placement/容量），成功响应头 X-Volume 标识落盘卷；
// 覆盖写 stay-home 到 home 卷（见下方注释）。
// 卷 IO 指标（roadmap §3 P1）：成功路径记 vol=res.VolumeName ok=true；失败提前 return 处记 ok=false。
// errBadPathEnc 是路径头编码非法的哨兵（上传返回 400）。
var errBadPathEnc = errors.New("X-File-Path-Enc 编码无效")

// uploadTargetPath 解析上传目标相对路径（按优先级，全部保留子目录）：
//
//  1. `X-File-Path-Enc`：百分号编码路径 —— 浏览器请求头只接受 ISO-8859-1，中文/日文/emoji
//     文件名无法放进明文头，而 multipart 的 filename 会被 Go 归一成 base（**丢子目录**）；
//  2. `X-File-Path`：明文路径（纯 ASCII，历史契约）；
//  3. multipart 的 filename（最后手段）。
func uploadTargetPath(r *http.Request, multipartName string) (string, error) {
	if enc := r.Header.Get(httpx.HeaderFilePathEnc); enc != "" {
		dec, err := url.PathUnescape(enc)
		if err != nil {
			return "", errBadPathEnc
		}
		return dec, nil
	}
	if p := r.Header.Get(httpx.HeaderFilePath); p != "" {
		return p, nil
	}
	return multipartName, nil
}

func (s *Service) Upload(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	trace := syncpkg.NewUploadTrace("simple", start)
	ctx := syncpkg.WithUploadTrace(r.Context(), trace)
	ioOK := false
	defer func() {
		if mr := s.rt.metricsRecorder(); mr != nil && !ioOK {
			mr.RecordVolumeIO("", "upload", time.Since(start), false)
		}
	}()
	logger := s.rt.logger()

	file, handler, expectedChecksum, ok := s.parseUploadMultipart(w, r, logger)
	if !ok {
		return
	}
	defer func() { _ = file.Close() }()
	trace.SetBytes(handler.Size)
	trace.RecordPhase(syncpkg.PhaseIngest, start, time.Now(), handler.Size)

	remotePathStr, perr := uploadTargetPath(r, handler.Filename)
	if perr != nil {
		// 编码不合法 ⇒ 明确拒绝，不静默回退成 base（否则文件会落到错误的目录）。
		s.sendJSON(w, UploadResponse{Success: false, Message: perr.Error()}, http.StatusBadRequest)
		return
	}

	// 随上传写入 .meta sidecar 的自定义元数据（方案①：X-File-Meta-Extra 头，base64(JSON)）。
	// 校验失败 → 400（fail-closed：不合法不落盘，宁缺毋滥）。
	metaExtra, merr := parseMetaExtraHeader(r.Header.Get(headerFileMetaExtra))
	if merr != nil {
		s.sendJSON(w, UploadResponse{Success: false, Message: "meta-extra 无效: " + merr.Error()}, http.StatusBadRequest)
		return
	}

	res, err := s.WriteFile(ctx, WriteFileInput{
		Owner:            s.rt.actorOf(r),
		RemotePath:       remotePathStr,
		ExplicitVol:      r.FormValue("volume"),
		ExpectedChecksum: expectedChecksum,
		ClientSize:       handler.Size,
		Mtime:            parseMTimeHeader(r),
		MetaExtra:        metaExtra,
	}, file)
	if err != nil {
		if he, ok := errors.AsType[*HTTPError](err); ok {
			// 上传冲突会附带服务端实际 checksum（历史契约：方便客户端决策）。
			s.sendJSON(w, UploadResponse{Success: false, Message: he.Message, Checksum: he.Checksum}, he.Status)
			return
		}
		s.sendJSON(w, UploadResponse{Success: false, Message: errMsgSaveFailed}, http.StatusInternalServerError)
		return
	}

	if res.VolumeName != "" {
		w.Header().Set(headerVolume, res.VolumeName)
	}
	w.Header().Set(headerFileChecksum, res.Checksum)
	s.sendJSON(w, UploadResponse{Success: true, Message: res.Message, Checksum: res.Checksum, Outcome: res.Outcome}, http.StatusOK)
	if s.rt.metricsRecorder() != nil {
		s.rt.metricsRecorder().RecordUpload(handler.Size)
		// 计量报告 owner 维度（roadmap 11.10-⑩ 片 2）：成功上传按请求主体记 per-owner 字节。
		if owner := s.rt.actorOf(r); owner != "" {
			s.rt.metricsRecorder().RecordUploadForOwner(owner, handler.Size)
		}
		// 卷 IO 指标（成功，带落盘卷名）。
		ioOK = true
		s.rt.metricsRecorder().RecordVolumeIO(res.VolumeName, "upload", time.Since(start), true)
	}
}

// parseMTimeHeader 解析 X-File-MTime（UnixNano）；缺失/非法/非正数返回 0（不设置）。
func parseMTimeHeader(r *http.Request) int64 {
	mtimeStr := r.Header.Get(headerFileMTime)
	if mtimeStr == "" {
		return 0
	}
	mtime, err := strconv.ParseInt(mtimeStr, 10, 64)
	if err != nil || mtime <= 0 {
		return 0
	}
	return mtime
}

// writeFileAtomicallyRoot 将 src 原子写入租户根内 rel 路径，同时计算 SHA-256 哈希。
// 在目标同目录创建唯一临时文件（root.OpenFile O_EXCL），写入完成后 root.Rename
// 原子替换，防止部分写入与并发冲突。全程 root 相对，不派生绝对路径（防符号链接逃逸）。
func writeFileAtomicallyRoot(ctx context.Context, root *storage.Root, rel string, src io.Reader) (checksum string, written int64, err error) {
	dir := filepath.Dir(rel)
	base := filepath.Base(rel)
	tmpRel := filepath.Join(dir, base+".tmp."+fmt.Sprintf("%d", time.Now().UnixNano()))
	tmpFile, err := root.OpenFileEncrypted(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", 0, fmt.Errorf("创建临时文件失败: %w", err)
	}
	defer func() { _ = root.Remove(tmpRel) }()

	h, ok := hashPool.Get().(hash.Hash)
	if !ok {
		return "", 0, fmt.Errorf("hashPool 返回非 hash.Hash 类型")
	}
	hash := h
	hash.Reset()
	defer hashPool.Put(hash)
	mw := io.MultiWriter(tmpFile, hash)
	written, err = iocopy.CopyWithContext(ctx, mw, src)
	if err != nil {
		tmpFile.Close()
		return "", written, fmt.Errorf("写入临时文件失败: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return "", written, fmt.Errorf("关闭临时文件失败: %w", err)
	}
	checksum = hex.EncodeToString(hash.Sum(nil))
	if err := atomicRenameRoot(root, tmpRel, rel); err != nil {
		return checksum, written, fmt.Errorf("重命名临时文件失败: %w", err)
	}
	return checksum, written, nil
}
