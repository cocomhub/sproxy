// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// external_upload_metafs_test.go 锁定「外部卷写入面必须暴露 FS」（2026-12-03）。
//
// 缺陷：`externalUploadSink` 未实现 `files.UploadSinkFS.MetaFS()`，导致同一根因的两个后果：
//  1. `writeExternalMetaSidecar` 恒 Warn+跳过 ⇒ 外部卷 sidecar meta 从未写；
//  2. 写后校验 `uploadSinkFS(route.Sink)` 恒 nil ⇒ **外部卷上完全不校验**（能力空转，
//     而单测用的是自带 MetaFS 的替身，所以测一直是绿的）。

import (
	"context"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestExternalUploadSink_ExposesMetaFS 写入面必须能取到底层 FS。
func TestExternalUploadSink_ExposesMetaFS(t *testing.T) {
	t.Parallel()
	inner := syncpkg.NewLocalFS(t.TempDir(), nil)
	sink := &externalUploadSink{fs: inner}
	if sink.MetaFS() == nil {
		t.Fatal("externalUploadSink 必须暴露 MetaFS（否则写后校验与 sidecar meta 全部空转）")
	}
	if sink.MetaFS() != inner {
		t.Fatal("MetaFS 必须返回卷视图 FS 本身（保证与读写同一装饰链）")
	}
	// 编译期/运行期双重断言：实现 UploadSinkFS。
	if _, ok := any(sink).(interface{ MetaFS() syncpkg.FS }); !ok {
		t.Fatal("必须实现 UploadSinkFS")
	}
	_ = context.Background
}
