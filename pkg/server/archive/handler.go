// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archive

// handler.go 是归档打包的 **HTTP 面**（`POST /api/archive` 与 `GET /api/archive-dir`）。
//
// 迁移史（Phase 6）：此前位于装配根 `pkg/server/archive.go`（557 行 / 2 个 handler + 15 个
// 打包 helper）。tar 写入助手（`AddFileToTar`）本来就在本包，HTTP 面归位后本包即归档域的
// 完整实现；装配层只注入窄能力（租户解析 / 卷视图 / 归档密钥 / 审计 / 日志）。
//
// 语义要点（迁移逐字保留，判据 32）：
//   - 流式打包（io.Pipe，不落盘）；压缩算法选型空 = gzip，非法值 400（不静默回退）；
//   - 双层加密选型 fail-closed：未注册算法在响应头前拦截；密钥缺失在 pipe 内报错；
//   - **不得静默缺项**：文件不在可归档视图 / 位于外部卷 ⇒ 聚合错误上抛（不是「成功但少文件」）；
//   - 多卷目录归档：逐卷收集存在该目录的卷租户打包（默认卷被 ACL 排除时不参与）。

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/internal/httpx"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/compressx"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// tarGZExt 是目录归档的文件扩展名。
const tarGZExt = ".tar.gz"

// msgBadRequest 是请求体校验失败的统一文案。
const msgBadRequest = "请求体校验失败"

// Request 是 POST /api/archive 的请求体。
type Request struct {
	Files []string `json:"files"`
	// Encrypt 为 true 时归档输出 AES-256-GCM 流式加密（.tar.gz.aes）；密钥来自 ArchiveKey。
	Encrypt bool `json:"encrypt"`
	// Cipher 是加密算法选型：空 = aes-256-gcm（默认）；与 Encrypt 同用。
	Cipher string `json:"cipher,omitempty"`
	// Compression 是归档压缩算法选型：空 = gzip（默认，零回归）；gzip/zstd/brotli
	// 经 compressx 解析，非法值 400（不静默回退）。
	Compression string `json:"compression,omitempty"`
}

// Deps 是归档 HTTP 面的窄能力（装配态经回调注入，判据 51）。
type Deps struct {
	// TenantFor 解析 owner 的默认卷租户（nil = 不可用）。
	TenantFor func(owner string) *storage.Tenant
	// AllVolumes 返回卷集合快照（nil = 旧装配，走唯一根路径）。
	AllVolumes func() []volume.Volume
	// LocateOwnerFile 定位 owner 的 rel 实际所在卷（唯一实现在 pkg/volume）。
	LocateOwnerFile func(owner, rel string) (volume.Resolution, bool)
	// IsExternalOnly 报告 rel 是否只存在于外部卷（服务端归档不支持，必须显式报错）。
	IsExternalOnly func(owner, rel string) bool
	// DefaultVolumeAllows 报告 owner 是否被允许访问默认卷（ACL 排除时 legacy 不可见）。
	DefaultVolumeAllows func(owner string) bool
	// LocalVolumeFileExists 探测某卷本地根上是否存在该 rel（多卷目录归档用）。
	LocalVolumeFileExists func(volName, owner, rel string) (bool, error)
	// VolumeTenant 取指定卷上 owner 的租户（nil = 不可用）。
	VolumeTenant func(volName, owner string) *storage.Tenant
	// ArchiveKey 返回归档加密密钥（32B；未配置/读失败 → nil ⇒ 加密归档 fail-closed）。
	ArchiveKey func() []byte
	// Audit 记录业务审计（归档写动作留痕）；nil = 不记录。
	Audit func(ctx context.Context, action, objectType, object, result, detail string)
	// Logger 是业务日志器（nil → slog.Default）。
	Logger *slog.Logger
}

// Service 是归档 HTTP 面的载体。
type Service struct{ d Deps }

// New 构造归档 HTTP 面。
func New(d Deps) *Service { return &Service{d: d} }

func (s *Service) logger() *slog.Logger {
	if s == nil || s.d.Logger == nil {
		return slog.Default()
	}
	return s.d.Logger
}

func (s *Service) tenantFor(owner string) *storage.Tenant {
	if s == nil || s.d.TenantFor == nil {
		return nil
	}
	return s.d.TenantFor(owner)
}

func (s *Service) allVolumes() []volume.Volume {
	if s == nil || s.d.AllVolumes == nil {
		return nil
	}
	return s.d.AllVolumes()
}

