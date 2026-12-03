// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// upload_hints_blobkind_test.go 钉住 2026-12 收敛的**边界**：
// `uploadBlob` 的 `DeferVerify` 只对 **meta blob** 置位，**数据 blob 必须保持即时复核**。
//
// 为什么需要这条反向用例：收敛的动机是「meta 上传在新目录树上必然拿不到 ETag ⇒ 3 次重试 ⇒ 500」，
// 于是让 meta 延迟校验（由读路径解密校验 + 卷级巡检兜底）。但 `uploadBlob` 同时服务**数据 blob**，
// 若把判定放宽成「全部 defer」，数据 blob 就失去上传后即时复核 —— 这是内容一致性红线。
// 只测「meta 带 defer」发现不了这种放宽 ⇒ 必须同时断言「数据不带」。

import (
	"bytes"
	"context"
	"path"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestUploadBlob_DataBlobKeepsImmediateVerify 数据 blob ⇒ DeferVerify 必须为 false。
func TestUploadBlob_DataBlobKeepsImmediateVerify(t *testing.T) {
	t.Parallel()
	base := syncpkg.NewLocalFS(t.TempDir(), nil)
	inner := &hintCapturingFS{FS: base}
	sfs, err := NewFS(inner, Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatal(err)
	}
	// 数据 blob 名（KindChunk）：用真实命名构造器，避免手写名字被误分类。
	dataName, nerr := shardseal.ChunkNameConv(bytes.Repeat([]byte{7}, 32), "group0000")
	if nerr != nil {
		t.Fatalf("ChunkNameConv: %v", nerr)
	}
	if kind := shardseal.ClassifyName(dataName); kind != shardseal.KindChunk {
		t.Fatalf("夹具失效：%q 应为 KindChunk，实际 %v", dataName, kind)
	}
	payload := bytes.Repeat([]byte("d"), 4<<10)
	if werr := sfs.uploadBlob(context.Background(), path.Join("ctr", dataName), payload, time.Now().Unix()); werr != nil {
		t.Fatalf("uploadBlob: %v", werr)
	}
	hints, keys := inner.snapshot()
	if len(hints) != 1 {
		t.Fatalf("应恰好捕获 1 次写入，实际 %d（keys=%v）", len(hints), keys)
	}
	if hints[0] {
		t.Fatalf("数据 blob %q 不得延迟校验（内容一致性红线：上传后必须即时复核）", keys[0])
	}
}

// TestUploadBlob_MetaBlobDefersVerify meta blob ⇒ DeferVerify 必须为 true（收敛目标）。
func TestUploadBlob_MetaBlobDefersVerify(t *testing.T) {
	t.Parallel()
	base := syncpkg.NewLocalFS(t.TempDir(), nil)
	inner := &hintCapturingFS{FS: base}
	sfs, err := NewFS(inner, Options{Algorithm: testAlgo, Secret: []byte("test-secret-key-32bytes-abcdefgh")})
	if err != nil {
		t.Fatal(err)
	}
	metaName, nerr := shardseal.MetaNameConv(bytes.Repeat([]byte{9}, 32), "group0000")
	if nerr != nil {
		t.Fatalf("MetaNameConv: %v", nerr)
	}
	if kind := shardseal.ClassifyName(metaName); kind != shardseal.KindFileMeta {
		t.Fatalf("夹具失效：%q 应为 KindFileMeta，实际 %v", metaName, kind)
	}
	payload := bytes.Repeat([]byte("m"), 4<<10)
	if werr := sfs.uploadBlob(context.Background(), path.Join("ctr", metaName), payload, time.Now().Unix()); werr != nil {
		t.Fatalf("uploadBlob: %v", werr)
	}
	hints, keys := inner.snapshot()
	if len(hints) != 1 || !hints[0] {
		t.Fatalf("meta blob 必须延迟校验（否则新目录树可见性滞后 ⇒ 写入 500）：keys=%v hints=%v", keys, hints)
	}
}
