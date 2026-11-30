// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"context"
	"errors"
	"io"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// statFailsRangeOKFS 模拟**外部后端 Stat 不可靠、但区间读可用**（生产实测：百度网盘对密文
// blob 的直接 Stat 可能返回「不存在」，而按父目录列举/Range 读是正常的）。
type statFailsRangeOKFS struct {
	*rangeFakeFS
	statErr error
}

func (f *statFailsRangeOKFS) Stat(context.Context, string) (*syncpkg.Entry, error) {
	return nil, f.statErr
}

// TestOpenRangeRead_StatFailureFailsOpen 锁定「远端大小探测失败时缓存必须 fail-open」：
//
// 生产实测（2026-11-30，secretdata over baidupcs）：启用缓存后读取既有文件失败：
// `secretdata: 范围读取失败（无 parity 可恢复，不回落整块）: cache: 范围读 "s/<blob>": file does not exist`
// —— 缓存层用 Stat 判大小，而外部后端 Stat 不可靠；同一路径禁用缓存后读取正常。
func TestOpenRangeRead_StatFailureFailsOpen(t *testing.T) {
	t.Parallel()
	data := make([]byte, 200)
	for i := range data {
		data[i] = byte(i % 251)
	}
	inner := &statFailsRangeOKFS{
		rangeFakeFS: &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{"blob": data})},
		statErr:     errors.New("stat 不可用（外部后端）"),
	}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v", Policy: wholePartPolicy(t)})

	rc, err := f.OpenRangeRead(context.Background(), "blob", 136, 32)
	if err != nil {
		t.Fatalf("Stat 不可判定时必须 fail-open 直读，got err=%v", err)
	}
	got, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil {
		t.Fatalf("读取: %v", rerr)
	}
	if len(got) != 32 || got[0] != data[136] {
		t.Fatalf("应直读请求区间，got len=%d first=%v", len(got), got[0])
	}
}
