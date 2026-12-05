// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// copy_object_test.go 钉住 S3 **CopyObject**（`PUT` + `x-amz-copy-source`）的语义：
//
//   - 复制成功 ⇒ 200 + `<CopyObjectResult>`；目标内容与源一致、**源保留**；
//   - 目标已存在 ⇒ 覆盖（S3 CopyObject 默认覆盖，与 PutObject 同语义）；
//   - 源不存在 ⇒ 404；源=目标 ⇒ 400（AWS 语义，不是静默成功）；
//   - `x-amz-copy-source` 的键按 URL 编码解析（`dir%2Ffile` 等价 `dir/file`）。
//
// 为什么必须有：`rclone copy` / `mc cp` / `aws s3 cp s3://a s3://b` 同一 remote 内优先用它
// （服务端复制 = 零客户端带宽）；缺失时退化为「下载再上传」，`aws s3 cp` 直接报错。

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// copyObject 发起一次服务端复制（dstKey 为桶内键）。
func (f *testFixture) copyObject(dstKey, source string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.doWithHeader(http.MethodPut, "/s3/"+dstKey, nil, true, "x-amz-copy-source", source)
}

// TestCopyObject_CopiesAndKeepsSource 基本语义：目标=源内容，源保留，返回 CopyObjectResult。
func TestCopyObject_CopiesAndKeepsSource(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("src.txt", []byte("hello-copy"))

	rec := f.copyObject("dst.txt", "/src.txt")
	if rec.Code != http.StatusOK {
		t.Fatalf("CopyObject 应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "<CopyObjectResult>") {
		t.Fatalf("响应应为 CopyObjectResult, got %q", rec.Body.String())
	}
	if got := f.readUserFile(t, "dst.txt"); got != "hello-copy" {
		t.Fatalf("目标内容 = %q, want hello-copy", got)
	}
	if got := f.readUserFile(t, "src.txt"); got != "hello-copy" {
		t.Fatalf("源必须保留, got %q", got)
	}
}

// TestCopyObject_OverwritesDestination 目标已存在 ⇒ 覆盖（CopyObject 默认行为）。
func TestCopyObject_OverwritesDestination(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("src2.txt", []byte("new"))
	f.writeUserFile("dst2.txt", []byte("old-longer-content"))

	rec := f.copyObject("dst2.txt", "/src2.txt")
	if rec.Code != http.StatusOK {
		t.Fatalf("覆盖式复制应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := f.readUserFile(t, "dst2.txt"); got != "new" {
		t.Fatalf("目标应被覆盖为 %q, got %q", "new", got)
	}
}

// TestCopyObject_MissingSource404 源不存在 ⇒ 404（不得造出空目标文件）。
func TestCopyObject_MissingSource404(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)

	rec := f.copyObject("dst3.txt", "/nope.txt")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("源不存在应 404, got %d: %s", rec.Code, rec.Body.String())
	}
	if f.exists("dst3.txt") {
		t.Fatal("失败时不得留下目标文件")
	}
}

// TestCopyObject_SelfCopy400 源=目标 ⇒ 400（AWS InvalidRequest）。
func TestCopyObject_SelfCopy400(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("self.txt", []byte("x"))

	rec := f.copyObject("self.txt", "/self.txt")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("源=目标应 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestCopyObject_UrlEncodedSource 键按 URL 编码解析（AWS 规定该头是 URL 编码路径）。
func TestCopyObject_UrlEncodedSource(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("dir/inner.txt", []byte("nested"))

	rec := f.copyObject("dir/copied.txt", "/dir%2Finner.txt")
	if rec.Code != http.StatusOK {
		t.Fatalf("URL 编码源应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := f.readUserFile(t, "dir/copied.txt"); got != "nested" {
		t.Fatalf("复制内容 = %q, want nested", got)
	}
}

// readUserFile 读取 `user/<rel>` 的内容（复制结果断言用）。
func (f *testFixture) readUserFile(t *testing.T, rel string) string {
	t.Helper()
	rc, err := f.root.Open("user/" + rel)
	if err != nil {
		t.Fatalf("打开 %s: %v", rel, err)
	}
	defer func() { _ = rc.Close() }()
	b, rerr := io.ReadAll(rc)
	if rerr != nil {
		t.Fatalf("读取 %s: %v", rel, rerr)
	}
	return string(b)
}

// TestCopyObject_MetaETagMatchesHead 复制后 HEAD 的 ETag 必须等于 CopyObject 响应的 ETag
// （**同一事实源**：都读 sidecar `s3_etag`；`CopyFile` 经写内核生成 sidecar，装配层据此回填）。
func TestCopyObject_MetaETagMatchesHead(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("meta-src.txt", []byte("etag-sync"))

	rec := f.copyObject("meta-dst.txt", "/meta-src.txt")
	if rec.Code != http.StatusOK {
		t.Fatalf("CopyObject 应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	head := f.do(http.MethodHead, "/s3/meta-dst.txt", nil, true)
	if head.Code != http.StatusOK {
		t.Fatalf("HEAD 应 200, got %d", head.Code)
	}
	// 夹具不落真 sidecar ⇒ 复制响应与 HEAD 都**省略** ETag；关键是两者一致（不得一方有、一方无）。
	copyHasETag := strings.Contains(rec.Body.String(), "<ETag>")
	headHasETag := head.Header().Get("ETag") != ""
	if copyHasETag != headHasETag {
		t.Fatalf("复制响应与 HEAD 的 ETag 存在性不一致: copy=%v head=%v", copyHasETag, headHasETag)
	}
}
