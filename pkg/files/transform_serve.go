// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// ServeTransform 按 `?transform=` 以**派生内容**响应某个已解析的下载目标（分享面复用同一实现）。
//
// 返回 false 表示未处理（未指定 transform / 打开失败）——调用方应回退原始流式响应。
// 为什么需要它：分享链接此前直接 `io.Copy` 原文件 ⇒ 文档声称的 `?transform=thumb&watermark=`
// 在分享面**从未生效**（同一能力在 /download 上却是真的）。派生逻辑只此一份，分享面复用。
func (s *Service) ServeTransform(w http.ResponseWriter, r *http.Request, dp DownloadPath, beforeWrite ...func() bool) bool {
	name := r.URL.Query().Get("transform")
	if name == "" {
		return false
	}
	of, err := s.OpenPath(r.Context(), dp)
	if err != nil {
		return false
	}
	defer func() { _ = of.File.Close() }()
	// 调用方可在源已成功打开后、实际写出前执行访问控制/额度消费回调（返回 false 表示
	// 已写回拒绝响应）——保证「打开失败（404/500）不产生副作用/不烧额度」。
	if len(beforeWrite) > 0 && beforeWrite[0] != nil && !beforeWrite[0]() {
		return true
	}
	s.serveTransform(w, r, dp, of, name)
	return true
}

