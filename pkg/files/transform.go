// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"strings"
	"sync"
)

// 图片变换的**资源上限**（2026-12-04 审计）。
//
// 缺陷：`image.Decode` 按**头部声明**的宽高分配像素缓冲 ⇒ 几 KB 的「解压炸弹」图片
// （声明 50000×50000）会尝试分配 ~10 GB，一次 GET 就能 OOM；`?width=` 又是用户可控且
// 无上限（`?width=100000` 同样能造出巨大的缩放缓冲）。
//
// 判据：像素数上限取 50 MP（≈ 8000×6000，覆盖单反/手机原图），宽度上限 2048（缩略图
// 语义本就不需要更大）。超限 ⇒ `errImageTooLarge`（HTTP 层映射 413，明确告知而不是
// 悄悄回退原文件）。
const (
	maxTransformPixels = 50_000_000
	maxTransformWidth  = 2048
)

// errImageTooLarge 表示图片头声明的像素数/目标宽度超出变换上限（客户端可换参数或直取原图）。
var errImageTooLarge = errors.New("transform: 图片像素超出变换上限")

// clampTransformWidth 把用户传入的宽度夹到 [1, maxTransformWidth]（<=0 ⇒ 默认宽度）。
func clampTransformWidth(width int) int {
	if width <= 0 {
		return defaultThumbWidth
	}
	if width > maxTransformWidth {
		return maxTransformWidth
	}
	return width
}

// guardImageDecode 在真正解码前用 `image.DecodeConfig` 校验头部声明的像素数：
// DecodeConfig 只解析头部、不分配像素缓冲，因此「炸弹图片」在这里就结束。
//
// 返回的 Reader **回放了 DecodeConfig 已消费的头字节**（io.TeeReader 记录 + MultiReader），
// 所以调用方可以直接继续 `image.Decode`，无需可 Seek 的源。
func guardImageDecode(src io.Reader) (io.Reader, error) {
	var head bytes.Buffer
	tee := io.TeeReader(src, &head)
	cfg, _, err := image.DecodeConfig(tee)
	if err != nil {
		return nil, err
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxTransformPixels {
		return nil, fmt.Errorf("%w: %dx%d", errImageTooLarge, cfg.Width, cfg.Height)
	}
	return io.MultiReader(bytes.NewReader(head.Bytes()), src), nil
}

// TransformFunc 是上传管线变换函数：把 src（原文件内容）变换为派生内容。
// 返回派生内容的 Reader + 大小 + Content-Type；错误时返回 error（调用方回退原文件）。
//
// 语义（roadmap 2.3 P2）：
//   - 原文件不动——transform 是派生物（下载时按需生成 + 缓存），绝不写回原路径；
//   - 纯标准库（image 等），不引第三方。
type TransformFunc func(ctx context.Context, src io.Reader, size int64) (io.Reader, int64, string, error)

// transformRegistry 是包级变换注册表（扩展名 → 处理函数），与 plugin.Registry 同构：
// 内建缩略图默认注册；装配层可追加（压缩/转码等）。
var transformRegistry = struct {
	mu sync.RWMutex
	m  map[string]TransformFunc
}{m: make(map[string]TransformFunc)}

// RegisterTransform 按扩展名注册变换函数（如 ".jpg"）。返回 true = 新注册；false = 已存在（不覆盖）。
func RegisterTransform(ext string, fn TransformFunc) bool {
	if fn == nil {
		return false
	}
	ext = normalizeTransformExt(ext)
	transformRegistry.mu.Lock()
	defer transformRegistry.mu.Unlock()
	if _, ok := transformRegistry.m[ext]; ok {
		return false
	}
	transformRegistry.m[ext] = fn
	return true
}

// lookupTransform 按扩展名查询变换函数（ok=false = 未注册）。
func lookupTransform(ext string) (TransformFunc, bool) {
	ext = normalizeTransformExt(ext)
	transformRegistry.mu.RLock()
	defer transformRegistry.mu.RUnlock()
	fn, ok := transformRegistry.m[ext]
	return fn, ok
}

// normalizeTransformExt 归一扩展名（小写 + 补前导点）。
func normalizeTransformExt(ext string) string {
	ext = strings.ToLower(strings.TrimSpace(ext))
	if ext != "" && !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	return ext
}

// init 自动注册内建变换（图片缩略图）——装配层无需显式调用；幂等安全。
func init() { RegisterBuiltinTransforms() }

// RegisterBuiltinTransforms 注册内建变换（图片缩略图：.jpg/.jpeg/.png/.gif → thumbnailTransform）。
// 幂等（重复调用不覆盖既有注册）。装配层可显式调用。
func RegisterBuiltinTransforms() {
	for _, ext := range []string{".jpg", ".jpeg", ".png", ".gif"} {
		RegisterTransform(ext, func(ctx context.Context, src io.Reader, size int64) (io.Reader, int64, string, error) {
			return thumbnailTransform(ctx, src, size, defaultThumbWidth)
		})
	}
}

// defaultThumbWidth 是缩略图默认目标宽度（px）；高度按比例缩放。
const defaultThumbWidth = 256

// thumbnailTransform 生成指定宽度的 JPEG 缩略图（高度按原比例）。
// 输入非图片 / 解码失败 → error（调用方回退原文件）。
func thumbnailTransform(ctx context.Context, src io.Reader, size int64, width int) (io.Reader, int64, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, "", err
	}
	width = clampTransformWidth(width)
	src, err := guardImageDecode(src)
	if err != nil {
		return nil, 0, "", err
	}
	img, _, err := image.Decode(src)
	if err != nil {
		return nil, 0, "", err
	}
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return nil, 0, "", errInvalidTransformImage
	}
	// 等比例缩放（抽公共 scaleImage，审查 P3 单实现防分叉）。
	dst := scaleImage(img, width)

	// 编码为 JPEG（bytes.Buffer——size 可得，响应 Content-Length 准确）。
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, nil); err != nil {
		return nil, 0, "", err
	}
	return bytes.NewReader(buf.Bytes()), int64(buf.Len()), mimeJPEG, nil
}

