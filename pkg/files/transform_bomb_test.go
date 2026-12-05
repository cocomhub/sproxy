// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// transform_bomb_test.go 钉住图片变换的**资源上限**（2026-12-04 审计）：
//
// 缺陷：`image.Decode` 按头部声明的宽高分配像素缓冲 ⇒ 几 KB 的「解压炸弹」图片
// （声明 50000×50000 ≈ 10 GB RGBA）一次 GET 就能 OOM；`?width=` 也是用户可控且无上限。
//
// 判据：`image.DecodeConfig` 只读头部（不含像素）⇒ 超限在解码前就被拒绝；正常图片零回归。

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"testing"
)

// bombPNG 构造一个**只有头部**的 PNG：声明 width×height，但没有任何像素数据。
// image.DecodeConfig 能读出来（只解析 IHDR），image.Decode 会失败——正是「解压炸弹」的
// 结构（真实炸弹会附极少量的压缩数据让解码器开始分配）。
func bombPNG(t *testing.T, width, height uint32) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // color type: truecolor
	writeChunk(&buf, "IHDR", ihdr)
	writeChunk(&buf, "IEND", nil)
	return buf.Bytes()
}

func writeChunk(buf *bytes.Buffer, typ string, data []byte) {
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(data)))
	buf.Write(length[:])
	body := append([]byte(typ), data...)
	buf.Write(body)
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.ChecksumIEEE(body))
	buf.Write(crc[:])
}

// TestThumbnailTransform_RejectsDecompressionBomb 超大声明尺寸必须在解码前被拒。
func TestThumbnailTransform_RejectsDecompressionBomb(t *testing.T) {
	t.Parallel()
	bomb := bombPNG(t, 50_000, 50_000) // 2.5 G 像素 ≈ 10 GB RGBA
	_, _, _, err := thumbnailTransform(context.Background(), bytes.NewReader(bomb), int64(len(bomb)), 256)
	if !errors.Is(err, errImageTooLarge) {
		t.Fatalf("解压炸弹应返回 errImageTooLarge, got %v", err)
	}
}

// TestWatermarkTransform_RejectsDecompressionBomb 水印路径同一口径（两条路径都要挡）。
func TestWatermarkTransform_RejectsDecompressionBomb(t *testing.T) {
	t.Parallel()
	bomb := bombPNG(t, 40_000, 40_000)
	_, _, _, err := watermarkTransform(context.Background(), bytes.NewReader(bomb), int64(len(bomb)), 256, "seed")
	if !errors.Is(err, errImageTooLarge) {
		t.Fatalf("水印路径应返回 errImageTooLarge, got %v", err)
	}
}

// TestThumbnailTransform_NormalImageStillWorks 正常图片零回归（并验证头部回放正确）。
func TestThumbnailTransform_NormalImageStillWorks(t *testing.T) {
	t.Parallel()
	img := image.NewRGBA(image.Rect(0, 0, 640, 480))
	for x := range 640 {
		img.Set(x, 10, color.RGBA{R: 255, A: 255})
	}
	var raw bytes.Buffer
	if err := png.Encode(&raw, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	out, size, ct, err := thumbnailTransform(context.Background(), bytes.NewReader(raw.Bytes()), int64(raw.Len()), 128)
	if err != nil {
		t.Fatalf("正常图片应可生成缩略图: %v", err)
	}
	if size <= 0 || ct != mimeJPEG {
		t.Fatalf("派生结果异常 size=%d ct=%q", size, ct)
	}
	decoded, _, derr := image.Decode(out)
	if derr != nil {
		t.Fatalf("缩略图不可解码: %v", derr)
	}
	if got := decoded.Bounds().Dx(); got != 128 {
		t.Fatalf("缩略图宽度 = %d, want 128", got)
	}
}

// TestClampTransformWidth 用户可控宽度必须有上界，默认值与下界保持原语义。
func TestClampTransformWidth(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want int }{
		{0, defaultThumbWidth},
		{-5, defaultThumbWidth},
		{64, 64},
		{maxTransformWidth, maxTransformWidth},
		{maxTransformWidth + 1, maxTransformWidth},
		{1_000_000, maxTransformWidth},
	}
	for _, c := range cases {
		if got := clampTransformWidth(c.in); got != c.want {
			t.Fatalf("clampTransformWidth(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

// TestTransformServe_PixelBombIs413 超限图片走 HTTP 面 ⇒ 413 + 中文原因（不是静默回退原图）。
func TestTransformServe_PixelBombIs413(t *testing.T) {
	t.Parallel()
	bomb := bombPNG(t, 50_000, 50_000)
	env := newDirsEnv(t)
	withFileResolve(t, env, "alice")
	writeUserFile(t, env, "alice", "user/bomb.png", string(bomb))

	rec := env.serve(env.svc.Download, "alice", "GET", "/download?filename=bomb.png&transform=thumb")

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("像素超限应 413, got %d: %q", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("图片像素过大")) {
		t.Fatalf("413 文案应说明原因, got %q", rec.Body.String())
	}
}
