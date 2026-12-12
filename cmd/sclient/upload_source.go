// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// upload_source.go：`upload --encrypt` 的**唯一实现**（plain 与 chunked 两条路径共用）。
//
// 为什么收敛（2026-12-11 真机）：`--encrypt` 只在 `uploadPlain` 内联处理，`uploadChunked`
// **完全忽略** ⇒ `upload --encrypt --chunked`（或超过自动分块阈值）上传的是**明文**。
//
// 加密结果**缓存到确定性路径**（2026-12-11 二轮）：
//   - 密文不确定性（每次随机 nonce）⇒ 中断重跑会生成**不同密文** ⇒ 分块续传永远对不上
//     ⇒ 每次都从零重传（大文件成本极高）；
//   - 缓存名含源 `size + mtime`：源改动自动换名（不会误用旧密文），未改动则**复用**；
//   - 落在 `<Temp>/sproxy-client/e2ee/`（`pkg/tempclean` 已覆盖该目录，6h 超龄自动清理
//     —— 此前 `os.CreateTemp("", "sproxy-e2ee-*")` 落在临时根、**不在**任何清理前缀内 ⇒ 孤儿永不清）。

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/e2ee"
)

// clientTempRoot 与 `pkg/client` / `pkg/tempclean` 用同一固定父目录（清理器只认它）。
const clientTempRoot = "sproxy-client"

// prepareUploadSource 返回**实际要上传的本地路径**与清理函数。
//
//   - 未启用加密 ⇒ 原路径 + no-op 清理；
//   - 启用加密 ⇒ 确定性缓存路径（命中则复用）+ 清理函数（`keepCache=false` 时删除）。
func prepareUploadSource(filePath string, encrypt bool, e2eeKeyHex string, keepCache bool) (string, int64, func(), error) {
	noop := func() {}
	if !encrypt {
		return filePath, 0, noop, nil
	}
	key, kerr := e2eeKeyFromHex(e2eeKeyHex)
	if kerr != nil {
		return "", 0, noop, kerr
	}
	// 源文件 mtime：加密后上传的是临时密文文件，必须把**源** mtime 显式带给服务端
	// （否则 meta 记录加密时刻，是真机 2026-12-11 复现的缺陷）。
	srcStat, serr := os.Stat(filePath)
	if serr != nil {
		return "", 0, noop, fmt.Errorf("e2ee: 读取源文件信息: %w", serr)
	}
	cachePath, perr := encryptedCachePath(filePath)
	if perr != nil {
		return "", 0, noop, perr
	}
	if reused := reuseEncryptedCache(cachePath); !reused {
		if eerr := encryptToFile(filePath, key, cachePath); eerr != nil {
			return "", 0, noop, eerr
		}
	}
	cleanup := func() {}
	if !keepCache {
		// 不续传时不留缓存（避免大文件占双份盘）；续传场景保留，供重跑复用。
		cleanup = func() { _ = os.Remove(cachePath) }
	}
	return cachePath, srcStat.ModTime().UnixNano(), cleanup, nil
}

// encryptedCachePath 返回确定性缓存路径：`<Temp>/sproxy-client/e2ee/<hash>-<size>-<mtime>.enc`。
//
// 名字含 size+mtime ⇒ 源改动自动换名（旧密文不会被误用）；hash 取绝对路径前 16 字符，
// 避免不同目录的同名文件互相覆盖。
func encryptedCachePath(src string) (string, error) {
	st, err := os.Stat(src)
	if err != nil {
		return "", fmt.Errorf("e2ee: 读取源文件信息: %w", err)
	}
	abs, aerr := filepath.Abs(src)
	if aerr != nil {
		abs = src
	}
	sum := sha256.Sum256([]byte(abs))
	dir := filepath.Join(os.TempDir(), clientTempRoot, "e2ee")
	if merr := os.MkdirAll(dir, 0o700); merr != nil {
		return "", fmt.Errorf("e2ee: 创建缓存目录: %w", merr)
	}
	// **内容指纹**必须进缓存名：只靠 (size, mtime) 时「内容变了但 mtime 未变」（rsync -t、
	// 恢复备份、复制粘贴保留时间戳）会命中**旧密文** ⇒ 上传错误内容。读首尾各 64KiB 的成本
	// 相对加密本身可忽略。
	fp, ferr := sourceFingerprint(src, st.Size())
	if ferr != nil {
		return "", fmt.Errorf("e2ee: 计算源文件指纹: %w", ferr)
	}
	name := fmt.Sprintf("%s-%d-%d-%s.enc", hex.EncodeToString(sum[:8]), st.Size(), st.ModTime().UnixNano(), fp)
	return filepath.Join(dir, name), nil
}

// sourceFingerprint 计算源文件的**内容指纹**（首 64KiB + 末 64KiB 的 SHA-256 前 8 字节）。
//
// 为什么不是整个文件：加密本身就要读全量，但对小文件而言「读全量算指纹」等于多读一遍；
// 首尾采样足以捕捉「同 size 不同内容」（同 size 且首尾 128KiB 完全一致而中间不同的构造需刻意为之）。
func sourceFingerprint(path string, size int64) (string, error) {
	const sample = 64 << 10
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, sample)
	n, rerr := io.ReadFull(f, buf)
	if rerr != nil && rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
		return "", rerr
	}
	_, _ = h.Write(buf[:n])
	if size > sample {
		off := max(size-sample, sample)
		if _, serr := f.Seek(off, io.SeekStart); serr != nil {
			return "", serr
		}
		m, merr := io.ReadFull(f, buf)
		if merr != nil && merr != io.EOF && merr != io.ErrUnexpectedEOF {
			return "", merr
		}
		_, _ = h.Write(buf[:m])
	}
	return hex.EncodeToString(h.Sum(nil)[:8]), nil
}

// reuseEncryptedCache 判断同名前缀的旧缓存是否可复用（当前名字存在即复用；同时清理同前缀的旧版本）。
func reuseEncryptedCache(cachePath string) bool {
	dir := filepath.Dir(cachePath)
	prefix := cachePrefix(cachePath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	reused := false
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if p == cachePath {
			reused = true
			continue
		}
		// 同源（同 hash 前缀）但 size/mtime 不同 ⇒ 源已改动，删旧版本（避免缓存膨胀）。
		if e.Name()[:len(prefix)] == prefix {
			_ = os.Remove(p)
		}
	}
	return reused
}

// cachePrefix 取缓存名里的 `<hash>-` 前缀（同源判定）。
func cachePrefix(cachePath string) string {
	name := filepath.Base(cachePath)
	for i := 0; i < len(name); i++ {
		if name[i] == '-' {
			return name[:i+1]
		}
	}
	return name
}

// encryptToFile 加密 src 到 dst（tmp → rename 原子提交；中断不留半个文件）。
func encryptToFile(src string, key []byte, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("e2ee: 打开源文件: %w", err)
	}
	defer f.Close()
	tmp := dst + ".tmp"
	out, cerr := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if cerr != nil {
		return fmt.Errorf("e2ee: 创建缓存文件: %w", cerr)
	}
	ew, werr := e2ee.NewEncryptWriter(key, out)
	if werr != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return werr
	}
	if _, ierr := io.Copy(ew, f); ierr != nil {
		_ = ew.Close()
		_ = out.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("e2ee: 加密失败: %w", ierr)
	}
	if err := ew.Close(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if rerr := os.Rename(tmp, dst); rerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("e2ee: 提交缓存文件: %w", rerr)
	}
	return nil
}
