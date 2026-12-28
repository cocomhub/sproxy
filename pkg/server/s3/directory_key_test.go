// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"net/http"
	"testing"
)

// TestDirectoryKeyIsNotObject 锁定 S3 键空间扁平语义：目录前缀（有对象 `dir/...` 时路径 `dir`）
// 不是对象——HEAD/GET/GetObjectAttributes 一律 404，DELETE 幂等 204 且绝不删目录内容。
// 旧实现把目录当对象：HEAD 200（Content-Length=目录项大小）、GET 下发时读目录报错中断连接、
// DELETE 落到统一删内核报 500「文件校验失败」。
func TestDirectoryKeyIsNotObject(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("dir/inside.bin", []byte("keep-me"))

	for _, method := range []string{http.MethodHead, http.MethodGet} {
		rec := f.do(method, "/s3/dir", nil, true)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s 目录前缀键应 404（不是对象）, got %d", method, rec.Code)
		}
	}
	attr := f.doWithHeader(http.MethodGet, "/s3/dir?attributes=1", nil, true, "x-amz-object-attributes", "ObjectSize")
	if attr.Code != http.StatusNotFound {
		t.Fatalf("GetObjectAttributes 目录前缀键应 404, got %d body=%q", attr.Code, attr.Body.String())
	}
	del := f.do(http.MethodDelete, "/s3/dir", nil, true)
	if del.Code != http.StatusNoContent {
		t.Fatalf("DELETE 非对象键（目录前缀）应幂等 204, got %d body=%q", del.Code, del.Body.String())
	}
	if got := f.readUserFile(t, "dir/inside.bin"); got != "keep-me" {
		t.Fatalf("DELETE 目录前缀键不得删除目录内容, got %q", got)
	}
}
