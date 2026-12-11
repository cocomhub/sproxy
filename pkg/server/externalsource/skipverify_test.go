// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalsource

// skipverify_test.go —— `skip_verify` 对外部卷下载同口径生效（迁移自装配根
// `pkg/server/backup_prefix_test.go`，2026-12-11；归属依据：断言的是 `NewExternalSource`）。

import (
	"context"
	"io"
	"os"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestNewExternalSource_SkipVerifyDisablesFileMeta skip_verify=true ⇒ 不注入 FileMeta
// （此前该开关仅本地卷/转存消费）。
func TestNewExternalSource_SkipVerifyDisablesFileMeta(t *testing.T) {
	t.Parallel()
	e := &syncpkg.Entry{Size: 1}
	s := NewExternalSource(&noopFS{}, "k", e, true)
	if s.HasFileMeta() {
		t.Fatal("skip_verify=true 应禁用 FileMeta 注入")
	}
	s2 := NewExternalSource(&noopFS{}, "k", e, false)
	if s2 == nil {
		t.Fatal("非 skip 应返回 source")
	}
}

// noopFS 是只满足 `sync.FS` 接口的最小替身（本用例不触达任何方法）。
type noopFS struct{}

func (noopFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) { return nil, nil }
func (noopFS) Stat(context.Context, string) (*syncpkg.Entry, error)     { return nil, nil }
func (noopFS) OpenRead(context.Context, string) (io.ReadCloser, error)  { return nil, os.ErrNotExist }
func (noopFS) WriteFile(context.Context, syncpkg.LogicalKey, string, io.Reader, int64, int64) error {
	return nil
}
func (noopFS) Rename(context.Context, string, string) error { return nil }
func (noopFS) Delete(context.Context, string) error         { return nil }
func (noopFS) MakeDir(context.Context, string) error        { return nil }
