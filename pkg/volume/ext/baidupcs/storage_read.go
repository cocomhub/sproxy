// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// storage_read.go 承载**读路径**：Get、元数据与 Stat/Exists、直链（DirectURL）与名字列举。
package baidupcs

import (
	"context"
	"crypto/md5" //nolint:gosec // 百度网盘 API 需要 md5（秒传/ETag），非安全用途
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Get 下载网盘文件到本地临时文件并返回 Reader（Close 自动清理）。
func (s *Storage) Get(ctx context.Context, key string) (io.ReadCloser, *ObjectMeta, error) {
	meta, err := s.Stat(ctx, key)
	if err != nil {
		return nil, nil, mapPCSError(err)
	}
	// 0 字节文件没有需要下载的内容：直接返回空流（避免对空对象发下载请求，CLI 对 0B 的
	// 处理也不可靠；内容确定性 = 空文件本身）。
	if meta != nil && meta.Size == 0 {
		return io.NopCloser(strings.NewReader("")), meta, nil
	}
	remote, err := s.remotePath(key)
	if err != nil {
		return nil, nil, err
	}
	tmp, err := os.CreateTemp(s.temp, filepath.Base(key)+"-*")
	if err != nil {
		return nil, nil, err
	}
	tmpPath := tmp.Name()
	if closeErr := tmp.Close(); closeErr != nil {
		_ = os.Remove(tmpPath)
		return nil, nil, closeErr
	}
	if dlErr := s.adapter.Download(ctx, remote, tmpPath); dlErr != nil {
		_ = os.Remove(tmpPath)
		return nil, nil, mapPCSError(dlErr)
	}
	fd, err := os.Open(tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		return nil, nil, err
	}
	return &tempReadCloser{ReadCloser: fd, path: tmpPath}, meta, nil
}

// metadataProvider 是可选元数据能力接口：底层 adapter 若实现（库 adapter / fake），
// Storage.List/Stat 走真目录列举/库 Meta；否则回退 Download+本地 stat（二进制优先）。
// 保持最小侵入：不扩展 Adapter 接口，用 type assertion 探测。
type metadataProvider interface {
	// List 返回 remotePath 下的单层条目（目录+文件混合，不递归子目录）。
	List(ctx context.Context, remotePath string) ([]ObjectMeta, error)
	// Meta 返回单个路径的元信息（isdir/mtime/size 来自库 Meta）。
	Meta(ctx context.Context, remotePath string) (*ObjectMeta, error)
}

// metadata 返回底层 adapter 的元数据能力（无则 nil）。
func (s *Storage) metadata() metadataProvider {
	if mp, ok := s.adapter.(metadataProvider); ok {
		return mp
	}
	// binaryAdapter 可能透传 Fallback 的库能力。
	if ba, ok := s.adapter.(*binaryAdapter); ok && ba.cfg.Fallback != nil {
		if mp, ok := ba.cfg.Fallback.(metadataProvider); ok {
			return mp
		}
	}
	return nil
}

// Stat 查询对象元数据。
// 优先走库 Meta（metadataProvider），否则回退 Download+本地 stat（二进制无库兜底时）。
func (s *Storage) Stat(ctx context.Context, key string) (*ObjectMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapPCSError(err)
	}
	remote, err := s.remotePath(key)
	if err != nil {
		return nil, err
	}
	if mp := s.metadata(); mp != nil {
		meta, mErr := mp.Meta(ctx, remote)
		if mErr != nil {
			return nil, mapPCSError(mErr)
		}
		if meta == nil {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		// 库 Meta 的 Key 是网盘绝对路径 → 归一为存储层相对 key。
		meta.Key = key
		return meta, nil
	}
	// 回退：临时下载后本地 stat（二进制无库兜底时）。
	tmp, err := os.CreateTemp(s.temp, "stat-*")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)
	if dlErr := s.adapter.Download(ctx, remote, tmpPath); dlErr != nil {
		return nil, mapPCSError(dlErr)
	}
	fi, err := os.Stat(tmpPath)
	if err != nil {
		return nil, mapPCSError(err)
	}
	// ETag 用文件 MD5（供 Put 复核比对）。
	h := md5.New() //nolint:gosec
	f, _ := os.Open(tmpPath)
	_, _ = io.Copy(h, f)
	f.Close()
	return &ObjectMeta{
		Key:     key,
		Size:    fi.Size(),
		ETag:    fmt.Sprintf("%x", h.Sum(nil)),
		ModTime: fi.ModTime(),
	}, nil
}