func (s *Service) locateOwnerFile(owner, rel string) (volume.Resolution, bool) {
	if s == nil || s.d.LocateOwnerFile == nil {
		return volume.Resolution{}, false
	}
	return s.d.LocateOwnerFile(owner, rel)
}

func (s *Service) isExternalOnly(owner, rel string) bool {
	if s == nil || s.d.IsExternalOnly == nil {
		return false
	}
	return s.d.IsExternalOnly(owner, rel)
}

func (s *Service) defaultVolumeAllows(owner string) bool {
	if s == nil || s.d.DefaultVolumeAllows == nil {
		return true
	}
	return s.d.DefaultVolumeAllows(owner)
}

func (s *Service) localVolumeFileExists(volName, owner, rel string) (bool, error) {
	if s == nil || s.d.LocalVolumeFileExists == nil {
		return false, nil
	}
	return s.d.LocalVolumeFileExists(volName, owner, rel)
}

func (s *Service) volumeTenant(volName, owner string) *storage.Tenant {
	if s == nil || s.d.VolumeTenant == nil {
		return nil
	}
	return s.d.VolumeTenant(volName, owner)
}

func (s *Service) archiveKey() []byte {
	if s == nil || s.d.ArchiveKey == nil {
		return nil
	}
	return s.d.ArchiveKey()
}

func (s *Service) audit(ctx context.Context, action, objectType, object, result, detail string) {
	if s == nil || s.d.Audit == nil {
		return
	}
	s.d.Audit(ctx, action, objectType, object, result, detail)
}

// auditResultSuccess / auditResultError 与装配根同一组字面量。
const (
	auditResultSuccess = "success"
)

// sendArchiveError 写「success:false + message」的 JSON 回包（与迁移前同形）。
func sendArchiveError(w http.ResponseWriter, status int, message string) {
	httpjson.Send(w, status, files.UploadResponse{Success: false, Message: message})
}

// HandleArchive 处理 POST /api/archive。
// 接收 JSON {"files": ["file1.txt", "dir/file2.txt"]}，返回 application/tar+gzip 流式归档。
// 使用 io.Pipe 实现流式打包，不占用额外磁盘空间。
func (s *Service) HandleArchive(w http.ResponseWriter, r *http.Request) {
	req, ok := DecodeArchiveBody(w, r)
	if !ok {
		return
	}

	logger := s.logger().With("archive", "create")

	// 压缩算法选型：空 = gzip（默认零回归）；非法算法在响应头前拦截（400，不静默回退）。
	compAlgo, ok := parseArchiveCompression(req.Compression, w)
	if !ok {
		return
	}

	validated, ok := validateArchiveFiles(req.Files, w)
	if !ok {
		return
	}

	w.Header().Set(httpx.HeaderContentType, compAlgo.ContentType())

	// 根据请求文件列表推导归档名：单文件保留原文件名，多文件用公共前缀目录名
	setArchiveContentDisposition(w, validated, req, compAlgo)

	// 双层加密选型 fail-closed：未注册算法在响应头前拦截（pipe 内报错时
	// HTTP 已 200 但 body 中断——请求前校验保证 4xx）。
	if archiveCipherInvalid(req, w) {
		return
	}
	s.audit(r.Context(), "archive", "file", strings.Join(req.Files, ","), auditResultSuccess,
		"归档流式打包已开始（tar+gzip）")
	w.WriteHeader(http.StatusOK)

	// 流式打包：io.Pipe 中 tar + gzip
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	var closeOnce sync.Once
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	go func() {
		var pipeErr error
		defer closeOnce.Do(func() {
			if pipeErr != nil {
				_ = pw.CloseWithError(pipeErr)
			} else {
				_ = pw.Close()
			}
		})
		pipeErr = s.archiveStream(pw, r, req, owner, validated, compAlgo, logger)
	}()

	_, copyErr := io.Copy(w, pr)
	if copyErr != nil {
		logger.Warn("archive response copy interrupted", "error", copyErr)
	}
}

