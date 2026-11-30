// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"context"
	"io"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// staleSizeFS 模拟**外部后端 Stat 滞后/近似**（如百度网盘可见性延迟）：Stat 报小，实际字节可读。
type staleSizeFS struct {
	*rangeFakeFS
	reported int64
}

func (f *staleSizeFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	e, err := f.rangeFakeFS.Stat(ctx, p)
	if err != nil || e == nil {
		return e, err
	}
	e.Size = f.reported
	return e, nil
}

// TestOpenRangeRead_StaleRemoteSizeFailsOpen 锁定「远端大小不可信时缓存必须 fail-open」：
//
// 生产实测（2026-11-30，WSL + 百度网盘）：刚写入的密文 blob 经缓存装饰器读取时，
// 远端 Stat 报的大小小于实际（可见性滞后）⇒ 旧的硬性越界校验把**本来可读**的读变成失败：
// `secretdata: 范围读取失败（无 parity 可恢复，不回落整块）: cache: 区间 [136,+32) 越出文件大小 N`；
// 同一路径禁用缓存后读取正常。缓存是加速层，故障必须 fail-open（设计口径），不得制造读失败。
func TestOpenRangeRead_StaleRemoteSizeFailsOpen(t *testing.T) {
	t.Parallel()
	data := make([]byte, 200)
	for i := range data {
		data[i] = byte(i)
	}
	inner := &staleSizeFS{rangeFakeFS: &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{"blob": data})}, reported: 100}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v", Policy: wholePartPolicy(t)})

	rc, err := f.OpenRangeRead(context.Background(), "blob", 136, 32)
	if err != nil {
		t.Fatalf("远端大小滞后时必须 fail-open 直读，got err=%v", err)
	}
	got, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil {
		t.Fatalf("读取: %v", rerr)
	}
	if len(got) != 32 {
		t.Fatalf("应返回 32 字节，got %d", len(got))
	}
	for i := range got {
		if got[i] != data[136+i] {
			t.Fatalf("字节 %d 不一致", i)
		}
	}
}