// Exists 判断对象是否存在。
func (s *Storage) Exists(ctx context.Context, key string) (bool, error) {
	_, err := s.Stat(ctx, key)
	if err == nil {
		return true, nil
	}
	// 上游库（BaiduPCS-Go）**没有类型化错误**，只能按文案判「不存在」（库文案即协议）。
	if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "不存在") { // sproxy:errtext-ok 上游无类型化错误
		return false, nil
	}
	return false, err
}

// directLinker 是可选直链能力断言（DirectURL 用；照 metadata() 模式透传 Fallback）。
func (s *Storage) directLinker() directLinkProvider {
	if dl, ok := s.adapter.(directLinkProvider); ok {
		return dl
	}
	// binaryAdapter 可能透传 Fallback 的库直链能力。
	if ba, ok := s.adapter.(*binaryAdapter); ok && ba.cfg.Fallback != nil {
		if dl, ok := ba.cfg.Fallback.(directLinkProvider); ok {
			return dl
		}
	}
	return nil
}

// DirectURL 返回 key 的下载直链（明文外部卷 302 跳转用）。ok=false = 底层不支持
// （无库会话/二进制-only）——调用方回落服务端转发；err = 定位失败（同样回落，
// 绝不暴露半截 URL）。dlink 自包含签名、短时有效、支持 Range，每次实时签发。
func (s *Storage) DirectURL(ctx context.Context, key string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", true, mapPCSError(err)
	}
	dl := s.directLinker()
	if dl == nil {
		return "", false, nil
	}
	remote, err := s.remotePath(key)
	if err != nil {
		return "", true, err
	}
	return dl.DirectLink(ctx, remote)
}

// List 列 prefix 下的单层条目（目录+文件混合，不递归子目录）。
// 优先走库 Meta（metadataProvider），否则回退 Download+本地 stat（二进制无库兜底时）。
func (s *Storage) List(ctx context.Context, prefix string) ([]ObjectMeta, error) {
	return s.list(ctx, prefix, true)
}

// ListWithMD5 用 `ls -l` **一次调用**枚举，并顺带给出 md5 与「不可靠」标志。
//
// 性能对比（2026-12-02 实测约束）：
//   - `List`（exactSizes=true）：3 万 blob ⇒ 每 50 个一次 `meta` ⇒ 600+ 次调用、20+ 分钟未完成；
//   - `ListWithMD5`：每目录一次 `ls -l` ⇒ 同范围约 2 分钟。
//
// ⚠️ 代价：Size 是 `ls -l` 的**人类可读近似值**（SizeSlack 已带上）⇒ 仅供
// 「按 md5 可靠性筛选」类用途；需要**字节精确 size** 时请用 `List`。
// 后端不支持该能力（如库 adapter）⇒ 回落 `List`（语义正确但慢）。
func (s *Storage) ListWithMD5(ctx context.Context, prefix string) ([]ObjectMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, mapPCSError(err)
	}
	remote, err := s.remotePath(prefix)
	if err != nil {
		return nil, err
	}
	lw, ok := s.adapter.(interface {
		ListWithMD5(context.Context, string) ([]ObjectMeta, error)
	})
	if !ok {
		return s.List(ctx, prefix)
	}
	metas, lErr := lw.ListWithMD5(ctx, remote)
	if lErr != nil {
		return nil, mapPCSError(lErr)
	}
	out := make([]ObjectMeta, 0, len(metas))
	for i := range metas {
		m := metas[i]
		m.Key = strings.TrimPrefix(m.Key, s.root)
		m.Key = strings.TrimPrefix(m.Key, "/")
		if m.Key == "" {
			m.Key = prefix
		}
		out = append(out, m)
	}
	return out, nil
}

// ListNames 轻量列举（不补精确 size）：metadataProvider 支持 ListNames 时走它，
// 否则回落 List（保持既有语义）。
func (s *Storage) ListNames(ctx context.Context, prefix string) ([]ObjectMeta, error) {
	return s.list(ctx, prefix, false)
}