// DecodeArchiveBody 解析归档请求体（严格 JSON + EOF 校验 + files 非空）。
//   - 未知字段不得静默忽略（DisallowUnknownFields）；
//   - 尾部多余内容拒绝（第二次 Decode 必须 io.EOF）；
//   - 读至 EOF 触发 bodyValidator 哈希校验（I-3）。
func DecodeArchiveBody(w http.ResponseWriter, r *http.Request) (Request, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	var req Request
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // 未知字段不得静默忽略
	if err := dec.Decode(&req); err != nil {
		sendArchiveError(w, http.StatusBadRequest, "无法解析请求体")
		return req, false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		sendArchiveError(w, http.StatusBadRequest, "请求体含多余内容")
		return req, false
	}
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		sendArchiveError(w, http.StatusBadRequest, msgBadRequest)
		return req, false
	}
	if len(req.Files) == 0 {
		sendArchiveError(w, http.StatusBadRequest, "files 不能为空")
		return req, false
	}
	return req, true
}

// parseArchiveCompression 解析压缩算法选型：空 = gzip 默认零回归；
// 非法算法在响应头前拦截（400，不静默回退——显式语义）。返回 (算法, true)；false
// 表示已回包、调用方应 return。
func parseArchiveCompression(name string, w http.ResponseWriter) (compressx.Algorithm, bool) {
	if name == "" {
		return compressx.Gzip, true
	}
	compAlgo, perr := compressx.Parse(name)
	if perr != nil {
		sendArchiveError(w, http.StatusBadRequest, perr.Error())
		return compressx.Gzip, false
	}
	return compAlgo, true
}

// setArchiveContentDisposition 根据请求文件列表推导归档名并设置 Content-Disposition
// 头：单文件保留原文件名（加密时追加 .aes 后缀），多文件用公共前缀目录名。
func setArchiveContentDisposition(w http.ResponseWriter, validated []string, req Request, compAlgo compressx.Algorithm) {
	if len(validated) == 1 {
		baseName := filepath.Base(validated[0])
		if baseName == "" || baseName == "." {
			baseName = "file"
		}
		suffix := ".tar." + compAlgo.Ext()
		if req.Encrypt {
			suffix += ".aes"
		}
		w.Header().Set(httpx.HeaderContentDisposition, httpx.ContentDisposition(baseName+suffix))
	} else {
		name := commonArchiveName(validated)
		w.Header().Set(httpx.HeaderContentDisposition, httpx.ContentDisposition(name+".tar."+compAlgo.Ext()))
	}
}

// archiveCipherInvalid 校验双层加密选型 fail-closed：未注册算法在响应头前拦截（pipe
// 内报错时 HTTP 已 200 但 body 中断——请求前校验保证 4xx）。返回 true 表示已回包、
// 调用方应 return。
func archiveCipherInvalid(req Request, w http.ResponseWriter) bool {
	if !req.Encrypt {
		return false
	}
	cipherName := req.Cipher
	if cipherName == "" {
		cipherName = "aes-256-gcm"
	}
	if _, ok := files.LookupCipher(cipherName); !ok {
		sendArchiveError(w, http.StatusBadRequest, fmt.Sprintf("未知加密算法 %q", cipherName))
		return true
	}
	return false
}

// archiveCipherWriter 按请求创建加密 writer（未启用加密返回 (nil, nil)）；密钥缺失
// 或算法未注册返回 error（fail-closed，pipe 内报错时 HTTP 已 200 但 body 中断）。
func (s *Service) archiveCipherWriter(req Request, pw *io.PipeWriter) (io.WriteCloser, error) {
	if !req.Encrypt {
		return nil, nil
	}
	key := s.archiveKey()
	if len(key) != 32 {
		return nil, fmt.Errorf("archive: 加密密钥不可用（需配置 archive.key_file）")
	}
	cipherName := req.Cipher
	if cipherName == "" {
		cipherName = "aes-256-gcm"
	}
	cw, cwerr := files.NewCipherWriter(cipherName, key, pw)
	if cwerr != nil {
		return nil, cwerr
	}
	return cw, nil
}

// archiveStream 执行归档打包 goroutine 主体：把 validated 文件逐条写入 tar.gz
// （可选加密），返回聚合的 pipeErr 供 closeOnce 统一关管（任一失败已打 Error 日志）。
func (s *Service) archiveStream(pw *io.PipeWriter, r *http.Request, req Request, owner string, validated []string, compAlgo compressx.Algorithm, logger *slog.Logger) error {
	var pipeErr error
	var dest io.Writer = pw
	cw, cerr := s.archiveCipherWriter(req, pw)
	if cerr != nil {
		return cerr
	}
	if cw != nil {
		dest = cw
	}
	gw, gwerr := compressx.NewWriter(compAlgo, dest, 0)
	if gwerr != nil {
		return gwerr
	}
	tw := tar.NewWriter(gw)

	fileErr, aborted := s.WriteFilesToTar(tw, r, owner, validated, logger)
	if aborted != nil {
		return aborted
	}
	pipeErr = fileErr

	// 按序关闭
	if err := tw.Close(); err != nil {
		logger.Error("tar writer 关闭失败", "error", err)
		pipeErr = err
	}
	if err := gw.Close(); err != nil {
		logger.Error("压缩 writer 关闭失败", "error", err)
		pipeErr = err
	}
	if cw != nil {
		if cerr := cw.Close(); cerr != nil {
			logger.Error("cipher writer 关闭失败", "error", cerr)
			pipeErr = cerr
		}
	}
	return pipeErr
}

