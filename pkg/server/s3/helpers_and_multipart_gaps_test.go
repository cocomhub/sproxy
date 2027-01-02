// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// helpers_and_multipart_gaps_test.go 补齐 s3 低覆盖辅助：
//   - isConflictError（0%）：直接/包装 HTTPError、非 HTTP、状态码互斥；并锁 errors.AsType 包装命中；
//   - copySourceLocation / copyPartSourceLocation（30%/31.2%）：默认卷成功/非法键/nil fallback/
//     命名卷未装配 Volumes；**回归：copyPartSourceLocation nil tnt 不 panic**；
//   - readBatchDeleteBody（36.4%）：Body nil 400 / 超上限 413 / 读取失败 400 / 成功；
//   - partETagOf（18.2%）与 storePartETag（50%）：sidecar 命中/缺失重算 md5/part 缺失空串/
//     空 sidecar 回落；sidecar 写入失败仅 Warn 不 panic。

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

func TestIsConflictError_TypeAndWrapped(t *testing.T) {
	t.Parallel()
	if isConflictError(nil) {
		t.Fatal("nil error 不应判冲突")
	}
	if isConflictError(errors.New("boom")) {
		t.Fatal("普通 error 不应判冲突")
	}
	conflict := &files.HTTPError{Status: http.StatusConflict, Message: "已存在"}
	if !isConflictError(conflict) {
		t.Fatal("409 HTTPError 应判冲突")
	}
	if !isConflictError(fmt.Errorf("包装: %w", conflict)) {
		t.Fatal("包装后的 409 应判冲突（errors.AsType）")
	}
	if isConflictError(&files.HTTPError{Status: http.StatusBadRequest}) {
		t.Fatal("400 不应判冲突")
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("读失败") }

func TestReadBatchDeleteBody_Branches(t *testing.T) {
	t.Parallel()
	svc := &Service{}

	// Body nil ⇒ 400。
	req := httptest.NewRequest(http.MethodPost, "/s3/b?delete=", nil)
	req.Body = nil
	rec := httptest.NewRecorder()
	if body, ok := svc.readBatchDeleteBody(rec, req); ok || body != nil || rec.Code != http.StatusBadRequest {
		t.Fatalf("nil body 应 400: body=%q ok=%v code=%d", body, ok, rec.Code)
	}

	// 超过上限 ⇒ 413。
	req = httptest.NewRequest(http.MethodPost, "/s3/b?delete=", strings.NewReader(strings.Repeat("x", maxDeleteObjectsBody+1)))
	rec = httptest.NewRecorder()
	if _, ok := svc.readBatchDeleteBody(rec, req); ok || rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超上限应 413，got ok=%v code=%d", ok, rec.Code)
	}

	// 读取失败（非 MaxBytesError）⇒ 400。
	req = httptest.NewRequest(http.MethodPost, "/s3/b?delete=", io.NopCloser(failingReader{}))
	rec = httptest.NewRecorder()
	if _, ok := svc.readBatchDeleteBody(rec, req); ok || rec.Code != http.StatusBadRequest {
		t.Fatalf("读取失败应 400，got ok=%v code=%d", ok, rec.Code)
	}

	// 成功返回原字节。
	req = httptest.NewRequest(http.MethodPost, "/s3/b?delete=", strings.NewReader("<Delete/>"))
	rec = httptest.NewRecorder()
	body, ok := svc.readBatchDeleteBody(rec, req)
	if !ok || string(body) != "<Delete/>" {
		t.Fatalf("成功读取不符: body=%q ok=%v code=%d", body, ok, rec.Code)
	}
}

