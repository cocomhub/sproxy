// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// external_source_meta_memo_test.go 钉住「一次下载请求只读一次 sidecar」。
//
// 背景（对 master 的对抗审查）：`.meta` sidecar 被缓存策略**内置排除**（非 user 桶 +
// `.meta` 后缀双重排除），因此每次 `FileMeta` 都是一次**远端读**。而一次 `/download`
// 的 `Stat` 与 `Open` 各要一次 FileMeta（`Stat` 取逻辑 mtime、`Open` 包装逐分块校验）
// ⇒ 内容全命中本地缓存时仍付两次远端往返。请求内的 memo 把它压到一次。
//
// 注意 memo 的作用域：`externalDownloadSource` 每次解析下载路径时新建（`newExternalSource`
// 在 `resolveDownloadPath` 内调用），所以缓存只在**本次请求**内有效——不会跨请求陈旧
// （跨请求的 sidecar 缓存需要与主条目同寿命的绑定语义，属另一件事）。

import (
	"context"
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// TestExternalDownloadSource_FileMetaReadOncePerRequest 锁定 Stat 与 Open 共用一次 sidecar 读。
func TestExternalDownloadSource_FileMetaReadOncePerRequest(t *testing.T) {
	t.Parallel()
	var calls int
	want := &meta.FileMeta{Size: 3, MTime: "2026-11-30T00:00:00Z", TotalSHA256: "abc"}
	src := &externalDownloadSource{
		rel: "a.bin", size: 3,
		fileMeta: func(context.Context, string) (*meta.FileMeta, error) {
			calls++
			return want, nil
		},
	}
	if _, err := src.Stat(context.Background()); err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if _, err := src.cachedFileMeta(context.Background()); err != nil {
		t.Fatalf("cachedFileMeta: %v", err)
	}
	if _, ok := src.Checksum(context.Background()); !ok {
		t.Fatal("Checksum 应可用")
	}
	if calls != 1 {
		t.Fatalf("sidecar 读取次数 = %d，want 1（同请求内必须复用）", calls)
	}
}

// TestExternalDownloadSource_FileMetaErrorAlsoMemoized 错误同样只读一次（失败不放大往返）。
func TestExternalDownloadSource_FileMetaErrorAlsoMemoized(t *testing.T) {
	t.Parallel()
	var calls int
	boom := errors.New("sidecar 不可读")
	src := &externalDownloadSource{
		rel: "a.bin", size: 1,
		fileMeta: func(context.Context, string) (*meta.FileMeta, error) {
			calls++
			return nil, boom
		},
	}
	for range 3 {
		if _, err := src.cachedFileMeta(context.Background()); !errors.Is(err, boom) {
			t.Fatalf("应原样返回错误，got %v", err)
		}
	}
	if calls != 1 {
		t.Fatalf("失败后仍重复读 sidecar：calls=%d", calls)
	}
}

// TestExternalDownloadSource_NoFileMetaReaderIsNoop 无 meta 能力时不得触碰 memo（保持 nil 直通）。
func TestExternalDownloadSource_NoFileMetaReaderIsNoop(t *testing.T) {
	t.Parallel()
	src := &externalDownloadSource{rel: "a.bin", size: 1}
	if fm, err := src.cachedFileMeta(context.Background()); fm != nil || err != nil {
		t.Fatalf("无 fileMeta 时应返回 (nil,nil)：%+v %v", fm, err)
	}
	if _, ok := src.Checksum(context.Background()); ok {
		t.Fatal("无 meta 能力时 Checksum 必须 ok=false（不伪造）")
	}
}
