// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestCacheVerifyStat_NilEntryIsIndeterminate 锁定：后端 Stat 返回**空条目**时不得当作
// 「远端不存在」（sync.FS 契约缺失必须用 fs.ErrNotExist 表达）。生产实测 baidupcs 对存在的
// 密文 blob 可能返回空条目 ⇒ 若映射成 ErrNotExist，核对会误删有效缓存。
func TestCacheVerifyStat_NilEntryIsIndeterminate(t *testing.T) {
	t.Parallel()
	views := &stubVerifyViews{entry: nilEntryFS{}}
	stat := cacheVerifyStat(views)
	_, _, err := stat(t.Context(), cache.EntryRef{Volume: "v", Path: "s/x/blob"})
	if err == nil {
		t.Fatal("空条目必须返回错误（不可判定），而不是 (0,nil)")
	}
	if errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("空条目不得伪装成不存在：%v", err)
	}
}

// nilEntryFS 是「Stat 返回空条目且无错误」的替身（模拟不可靠的外部后端）。
type nilEntryFS struct{ syncpkg.FS }

func (nilEntryFS) Stat(context.Context, string) (*syncpkg.Entry, error) { return nil, nil }
