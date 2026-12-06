// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// multipart_list_test.go 钉住分块上传的**列举入口**：
//
//   - `GET ?uploadId=` → ListParts：断点续传必须看到「已上传哪些 part + 各自的 ETag」；
//     ETag 必须与当初 `PUT ?partNumber=` 返回的**一致**（否则客户端会认为分块变了而全量重传）；
//   - `GET ?uploads` → ListMultipartUploads：清理残留会话的唯一入口；
//   - 他人/不存在的会话 → 404（不泄露存在性）；会话完成后不再出现。

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
)

// TestListParts_ReturnsUploadedPartsWithSameETag part 清单与 ETag 必须与上传时一致。
func TestListParts_ReturnsUploadedPartsWithSameETag(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "dir/EXAMPLE-listparts.bin"
	uploadID := f.initiate(key)

	etags := map[int]string{}
	for _, num := range []int{1, 2} {
		rec := f.putPart(key, uploadID, num, []byte(fmt.Sprintf("part-%d", num)))
		if rec.Code != http.StatusOK {
			t.Fatalf("part%d = %d body=%q", num, rec.Code, rec.Body.String())
		}
		etags[num] = NormalizeETag(rec.Header().Get("ETag"))
	}

	// ETag **落盘**（不是 ListParts 时读回全部 part 重算：5 GiB 上传 ⇒ 读 5 GiB）。
	if !f.exists(MultipartPartETagRel(uploadID, "1")) {
		t.Fatalf("part ETag sidecar 未落盘（ListParts 将被迫重算整块）: %s", MultipartPartETagRel(uploadID, "1"))
	}

	rec := f.do(http.MethodGet, "/s3/"+key+"?uploadId="+uploadID, nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListParts 应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "<UploadId>"+uploadID+"</UploadId>") || !strings.Contains(body, "<Key>"+key+"</Key>") {
		t.Fatalf("ListParts 应回显 Key/UploadId: %q", body)
	}
	for _, num := range []int{1, 2} {
		want := fmt.Sprintf("<PartNumber>%d</PartNumber><ETag>&quot;%s&quot;</ETag>", num, etags[num])
		if !strings.Contains(body, want) {
			t.Fatalf("part%d 条目/ETag 不符（期望 %s）: %q", num, want, body)
		}
	}
	if !strings.Contains(body, "<IsTruncated>false</IsTruncated>") {
		t.Fatalf("未截断时应 false: %q", body)
	}

	// 分页：max-parts=1 ⇒ 截断 + NextPartNumberMarker。
	body = f.do(http.MethodGet, "/s3/"+key+"?uploadId="+uploadID+"&max-parts=1", nil, true).Body.String()
	if !strings.Contains(body, "<IsTruncated>true</IsTruncated>") {
		t.Fatalf("max-parts=1 应截断: %q", body)
	}
	if !strings.Contains(body, "<NextPartNumberMarker>1</NextPartNumberMarker>") {
		t.Fatalf("NextPartNumberMarker 应为 1: %q", body)
	}
	// 续页：跳过 part 1。
	body = f.do(http.MethodGet, "/s3/"+key+"?uploadId="+uploadID+"&max-parts=1&part-number-marker=1", nil, true).Body.String()
	if strings.Contains(body, "<PartNumber>1</PartNumber>") || !strings.Contains(body, "<PartNumber>2</PartNumber>") {
		t.Fatalf("part-number-marker 续页不符: %q", body)
	}
}

