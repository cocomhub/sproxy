// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"context"
	"io"
	"os"
	"strings"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

type extFS struct {
	files map[string]string
	dlink string // 非空 = 支持直链；空 = 不支持（模拟无会话）
}

func (f *extFS) ListDir(_ context.Context, p string) ([]syncpkg.Entry, error) { return nil, nil }
func (f *extFS) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	if _, ok := f.files[p]; !ok {
		return nil, nil
	}
	return &syncpkg.Entry{Name: p, Path: p, Size: int64(len(f.files[p])), MTime: 0}, nil
}
func (f *extFS) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	content, ok := f.files[p]
	if !ok {
		// not-exist 必须返回 os.ErrNotExist（项目约定，见 enclosure/region.go：卷 FS 的
		// 「不存在」统一 errors.Is(os/fs.ErrNotExist)）——容量账本 fsStore 据此区分
		// 「首次运行空账本」与「真读取错误」；io.ErrUnexpectedEOF 会被当读失败
		// ⇒ 账本判 corrupt ⇒ 拒写。
		return nil, os.ErrNotExist
	}
	return io.NopCloser(strings.NewReader(content)), nil
}
func (f *extFS) WriteFile(_ context.Context, key syncpkg.LogicalKey, p string, r io.Reader, _ int64, _ int64) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.files[p] = string(data)
	return nil
}
func (f *extFS) Rename(_ context.Context, from, to string) error { return nil }
func (f *extFS) Delete(_ context.Context, p string) error        { return nil }
func (f *extFS) MakeDir(_ context.Context, p string) error       { return nil }

// DirectURL 实现 DirectURLProvider（dlink 非空时支持）。
func (f *extFS) DirectURL(_ context.Context, relPath string) (string, bool, error) {
	if f.dlink == "" {
		return "", false, nil
	}
	if _, ok := f.files[relPath]; !ok {
		return "", true, os.ErrNotExist
	}
	return f.dlink, true, nil
}
func (f *extFS) OpenRangeRead(_ context.Context, p string, offset, size int64) (io.ReadCloser, error) {
	content, ok := f.files[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	if offset < 0 || offset+size > int64(len(content)) {
		return nil, io.ErrUnexpectedEOF
	}
	return io.NopCloser(strings.NewReader(content[offset : offset+size])), nil
}
