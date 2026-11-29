// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"context"
	"errors"
	"fmt"
	"io"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// errLocalPermission 是测试用的非磁盘级本地错误（局部失败，不得禁用整盘）。
var errLocalPermission = errors.New("local permission denied")

// wrapLocalErr 模拟「经 PathError 包裹的底层错误」（errors.Is 必须能下探）。
func wrapLocalErr(err error) error {
	return fmt.Errorf("local write: %w", err)
}

// nopReadFS 是最小 FS 实现：写穿测试只需要 inner 被构造出来，读写路径均不触达。
type nopReadFS struct{}

func (nopReadFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) { return nil, nil }
func (nopReadFS) Stat(context.Context, string) (*syncpkg.Entry, error)     { return nil, nil }
func (nopReadFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return nil, fmt.Errorf("open: %w", errors.New("not found"))
}
func (nopReadFS) WriteFile(context.Context, syncpkg.LogicalKey, string, io.Reader, int64, int64) error {
	return nil
}
func (nopReadFS) Rename(context.Context, string, string) error { return nil }
func (nopReadFS) Delete(context.Context, string) error         { return nil }
func (nopReadFS) MakeDir(context.Context, string) error        { return nil }