// WriteFilesToTar 把 validated 文件逐条写入 tar writer：AddFileToTar 失败记录聚合
// 错误并继续打包其余文件；客户端断开时返回 (已聚合错误, ctx.Err()) 供调用方早退。
func (s *Service) WriteFilesToTar(tw *tar.Writer, r *http.Request, owner string, validated []string, logger *slog.Logger) (error, error) {
	var fileErr error
	for _, relPath := range validated {
		// 检查客户端是否断开连接，避免 goroutine 泄漏
		select {
		case <-r.Context().Done():
			return fileErr, r.Context().Err()
		default:
		}

		// 跨卷定位（T6b）：归档源文件按 owner 卷视图定位（AddFileToTar 经 os.Root 相对
		// 打开——中间目录符号链接不逃逸，TOCTOU 交叉校验保留）。非默认卷文件可打包；
		// 默认卷被 ACL 排除时默认卷遗留不可见 → 跳过（不读取无权卷内容，fail-closed）。
		root, userRel, externalOnly := s.archiveFileRootFor(owner, relPath)
		if root == nil {
			// 不得静默缺项：按失败聚合上抛；外部卷单独给出明确原因。
			if externalOnly {
				logger.Error("归档失败：文件位于外部卷（服务端归档暂不支持）", "path", relPath)
				fileErr = errors.Join(fileErr, fmt.Errorf(
					"文件 %q 位于外部卷（加密卷/网盘卷/S3），服务端归档暂不支持；请直接下载该文件", relPath))
				continue
			}
			logger.Error("归档添加文件失败：文件不在可归档视图", "path", relPath)
			fileErr = errors.Join(fileErr, fmt.Errorf("文件 %q 不在可归档视图（无权访问或已被删除）", relPath))
			continue
		}
		if err := AddFileToTar(tw, root, userRel, relPath, logger); err != nil {
			logger.Error("归档添加文件失败", "path", relPath, "error", err)
			fileErr = err
		}
	}
	return fileErr, nil
}

// commonArchiveName 从文件路径列表中推导公共归档名。
func commonArchiveName(paths []string) string {
	if len(paths) == 0 {
		return "archive"
	}
	if len(paths) == 1 {
		base := filepath.Base(paths[0])
		if base == "" || base == "." {
			return "archive"
		}
		return strings.TrimSuffix(base, filepath.Ext(base))
	}
	// 尝试取公共前缀目录
	dir := filepath.Dir(paths[0])
	for _, p := range paths[1:] {
		for !strings.HasPrefix(p, dir+"/") {
			parent := filepath.Dir(dir)
			if parent == "." || parent == "/" || parent == dir {
				return "archive"
			}
			dir = parent
		}
	}
	if dir == "." || dir == "/" {
		return "archive"
	}
	return filepath.Base(dir)
}

// validateArchiveFiles 验证归档请求中的文件路径，返回有效路径列表。
// 如果校验失败，已发送错误响应。
func validateArchiveFiles(files []string, w http.ResponseWriter) ([]string, bool) {
	validated := make([]string, 0, len(files))
	for _, f := range files {
		relPath, err := pathguard.ValidateFilePath(f)
		if err != nil {
			sendArchiveError(w, http.StatusBadRequest, "无效的文件路径: "+f)
			return nil, false
		}
		// 读取侧守卫（审查 #4 收敛）：归档源不得引用服务端内部目录（.__ 前缀为服务端
		// 保留；只可经 kind 白名单由服务端按 owner 拼接）。UserRel 虽会拒绝 .__ 段，
		// 但归档源在流式输出后才解析，需在响应开始前拦截并给明确 400。
		if pathguard.HasServiceInternalPrefix(relPath) {
			sendArchiveError(w, http.StatusBadRequest, "不能访问服务端内部目录（.__ 前缀为服务端保留）: "+f)
			return nil, false
		}
		validated = append(validated, relPath)
	}
	return validated, true
}