// TestListParts_UnknownSession404 不存在 / 不属于本 owner 的会话 ⇒ 404。
func TestListParts_UnknownSession404(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	if rec := f.do(http.MethodGet, "/s3/a.bin?uploadId=does-not-exist", nil, true); rec.Code != http.StatusNotFound {
		t.Fatalf("未知会话应 404, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestListMultipartUploads_ListsAndCleansUp 会话可列举；abort 后消失。
func TestListMultipartUploads_ListsAndCleansUp(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	id1 := f.initiate("dir/one.bin")
	id2 := f.initiate("dir/two.bin")

	body := f.do(http.MethodGet, "/s3/?uploads", nil, true).Body.String()
	for _, want := range []string{id1, id2, "<Key>dir/one.bin</Key>", "<Key>dir/two.bin</Key>"} {
		if !strings.Contains(body, want) {
			t.Fatalf("ListMultipartUploads 缺 %q: %q", want, body)
		}
	}
	if !strings.Contains(body, "<IsTruncated>false</IsTruncated>") {
		t.Fatalf("未截断时应 false: %q", body)
	}

	// prefix 过滤。
	body = f.do(http.MethodGet, "/s3/?uploads&prefix=dir/one", nil, true).Body.String()
	if !strings.Contains(body, id1) || strings.Contains(body, id2) {
		t.Fatalf("prefix 过滤不符: %q", body)
	}

	// abort 后不再出现在列表里。
	if rec := f.do(http.MethodDelete, "/s3/dir/one.bin?uploadId="+id1, nil, true); rec.Code != http.StatusNoContent {
		t.Fatalf("abort 应 204, got %d", rec.Code)
	}
	body = f.do(http.MethodGet, "/s3/?uploads", nil, true).Body.String()
	if strings.Contains(body, id1) {
		t.Fatalf("abort 后不应再列出会话: %q", body)
	}
}

// TestListMultipartUploads_Pagination max-uploads 截断 + key-marker 续页。
func TestListMultipartUploads_Pagination(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	for i := range 3 {
		f.initiate("k" + strconv.Itoa(i) + ".bin")
	}
	body := f.do(http.MethodGet, "/s3/?uploads&max-uploads=2", nil, true).Body.String()
	if !strings.Contains(body, "<IsTruncated>true</IsTruncated>") {
		t.Fatalf("max-uploads=2 应截断: %q", body)
	}
	next := extractXMLTag(t, body, "NextKeyMarker")
	if next == "" {
		t.Fatalf("截断时应给 NextKeyMarker: %q", body)
	}
	body = f.do(http.MethodGet, "/s3/?uploads&max-uploads=2&key-marker="+next, nil, true).Body.String()
	if strings.Contains(body, "<Key>k0.bin</Key>") || strings.Contains(body, "<Key>k1.bin</Key>") {
		t.Fatalf("续页不得重复已返回的键: %q", body)
	}
	if !strings.Contains(body, "<Key>k2.bin</Key>") {
		t.Fatalf("续页应包含剩余键: %q", body)
	}
}

// TestListParts_CompletedSession404 会话完成后 part 与 meta 一并清理 ⇒ 404。
func TestListParts_CompletedSession404(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "dir/EXAMPLE-done.bin"
	uploadID := f.initiate(key)
	rec := f.putPart(key, uploadID, 1, []byte("hello"))
	if rec.Code != http.StatusOK {
		t.Fatalf("part 上传失败: %d", rec.Code)
	}
	c := f.complete(key, uploadID, []CompletePart{{PartNumber: 1, ETag: rec.Header().Get("ETag")}})
	if c.Code != http.StatusOK {
		t.Fatalf("complete 失败: %d %s", c.Code, c.Body.String())
	}
	if rec := f.do(http.MethodGet, "/s3/"+key+"?uploadId="+uploadID, nil, true); rec.Code != http.StatusNotFound {
		t.Fatalf("完成后 ListParts 应 404, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestListParts_ForeignSession404 **他人会话**必须 404（存在性不泄露），且不得列举他人 part。
func TestListParts_ForeignSession404(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	// 手工造一个属于 other-owner 的会话（含 1 个 part + ETag sidecar）。
	const foreignID = "foreignsession0001"
	f.writeRaw("chunk/"+MultipartPartPrefix+foreignID+".meta", []byte("OTHEROWNER\nsecret.bin"))
	f.writeRaw("chunk/"+MultipartPartPrefix+foreignID+storage.PartSuffix+"1", []byte("secret-part"))
	f.writeRaw(MultipartPartETagRel(foreignID, "1"), []byte("deadbeef"))

	rec := f.do(http.MethodGet, "/s3/secret.bin?uploadId="+foreignID, nil, true)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("他人会话应 404, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret-part") || strings.Contains(rec.Body.String(), "deadbeef") {
		t.Fatalf("404 响应不得泄露他人 part 信息: %q", rec.Body.String())
	}

	// ListMultipartUploads 也不得列出他人会话。
	body := f.do(http.MethodGet, "/s3/?uploads", nil, true).Body.String()
	if strings.Contains(body, foreignID) || strings.Contains(body, "secret.bin") {
		t.Fatalf("列表不得包含他人会话: %q", body)
	}
}

// TestUploadPart_UnknownSession404 **未知会话的 part 上传必须 404**（2026-12-04 真机 E2E 抓到）。
//
// 缺陷：`PUT ?partNumber&uploadId` 此前只校验参数形态 ⇒ 对任意 uploadId 都写 part。
// 这些 part 不与任何会话 meta 关联，而孤儿清扫与 abort 都以 meta 为入口
// ⇒ **永久残留**（占磁盘与配额，没有任何路径能回收）。
func TestUploadPart_UnknownSession404(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)

	rec := f.do(http.MethodPut, "/s3/dir/x.bin?uploadId=never-inited&partNumber=1", []byte("data"), true)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知会话的 part 上传应 404, got %d: %s", rec.Code, rec.Body.String())
	}
	if f.exists("chunk/" + MultipartPartPrefix + "never-inited" + storage.PartSuffix + "1") {
		t.Fatal("未知会话不得落盘 part（会成为无法回收的孤儿）")
	}

	// 会话存在但 key 不匹配 ⇒ 同样 404（防止把 part 写到别的对象名下）。
	uploadID := f.initiate("dir/real.bin")
	rec = f.do(http.MethodPut, "/s3/dir/other.bin?uploadId="+uploadID+"&partNumber=1", []byte("data"), true)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("key 不匹配应 404, got %d: %s", rec.Code, rec.Body.String())
	}
	// 正确 key ⇒ 200。
	rec = f.do(http.MethodPut, "/s3/dir/real.bin?uploadId="+uploadID+"&partNumber=1", []byte("data"), true)
	if rec.Code != http.StatusOK {
		t.Fatalf("匹配会话应 200, got %d: %s", rec.Code, rec.Body.String())
	}
}