// serveTransform 处理 ?transform=<name>&width=N 下载：读原文件 → 按扩展名查注册表
// 变换 → 写派生内容（原文件不动）。无匹配变换 / 变换失败 → 回退原文件（零回归）。
func (s *Service) serveTransform(w http.ResponseWriter, r *http.Request, dp DownloadPath, of OpenedFile, name string) {
	// 派生响应的下载计量起点（与 /download 主链 finishDownload 同口径：RecordDownload +
	// RecordDownloadForOwner + RecordVolumeIO）。此前生成/缓存命中路径**全程无计量**，
	// 而回退分支经 serveVerifiedFallback 已计 ⇒ 用量报告与卷 IO 指标系统性少计。
	start := time.Now()
	// 查注册表（按原文件扩展名）。
	ext := filepath.Ext(of.Info.Name())
	width := defaultThumbWidth
	if wq := r.URL.Query().Get("width"); wq != "" {
		if n, err := strconv.Atoi(wq); err == nil && n > 0 {
			width = clampTransformWidth(n) // 用户可控 ⇒ 必须有上界（否则 ?width=100000 造巨大缓冲）
		}
	}
	seeker, ok := of.File.(io.ReadSeeker)
	if !ok {
		http.Error(w, "transform: 原文件不支持随机读", http.StatusInternalServerError)
		return
	}
	if _, err := seeker.Seek(0, io.SeekStart); err != nil {
		s.rt.logger().Warn("transform: seek 原文件失败", "file", dp.Filename, "error", err)
		http.Error(w, "transform failed", http.StatusInternalServerError)
		return
	}
	watermark := r.URL.Query().Get("watermark")
	// 派生缓存（meta/transform/）：键含 rel+checksum+mtime+size+参数（含 watermark，
	// 审查 P1——带水印与无水印变体隔离缓存，防水印绕过/污染）——原文件变化即失效。
	key := transformCacheKey(dp.Rel, of.Checksum, of.Info.Size(), of.Info.ModTime().UnixNano(), name, width, watermark)
	if s.serveTransformFromCache(w, r, dp, key, name, start) {
		return
	}
	out, _, ct, err := applyTransform(r.Context(), ext, of.File, of.Info.Size(), name, width, watermark)
	if errors.Is(err, errImageTooLarge) {
		// **像素超限 = 明确的客户端结论**（2026-12-04 审计）：此前会落到下面的「回退原文件」，
		// 用户请求 `transform=thumb` 却收到整张原图（无声降级）。这里直接 413 + 中文原因，
		// 让调用方知道「这张图太大，不能生成缩略图」，而不是以为变换生效了。
		s.rt.logger().Info("transform 拒绝：图片像素超限", "file", dp.Filename, "error", err)
		http.Error(w, fmt.Sprintf("图片像素过大，无法生成缩略图（上限 %d 万像素，宽 ≤ %d）", maxTransformPixels/10000, maxTransformWidth), http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		// 无匹配/失败：回退原文件——**走主链同口径收尾**（首错中断 + 失败指标 + Warn），
		// 不得裸 ServeContent（会静默截断损坏内容为 200，评审 P1）。
		s.rt.logger().Debug("transform 回退原文件", "file", dp.Filename, "ext", ext, "error", err)
		s.serveVerifiedFallback(w, r, dp, seeker, of.Info.Name(), of.Info.ModTime())
		return
	}
	data, err := io.ReadAll(out)
	if err != nil {
		s.rt.logger().Warn("transform 读取失败", "file", dp.Filename, "error", err)
		http.Error(w, "transform failed", http.StatusInternalServerError)
		return
	}
	s.storeTransformData(dp, key, data)
	s.writeTransformBody(w, name, ct, data, dp.Filename)
	// 成功下发派生内容 ⇒ 按**实际下发字节**（派生大小，非原文件大小）计入下载计量。
	s.recordDownloadSuccess(r, dp, start, int64(len(data)))
}

// serveTransformFromCache 从派生缓存命中时直接回包，返回 true；未命中/缓存损坏时
// 删除损坏缓存并返回 false（回退生成）。
func (s *Service) serveTransformFromCache(w http.ResponseWriter, r *http.Request, dp DownloadPath, key, name string, start time.Time) bool {
	cf, ok := loadTransformCache(dp.Tenant, key)
	if !ok {
		return false
	}
	defer cf.Close()
	// 缓存文件头 8 字节存派生长度 + 类型（写入时防串扰：读不到则回退生成）。
	var hdr [8]byte
	if n, err := io.ReadFull(cf, hdr[:]); err == nil && n == 8 {
		size := int64(hdr[0])<<56 | int64(hdr[1])<<48 | int64(hdr[2])<<40 | int64(hdr[3])<<32 |
			int64(hdr[4])<<24 | int64(hdr[5])<<16 | int64(hdr[6])<<8 | int64(hdr[7])
		// 响应头必须按变换名恢复：缓存只存派生字节（不存类型），硬编码 image/jpeg 会把
		// ?transform=gzip 缓存命中标成 JPEG 且丢 Content-Encoding（客户端不 gunzip）。
		ct, encoding := transformResponseHeaders(name)
		if size >= 0 {
			w.Header().Set(headerContentType, ct)
			if encoding != "" {
				w.Header().Set("Content-Encoding", encoding)
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", size))
			written, cerr := io.Copy(w, cf)
			if cerr != nil {
				s.rt.logger().Warn("transform 缓存写出失败", "file", dp.Filename, "error", cerr)
			}
			// 缓存命中同样是一次成功下发 ⇒ 与生成路径同口径计量（按实际写出字节）。
			s.recordDownloadSuccess(r, dp, start, written)
			return true
		}
	}
	// 缓存损坏：删掉回退生成。
	_ = os.Remove(transformCachePath(dp.Tenant, key))
	return false
}

// transformResponseHeaders 返回派生响应的固定 Content-Type / Content-Encoding
// （生成路径与缓存命中路径必须同口径；当前仅 gzip 命名变换带编码，thumb/watermark 为 JPEG）。
func transformResponseHeaders(name string) (contentType, contentEncoding string) {
	if name == "gzip" {
		return "application/gzip", "gzip"
	}
	return mimeJPEG, ""
}

// storeTransformData 原子写派生缓存（头 8 字节 = 派生大小；失败静默——缓存是加速层）。
func (s *Service) storeTransformData(dp DownloadPath, key string, data []byte) {
	if dp.Tenant == nil {
		return
	}
	hdr := make([]byte, 8, 8+len(data))
	n := int64(len(data))
	for i := 7; i >= 0; i-- {
		hdr[i] = byte(n & 0xff)
		n >>= 8
	}
	hdr = append(hdr, data...)
	storeTransformCache(dp.Tenant, key, hdr)
	// 顺带清理孤儿 tmp（异常退出残留；低成本——幂等 no-op）。
	CleanupTransformCache(dp.Tenant, TransformCacheGCOptions{})
}

// writeTransformBody 写变换产物响应头并输出数据（gzip 变换补 Content-Encoding）。
func (s *Service) writeTransformBody(w http.ResponseWriter, name, ct string, data []byte, filename string) {
	if name == "gzip" {
		w.Header().Set("Content-Encoding", "gzip")
	}
	w.Header().Set(headerContentType, ct)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
	if _, err := w.Write(data); err != nil {
		s.rt.logger().Warn("transform 写出失败", "file", filename, "error", err)
	}
}

// applyTransform 按扩展名查注册表并应用。注册表存默认宽度闭包；width 参数不同时
// 直接调 thumbnailTransform（包内可访问，动态宽度）。未知 name/无注册 → 回退原文件。
func applyTransform(ctx context.Context, ext string, src io.Reader, size int64, name string, width int, watermark string) (io.Reader, int64, string, error) {
	// gzip 命名变换（roadmap P2 服务端压缩插件）：任意扩展名压缩，返回流式 gzip。
	if name == "gzip" {
		return gzipTransform(ctx, src, size)
	}
	// 分享图片水印（roadmap P2 分享权限细化残余）：?transform=thumb&watermark=<seed>。
	if name == "thumb" && watermark != "" {
		if _, ok := lookupTransform(ext); ok {
			return watermarkTransform(ctx, src, size, width, watermark)
		}
	}
	if name != "thumb" {
		return nil, 0, "", fmt.Errorf("transform: 未知变换 %q", name)
	}
	if _, ok := lookupTransform(ext); !ok {
		return nil, 0, "", fmt.Errorf("transform: 扩展名 %q 无注册变换", ext)
	}
	if width <= 0 || width == defaultThumbWidth {
		fn, _ := lookupTransform(ext)
		return fn(ctx, src, size)
	}
	return thumbnailTransform(ctx, src, size, width)
}

// gzipTransform 是 gzip 压缩变换（?transform=gzip）：流式 gzip 压缩输入。
// 返回 (gzip reader, 派生大小, content-type, nil)；内容类型保持 application/gzip。
func gzipTransform(ctx context.Context, src io.Reader, size int64) (io.Reader, int64, string, error) {
	// 流式压缩（不读全量入内存）：io.Pipe + goroutine。
	pr, pw := io.Pipe()
	go func() {
		zw := gzip.NewWriter(pw)
		_, err := io.Copy(zw, src)
		cerr := zw.Close()
		pw.CloseWithError(firstErr(err, cerr))
	}()
	return pr, -1, "application/gzip", nil
}

// firstErr 返回第一个非 nil 错误。
func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