// archiveFileRootFor 返回归档源文件 relPath 在 owner 卷视图内的 root 与 user 桶 rel。
// 未命中（视图全无）或默认卷被 ACL 排除（遗留不可见）返回 (nil, "")——调用方跳过，
// 绝不读取无权卷内容（fail-closed）。卷集合未装配（旧装配）回落默认租户（唯一根）。
// 返回值第三项 external=true 表示「文件只存在于外部卷（加密/网盘/S3）」——服务端归档
// 基于 `os.Root`（符号链接安全 + TOCTOU 交叉校验），暂不支持外部卷；调用方必须**显式报错**
// 而不是静默缺项（缺陷修复，2026-10-21）。
func (s *Service) archiveFileRootFor(owner, relPath string) (*storage.Root, string, bool) {
	tnt := s.tenantFor(owner)
	if tnt == nil || tnt.Root() == nil {
		return nil, "", false
	}
	userRel, ok := tnt.UserRel(relPath)
	if !ok {
		return nil, "", false
	}
	if s.allVolumes() != nil {
		if loc, found := s.locateOwnerFile(owner, userRel); found && loc.Tenant != nil && loc.Tenant.Root() != nil {
			return loc.Tenant.Root(), userRel, false
		}
		// 本地视图未命中：若文件在**外部卷**上，明确告知不支持（而非让它走到本地根后
		// 报「stat 失败」这种误导性错误）。
		if s.isExternalOnly(owner, userRel) {
			return nil, "", true
		}
		if !s.defaultVolumeAllows(owner) {
			return nil, "", false
		}
	}
	return tnt.Root(), userRel, false
}

// HandleArchiveDir 处理 GET /api/archive-dir?dirname=xxx。
// 将指定目录及其内容打包下载。
func (s *Service) HandleArchiveDir(w http.ResponseWriter, r *http.Request) {
	dirname := r.URL.Query().Get("dirname")
	if dirname == "" {
		sendArchiveError(w, http.StatusBadRequest, "dirname 不能为空")
		return
	}
	relPath, err := pathguard.ValidateFilePath(dirname)
	if err != nil {
		sendArchiveError(w, http.StatusBadRequest, "无效的目录名")
		return
	}

	// 源目录按请求者租户 user 桶解析（<root>/<tenant>/user/<path>）。
	srcs, ok := s.archiveDirResolveSources(w, r, relPath)
	if !ok {
		return
	}

	archiveName := filepath.Base(relPath) + tarGZExt
	w.Header().Set(httpx.HeaderContentType, "application/gzip")
	w.Header().Set(httpx.HeaderContentDisposition, httpx.ContentDisposition(archiveName))
	w.WriteHeader(http.StatusOK)

	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	var closeOnce sync.Once
	go func() {
		var pipeErr error
		defer closeOnce.Do(func() {
			if pipeErr != nil {
				_ = pw.CloseWithError(pipeErr)
			} else {
				_ = pw.Close()
			}
		})
		pipeErr = s.archiveDirPack(pw, r, srcs, relPath)
	}()
	_, copyErr := io.Copy(w, pr)
	if copyErr != nil {
		s.logger().Warn("archive dir response copy interrupted", "error", copyErr)
	}
}

// dirSrc 是目录归档的源租户（卷）与 user 桶相对路径对（多卷并存目录的逐卷打包源）。
type dirSrc struct {
	tnt     *storage.Tenant
	userRel string
}

// UserRel 返回源的 user 桶相对路径（供调用方核对解析结果）。
func (d dirSrc) UserRel() string { return d.userRel }

// archiveDirResolveSources 解析请求目录的源租户集合：请求者租户 user 桶解析 + 单卷
// （唯一根 stat 校验）/多卷（逐卷收集存在目录的卷）分支；任一校验失败已回包返回 false。
func (s *Service) archiveDirResolveSources(w http.ResponseWriter, r *http.Request, relPath string) ([]dirSrc, bool) {
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	tnt0 := s.tenantFor(owner)
	if tnt0 == nil || tnt0.Root() == nil {
		sendArchiveError(w, http.StatusBadRequest, "无效的目录路径")
		return nil, false
	}
	userRel, ok := tnt0.UserRel(relPath)
	if !ok {
		sendArchiveError(w, http.StatusBadRequest, "无效的目录路径")
		return nil, false
	}

	if s.allVolumes() == nil {
		// 旧装配路径：唯一根 stat 校验目录存在 + 是目录（与单卷既有错误语义一致）。
		return ArchiveDirSingleVolumeSource(w, tnt0, userRel)
	}
	// 多卷（T6b）：目录可跨卷并存（换卷目录不一定每卷都有），收集 owner 视图内存在该目录的
	// 卷租户逐卷打包；默认卷被 ACL 排除时不参与（fail-closed，不打包无权卷遗留）。
	return s.archiveDirMultiVolumeSources(w, owner, userRel)
}

