// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// external_upload_contract_test.go 是**生产写入面的能力契约测试**（2026-12-03）。
//
// 事故背景（真机实测）：写后校验依赖写入面提供两个可选能力，任一缺失都会**静默失效**：
//   - `files.UploadSinkFS.MetaFS()` —— 取底层 FS（否则校验直接 return nil）；
//   - `files.UploadSinkVerifier.VerifyKey()` —— 域侧 rel → 卷内键（否则 Stat 必然「不可见」，
//     把正确文件判成损坏并删除 + 上传 500）。
//
// 而单测替身（`metaCaptureSink`）**自带 MetaFS**、比生产形状更完整 ⇒ 缺陷在单测里不可见。
// 本测试直接对**生产类型**断言这两个能力，把「替身掩盖生产缺失」这一整类问题钉死。

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
)

// TestExternalUploadSink_CapabilityContract 生产写入面必须同时具备校验所需的两个可选能力。
func TestExternalUploadSink_CapabilityContract(t *testing.T) {
	t.Parallel()
	var sink files.UploadSink = &externalUploadSink{}

	if _, ok := files.AssertUploadSinkFS(sink); !ok {
		t.Fatal("externalUploadSink 必须实现 files.UploadSinkFS（MetaFS）：" +
			"否则写后校验在外部卷上完全不执行，且 sidecar meta 恒被跳过")
	}
	ver, ok := any(sink).(files.UploadSinkVerifier)
	if !ok {
		t.Fatal("externalUploadSink 必须实现 files.UploadSinkVerifier（VerifyKey）：" +
			"否则校验会用域侧 rel 去卷 FS 上查，必然「不可见」⇒ 删掉正确文件 + 上传 500")
	}
	// VerifyKey 的语义：返回卷内键（非空）。
	if k, ok := ver.VerifyKey("user/a.bin"); ok && k == "" {
		t.Fatal("VerifyKey 返回 ok 时键不得为空")
	}
}
