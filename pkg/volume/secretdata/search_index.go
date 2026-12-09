// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context"
	"path"
	"sort"
	"strings"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// ListAllEntries 从**内存索引**返回 prefix 子树内的全部文件/目录条目（可选能力，供搜索）。
//
// 这是 secretdata 对「持久化目录快照」的复用：索引本身由加密快照恢复/写穿维护，
// 搜索无需再逐目录远端列举。prefix 是卷内键空间前缀（如 `<owner>/user`）；返回条目的
// Path **相对 prefix**（与 ListDirView 的用户视图一致）。
func (s *SecretdataFS) ListAllEntries(ctx context.Context, prefix string) ([]syncpkg.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	prefix = strings.Trim(prefix, "/")
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]syncpkg.Entry, 0, len(s.index)+len(s.dirs))
	for rel, e := range s.index {
		if e == nil {
			continue
		}
		relOut, ok := trimIndexPrefix(rel, prefix)
		if !ok || relOut == "" {
			continue
		}
		entry := syncpkg.Entry{Name: path.Base(relOut), Path: relOut, Size: e.size, MTime: e.mtime}
		if sum := e.hotOrigSHA256(); sum != "" {
			entry.Checksum = sum
			entry.ChecksumType = "sha256"
		}
		out = append(out, entry)
	}
	for dir := range s.dirs {
		relOut, ok := trimIndexPrefix(dir, prefix)
		if !ok || relOut == "" {
			continue
		}
		out = append(out, syncpkg.Entry{Name: path.Base(relOut), Path: relOut, MTime: s.dirMTime[dir], IsDir: true})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// trimIndexPrefix 把索引完整路径裁剪为 prefix 之后的相对路径；不在 prefix 子树返回 false。
func trimIndexPrefix(rel, prefix string) (string, bool) {
	if prefix == "" {
		return strings.TrimPrefix(rel, "/"), true
	}
	if rel == prefix {
		return "", true
	}
	if !strings.HasPrefix(rel, prefix+"/") {
		return "", false
	}
	return strings.TrimPrefix(rel, prefix+"/"), true
}
