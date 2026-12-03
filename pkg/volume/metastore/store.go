// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package metastore 提供卷的 meta sidecar 读写（**业务层**，基于 `sync.FS` 原语）。
//
// 分层约定（2026-12 用户裁定）：
//   - `pkg/sync` 是**原语层**，不因 meta 业务而扩张接口（`WriteFile`/`Rename`/`Delete`/
//     `OpenRead` 已足够）；
//   - meta 是**业务逻辑** ⇒ 收敛到 volume 层（本包），由它直接操作 FS；
//   - 本包**不依赖 `pkg/files`**：接口只搬运字节（`[]byte`），FileMeta 的 JSON 语义
//     由上层负责 ⇒ volume 层零耦合，也不会与 `pkg/volume` 父包成环。
//
// 写入是**原子替换**（用户建议的形态）：先写带版本后缀的临时名，成功后 `Rename` 覆盖
// 正式名；失败清理临时名。读路径只认正式名，故中间态对读者不可见。
//
// 为什么需要它：当前 `files.FileMetaPolicy` 的写入签名绑定 `*storage.Root`（只支持本地卷），
// 导致外部卷（baidupcs/s3）无法承载 meta；而它们其实都实现了 `sync.FS` 的写原语。
// 本包把"在哪写"与"写什么"解耦：调用方传哪个 FS，meta 就落在哪个卷；只读卷（pikpak/
// cluster 的 `Rename`/`Delete` 返回 errEgressReadOnly）由调用方改传**默认卷**的 FS 即可获得
// 「meta 落本地」的降级行为，**无需第二套实现**。

package metastore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strconv"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// ErrNotExist 表示该 rel 没有 meta（与"meta 损坏"区分：后者返回其它错误）。
var ErrNotExist = errors.New("metastore: meta 不存在")

// DefaultMaxBytes 是单份 meta 的读写上界（meta 正常为 KB 级；上限防注入/OOM）。
const DefaultMaxBytes = 8 << 20

// Store 是卷 meta 的读写抽象（按 rel 键）。
type Store interface {
	// Read 读取 rel 的 meta 字节；不存在返回 ErrNotExist（可 errors.Is 判定）。
	Read(ctx context.Context, rel string) ([]byte, error)
	// Write 原子写入 rel 的 meta（临时名 → Rename 覆盖）。
	Write(ctx context.Context, rel string, data []byte) error
	// Delete 删除 rel 的 meta；不存在视为成功（幂等）。
	Delete(ctx context.Context, rel string) error
}

// FSStore 是 `Store` 的**唯一实现**：任意 `sync.FS` + 路径前缀。
//
// prefix 决定 meta 的落点（例：`meta`、`<owner>/meta`）；rel 由调用方给（通常是含
// `user/` 前缀的相对路径）。最终路径 = `<prefix>/<rel>.meta`。
type FSStore struct {
	fs     syncpkg.FS
	prefix string
	// raw 为 true 时 **rel 即完整相对路径**（不追加前缀/后缀）——用于调用方已有自己的
	// 路径派生约定（如 `meta.MetaPath`：`meta/<sub>.meta`，`user/` 桶段被替换掉）。
	raw bool
	// maxBytes 是单份 meta 上界（<=0 ⇒ DefaultMaxBytes）。
	maxBytes int64
}

// NewFSStore 构造 Store。fs 为 nil 时返回 nil（调用方按"该卷不提供 meta"处理）。
func NewFSStore(fs syncpkg.FS, prefix string) *FSStore {
	if fs == nil {
		return nil
	}
	return &FSStore{fs: fs, prefix: path.Clean(prefix)}
}

// NewFSStoreRaw 构造「rel 即完整路径」的 Store（不追加前缀与 `.meta` 后缀）。
//
// 适用：调用方已有路径派生权威（如 `meta.MetaPath` 把 `user/` 桶替换为 `meta/`），
// 此时不能用 `NewFSStore` 的"前缀 + rel + .meta"约定——两者对同一 rel 会得到不同路径。
func NewFSStoreRaw(fs syncpkg.FS) *FSStore {
	if fs == nil {
		return nil
	}
	return &FSStore{fs: fs, raw: true}
}