// ArchiveDirSingleVolumeSource 旧装配（无卷集合）唯一根：stat 校验目录存在且是目录。
// 校验失败已回包，返回 (srcs, true) 或 (nil, false)。
func ArchiveDirSingleVolumeSource(w http.ResponseWriter, tnt0 *storage.Tenant, userRel string) ([]dirSrc, bool) {
	info, statErr := tnt0.Root().Stat(userRel)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			sendArchiveError(w, http.StatusNotFound, "目录不存在")
		} else {
			sendArchiveError(w, http.StatusInternalServerError, "访问目录失败")
		}
		return nil, false
	}
	if !info.IsDir() {
		sendArchiveError(w, http.StatusBadRequest, "指定路径不是目录")
		return nil, false
	}
	return []dirSrc{{tnt: tnt0, userRel: userRel}}, true
}

// archiveDirMultiVolumeSources 多卷（T6b + F6）：逐卷收集 owner 视图内存在该目录的卷
// 租户。F6（review 边界成文）：跨卷「同名文件/目录并存」时，策略为**打包存在的目录、
// 忽略同名文件条目**并返回 200——目录可跨卷并存、不受 AD-4 文件唯一性约束。仅当视图内
// **完全没有该 rel 的目录**且存在同名文件时才回落 400（notDir 且无目录）。
// 校验失败已回包返回 false。
func (s *Service) archiveDirMultiVolumeSources(w http.ResponseWriter, owner, userRel string) ([]dirSrc, bool) {
	var srcs []dirSrc
	notDir := false
	for _, v := range volume.AllowedVolumes(s.allVolumes(), owner) {
		src, ok := s.archiveDirVolumeSource(v, owner, userRel, &notDir)
		if ok {
			srcs = append(srcs, src)
		}
	}
	if notDir && len(srcs) == 0 {
		sendArchiveError(w, http.StatusBadRequest, "指定路径不是目录")
		return nil, false
	}
	if len(srcs) == 0 {
		sendArchiveError(w, http.StatusNotFound, "目录不存在")
		return nil, false
	}
	return srcs, true
}

// archiveDirVolumeSource 收集单卷的目录源：卷内存在目录返回 (source, true)；卷内无
// 该目录 / 出错返回 (false)；同名文件条目置 notDir 标记（供 F6 回落 400 判定）。
func (s *Service) archiveDirVolumeSource(v volume.Volume, owner, userRel string, notDir *bool) (dirSrc, bool) {
	exists, vErr := s.localVolumeFileExists(v.Name, owner, userRel)
	if vErr != nil || !exists {
		return dirSrc{}, false
	}
	tnt := s.volumeTenant(v.Name, owner)
	if tnt == nil || tnt.Root() == nil {
		return dirSrc{}, false
	}
	info, statErr := tnt.Root().Stat(userRel)
	if statErr != nil {
		return dirSrc{}, false
	}
	if !info.IsDir() {
		*notDir = true
		return dirSrc{}, false
	}
	return dirSrc{tnt: tnt, userRel: userRel}, true
}

// archiveDirPack 执行目录归档打包 goroutine 主体：把 srcs 各卷目录写入 tar.gz，返回
// 聚合的 pipeErr 供 closeOnce 统一关管。
func (s *Service) archiveDirPack(pw *io.PipeWriter, r *http.Request, srcs []dirSrc, relPath string) error {
	var pipeErr error
	gw := gzip.NewWriter(pw)
	tw := tar.NewWriter(gw)
	for _, src := range srcs {
		// 检查客户端是否断开连接
		select {
		case <-r.Context().Done():
			return r.Context().Err()
		default:
		}

		if err := AddFileToTar(tw, src.tnt.Root(), src.userRel, filepath.ToSlash(relPath), s.logger()); err != nil {
			pipeErr = err
		}
	}
	if err := tw.Close(); err != nil {
		pipeErr = err
	}
	if err := gw.Close(); err != nil {
		pipeErr = err
	}
	return pipeErr
}