func TestCopySourceLocations_BranchesAndNilTenant(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	svc := f.svc

	// 默认卷 + 合法 key：经 fallback 租户解析。
	root, rel := svc.copySourceLocation(testS3Owner, copySource{Key: "dir/a.txt"}, f.tenant)
	if root == nil || rel != "user/dir/a.txt" {
		t.Fatalf("默认卷源定位不符: root=%v rel=%q", root, rel)
	}
	// fallback 租户缺失/非法 key ⇒ fail-closed。
	if r2, rel2 := svc.copySourceLocation(testS3Owner, copySource{Key: "a.txt"}, nil); r2 != nil || rel2 != "" {
		t.Fatalf("nil fallback 应 fail-closed: %v %q", r2, rel2)
	}
	if r2, rel2 := svc.copySourceLocation(testS3Owner, copySource{Key: "../escape"}, f.tenant); r2 != nil || rel2 != "" {
		t.Fatalf("非法 key 应 fail-closed: %v %q", r2, rel2)
	}
	// 命名卷但未装配 Volumes ⇒ fail-closed。
	if r2, rel2 := svc.copySourceLocation(testS3Owner, copySource{Volume: "named", Key: "a.txt"}, f.tenant); r2 != nil || rel2 != "" {
		t.Fatalf("Volumes 未装配应 fail-closed: %v %q", r2, rel2)
	}

	// copyPartSourceLocation：默认卷成功 / 非法 key / nil 租户（回归：此前 nil 解引用 panic）。
	root, rel, ok := svc.copyPartSourceLocation(f.tenant, testS3Owner, copySource{Key: "dir/a.txt"})
	if !ok || root == nil || rel != "user/dir/a.txt" {
		t.Fatalf("part 源定位不符: root=%v rel=%q ok=%v", root, rel, ok)
	}
	if root, rel, ok := svc.copyPartSourceLocation(f.tenant, testS3Owner, copySource{Key: "../escape"}); ok || root != nil || rel != "" {
		t.Fatalf("part 非法 key 应 fail-closed: %v %q %v", root, rel, ok)
	}
	if root, rel, ok := svc.copyPartSourceLocation(nil, testS3Owner, copySource{Key: "a.txt"}); ok || root != nil || rel != "" {
		t.Fatalf("nil 租户应 fail-closed 不 panic: %v %q %v", root, rel, ok)
	}
	if root, rel, ok := svc.copyPartSourceLocation(f.tenant, testS3Owner, copySource{Volume: "named", Key: "a.txt"}); ok || root != nil || rel != "" {
		t.Fatalf("part 命名卷未装配 Volumes 应 fail-closed: %v %q %v", root, rel, ok)
	}
}

func TestPartETagSidecarAndFallback(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	uploadID := "upload-1"
	partRel := f.partRel(uploadID, 1)
	data := []byte("part-content")
	f.writeRaw(partRel, data)

	// sidecar 缺失 ⇒ 重算 part md5。
	if got, want := f.svc.partETagOf(f.root, uploadID, "1", partRel), md5Hex(data); got != want {
		t.Fatalf("sidecar 缺失应重算 md5: got=%q want=%q", got, want)
	}
	// 空 sidecar 同样回落重算。
	sidecarRel := MultipartPartETagRel(uploadID, "1")
	f.writeRaw(sidecarRel, nil)
	if got, want := f.svc.partETagOf(f.root, uploadID, "1", partRel), md5Hex(data); got != want {
		t.Fatalf("空 sidecar 应回落 md5: got=%q want=%q", got, want)
	}
	// storePartETag 写入后命中 sidecar。
	f.svc.storePartETag(f.root, uploadID, "1", "stored-etag")
	if got := f.svc.partETagOf(f.root, uploadID, "1", partRel); got != "stored-etag" {
		t.Fatalf("sidecar 应命中: got=%q", got)
	}
	// part 与 sidecar 均缺失 ⇒ 空串。
	if got := f.svc.partETagOf(f.root, uploadID, "9", f.partRel(uploadID, 9)); got != "" {
		t.Fatalf("part 缺失应空串，got %q", got)
	}

	// 写入失败（根已关闭）只 Warn，不 panic。
	closed, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = closed.Close() })
	if cerr := closed.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	f.svc.storePartETag(closed, uploadID, "1", "etag")
}