// WithMaxBytes 覆盖单份 meta 上界（链式；<=0 保持默认）。
func (s *FSStore) WithMaxBytes(n int64) *FSStore {
	if s != nil && n > 0 {
		s.maxBytes = n
	}
	return s
}

func (s *FSStore) limit() int64 {
	if s.maxBytes > 0 {
		return s.maxBytes
	}
	return DefaultMaxBytes
}

// PathFor 返回 rel 的 meta 相对路径（`<prefix>/<rel>.meta`）。
// 导出供调用方做存在性探测/迁移比对（例如把旧形态文件搬到新路径）。
func (s *FSStore) PathFor(rel string) string {
	clean := path.Clean(path_ToSlash(rel))
	if clean == "." {
		clean = ""
	}
	if s.raw {
		return clean
	}
	return path.Join(s.prefix, clean) + ".meta"
}

// Read 读取 meta 字节。不存在 ⇒ ErrNotExist；损坏/超限 ⇒ 其它错误。
func (s *FSStore) Read(ctx context.Context, rel string) ([]byte, error) {
	if s == nil || s.fs == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotExist, rel)
	}
	rc, err := s.fs.OpenRead(ctx, s.PathFor(rel))
	if err != nil {
		if isNotExist(err) {
			return nil, fmt.Errorf("%w: %s", ErrNotExist, rel)
		}
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	data, rerr := io.ReadAll(io.LimitReader(rc, s.limit()+1))
	if rerr != nil {
		return nil, rerr
	}
	if int64(len(data)) > s.limit() {
		return nil, fmt.Errorf("metastore: meta 超上限（>%d B）: %s", s.limit(), rel)
	}
	return data, nil
}

// Write 原子写入：写 `<base>.<nano>.tmp` → Rename 覆盖 `<base>`。失败清理临时名。
func (s *FSStore) Write(ctx context.Context, rel string, data []byte) error {
	if s == nil || s.fs == nil {
		return errors.New("metastore: store 未装配")
	}
	if int64(len(data)) > s.limit() {
		return fmt.Errorf("metastore: meta 超上限（>%d B）: %s", s.limit(), rel)
	}
	base := s.PathFor(rel)
	tmp := base + "." + strconv.FormatInt(time.Now().UnixNano(), 10) + ".tmp"
	if err := s.fs.WriteFile(ctx, syncpkg.LogicalKey{}, tmp, bytes.NewReader(data), int64(len(data)), 0); err != nil {
		return fmt.Errorf("metastore: 写临时 meta 失败: %w", err)
	}
	if err := s.fs.Rename(ctx, tmp, base); err != nil {
		// best-effort 清理，避免中间态残留（用 WithoutCancel：调用方 ctx 取消也要清）。
		_ = s.fs.Delete(context.WithoutCancel(ctx), tmp)
		return fmt.Errorf("metastore: 提交 meta 失败（已尝试清理临时文件）: %w", err)
	}
	return nil
}

// Delete 删除 meta（不存在视为成功）。
func (s *FSStore) Delete(ctx context.Context, rel string) error {
	if s == nil || s.fs == nil {
		return nil
	}
	if err := s.fs.Delete(ctx, s.PathFor(rel)); err != nil && !isNotExist(err) {
		return err
	}
	return nil
}

// isNotExist 判定"不存在"（各 FS 可能返回 os.ErrNotExist / io.EOF / 自定义包装）。
func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, io.EOF) || errors.Is(err, ErrNotExist)
}

// path_ToSlash 是 filepath.ToSlash 的包装（避免在包内引入 filepath 依赖，同时兼容 Windows 反斜杠）。
func path_ToSlash(p string) string {
	out := []rune(p)
	for i, r := range out {
		if r == '\\' {
			out[i] = '/'
		}
	}
	return string(out)
}