// watermarkTransform 叠加半透明点阵水印（分享图片防滥用，roadmap P2 分享权限细化
// 残余）。标准库 image/draw 画半透明矩形点阵（固定右下角区域 + seed 伪随机偏移），
// 无字体库依赖。返回 JPEG。
func watermarkTransform(ctx context.Context, src io.Reader, size int64, width int, seed string) (io.Reader, int64, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, "", err
	}
	// 直接对缩放图叠加水印（审查 P3 修复）：此前先 thumbnailTransform（编码 JPEG）→
	// 再 image.Decode 解码 → 水印 → 再编码——**双重有损压缩**（画质二次损失）。
	// 现改为：解码原图 → 邻近采样缩放（与 thumbnailTransform 同逻辑）→ 水印 → 单次编码。
	// 抽公共缩放为 scaleImage（thumbnailTransform 与 watermarkTransform 共用）。
	// 与 thumbnailTransform 同口径：先按头部校验像素数（解压炸弹在此拦下），再夹宽度。
	width = clampTransformWidth(width)
	src, err := guardImageDecode(src)
	if err != nil {
		return nil, 0, "", err
	}
	img, _, err := image.Decode(src)
	if err != nil {
		return nil, 0, "", err
	}
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return nil, 0, "", errInvalidTransformImage
	}
	width = clampTransformWidth(width)
	dst := scaleImage(img, width)
	drawWatermark(dst, seed)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, nil); err != nil {
		return nil, 0, "", err
	}
	return bytes.NewReader(buf.Bytes()), int64(buf.Len()), mimeJPEG, nil
}

// drawWatermark 在缩放图上叠加半透明深灰点阵水印（2x2 点，8px 间距，右下角
// 1/4 区域；seed 加伪随机相位），无字体库依赖。
func drawWatermark(dst *image.RGBA, seed string) {
	dstB := dst.Bounds()
	var h uint32
	for _, c := range seed {
		h = h*31 + uint32(c)
	}
	baseX := dstB.Dx() * 3 / 4
	baseY := dstB.Dy() * 3 / 4
	for y := baseY + int(h%8); y < dstB.Dy(); y += 8 {
		for x := baseX + int((h>>4)%8); x < dstB.Dx(); x += 8 {
			for dy := 0; dy < 2 && y+dy < dstB.Dy(); dy++ {
				for dx := 0; dx < 2 && x+dx < dstB.Dx(); dx++ {
					// 半透明：混合原色与深灰。
					r, g, bl, _ := dst.At(x+dx, y+dy).RGBA()
					dst.Set(x+dx, y+dy, color.RGBA{
						R: uint8((r>>8 + 60) / 2), G: uint8((g>>8 + 60) / 2), B: uint8((bl>>8 + 60) / 2), A: 255,
					})
				}
			}
		}
	}
}

// scaleImage 邻近采样缩放图片到指定宽度（等比）。thumbnailTransform 与
// watermarkTransform 共用（审查 P3：单实现防分叉）。
func scaleImage(img image.Image, width int) *image.RGBA {
	b := img.Bounds()
	height := int(float64(b.Dy()) * float64(width) / float64(b.Dx()))
	if height <= 0 {
		height = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	// 邻近采样（标准库 image/draw 无缩放；逐像素从原图最近点取色）。
	srcW, srcH := b.Dx(), b.Dy()
	for y := 0; y < height; y++ {
		sy := y * srcH / height
		if sy >= srcH {
			sy = srcH - 1
		}
		for x := range width {
			sx := x * srcW / width
			if sx >= srcW {
				sx = srcW - 1
			}
			dst.Set(x, y, img.At(b.Min.X+sx, b.Min.Y+sy))
		}
	}
	return dst
}

// errInvalidTransformImage 是无效图片错误（回退原文件用）。
var errInvalidTransformImage = errTransform("invalid image")

// errTransform 是变换错误包装。
type errTransform string

func (e errTransform) Error() string { return string(e) }

// ensurePNGImport 引用 image/png（内建装配用到；防 gofmt 删 import）。
var _ = png.Decode
