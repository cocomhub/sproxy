// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// storage_stage.go 承载**暂存与块 MD5**：暂存拷贝、分块列表填充与 block/slice md5 计算。
package baidupcs

import (
	"context"
	"crypto/md5" //nolint:gosec // 百度网盘 API 需要 md5（秒传/ETag），非安全用途
	"encoding/hex"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strconv"

	bdlib "github.com/qjfoidnh/BaiduPCS-Go/baidupcs"
)

// copyCtx 在拷贝过程中检查 ctx（取消/超时即返回，避免已取消仍整文件复制）。
func copyCtx(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 64<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return total, werr
			}
			total += int64(n)
		}
		if rerr != nil {
			if rerr == io.EOF {
				return total, nil
			}
			return total, rerr
		}
	}
}

func (s *Storage) stageUpload(ctx context.Context, r io.Reader, key string) (*stagedUpload, error) {
	// 临时文件放独立随机子目录、用**目标 basename 精确命名**（e2e 实测修复）：CLI
	// 二进制 upload 的保存名 = 本地文件 basename（`<dir>/<basename>` 目录语义）——若 tmp
	// basename 带随机后缀（原 CreateTemp `basename-*`），CLI 保存到 `<dir>/cli.bin-<rand>`
	// ≠ 目标 `cli.bin` → Stat 恒 NotFound → 3 轮复核失败 ErrTransient。独立子目录隔离
	// 并发同 basename 上传，精确 basename 保证 CLI/库两路径保存名一致。
	sub, mkErr := os.MkdirTemp(s.temp, "stage-*")
	if mkErr != nil {
		return nil, mkErr
	}
	tmpPath := filepath.Join(sub, filepath.Base(key))
	tmp, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		os.RemoveAll(sub)
		return nil, err
	}
	cleanup := func() { tmp.Close(); os.RemoveAll(sub) }
	md5h := md5.New() //nolint:gosec // 百度 API 需要 md5（秒传/ETag），非安全用途
	crc := crc32.NewIEEE()
	// 单遍拷贝：tmp 落盘 + 整文件 md5 + crc32 同步累计；**过程中检查 ctx**（取消即
	// 返回，避免已取消仍整文件复制第二份副本，P3 对抗评审）。
	tee := io.MultiWriter(tmp, md5h, crc)
	size, copyErr := copyCtx(ctx, tee, r)
	if copyErr != nil {
		cleanup()
		return nil, copyErr
	}
	if closeErr := tmp.Close(); closeErr != nil {
		os.RemoveAll(sub)
		return nil, closeErr
	}
	// sliceMD5：从 tmp 读回前 256KB（百度 rapidupload 秒传的前 256KB 切片参数）。
	sliceMD5, slErr := sliceMD5Of(tmpPath)
	if slErr != nil {
		os.RemoveAll(sub)
		return nil, slErr
	}
	// C-C1：分块 md5 列表（按 uploadBlockSize 从 tmp 读回逐块计算——秒传 block_list 参数）。
	blockMD5s, blErr := blockMD5ListOf(tmpPath, size)
	if blErr != nil {
		os.RemoveAll(sub)
		return nil, blErr
	}
	return &stagedUpload{
		tmpPath:   tmpPath,
		md5:       hex.EncodeToString(md5h.Sum(nil)),
		sliceMD5:  sliceMD5,
		crc32:     strconv.FormatUint(uint64(crc.Sum32()), 10),
		size:      size,
		blockMD5s: blockMD5s,
	}, nil
}

// fillStagedLists 计算 sliceMD5（前 256KB）与分块 md5 列表（按 uploadBlockSize 读回 tmp）。
func (s *Storage) fillStagedLists(st *stagedUpload) error {
	sliceMD5, slErr := sliceMD5Of(st.tmpPath)
	if slErr != nil {
		return slErr
	}
	blockMD5s, blErr := blockMD5ListOf(st.tmpPath, st.size)
	if blErr != nil {
		return blErr
	}
	st.sliceMD5 = sliceMD5
	st.blockMD5s = blockMD5s
	return nil
}

// blockMD5ListOf 按 uploadBlockSize（4MiB，与上传分块一致）读回文件逐块计算 md5 列表。
// 空文件 → `[emptyContentMD5]`：百度 0 字节对象在远端 meta/block_list 中同样以空内容 MD5
// 作为唯一（空）块（见 empty_file.go；真机 meta 返回 block_list 长度 1），对账/创建都须一致。
func blockMD5ListOf(path string, size int64) ([]string, error) {
	if size <= 0 {
		fi, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		size = fi.Size()
	}
	if size == 0 {
		return []string{emptyContentMD5}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, 64<<10) // 64KiB 读缓冲
	var out []string
	remaining := size
	for remaining > 0 {
		block := min(remaining, int64(uploadBlockSize))
		sum, read, rerr := hashBlockMD5(f, buf, block)
		if rerr != nil {
			return nil, rerr
		}
		if read == 0 {
			return nil, io.ErrUnexpectedEOF // 块读不到数据（文件被并发改小）
		}
		out = append(out, sum)
		remaining -= read
	}
	return out, nil
}

// hashBlockMD5 读最多 block 字节计算 md5（返回哈希、实际读字节数、错误——gocognit 拆分）。
func hashBlockMD5(f *os.File, buf []byte, block int64) (string, int64, error) {
	h := md5.New() //nolint:gosec // 百度 API 需要 md5（秒传），非安全用途
	read := int64(0)
	for read < block {
		want := min(int64(len(buf)), block-read)
		n, rerr := f.Read(buf[:want])
		if n > 0 {
			_, _ = h.Write(buf[:n])
			read += int64(n)
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			return "", read, rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), read, nil
}

// sliceMD5Of 计算本地文件前 bdlib.SliceMD5Size 字节的 md5（不足则整文件）。空文件 →
// 空串的 md5（d41d8c…，即空内容哈希，非空串）。A-MINOR-8：注释修正（此前称空串）。
func sliceMD5Of(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := md5.New() //nolint:gosec // 百度 API 需要 md5（秒传），非安全用途
	_, cerr := io.Copy(h, io.LimitReader(f, bdlib.SliceMD5Size))
	if cerr != nil {
		return "", cerr
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
