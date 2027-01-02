// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// complete_and_copy_helpers_test.go 补齐 s3 低覆盖辅助分支：
//   - s3CompleteWriteParts（50%）：part 缺失 / ETag 不匹配（临时文件清理、part 保留）/ 成功拼接 /
//     目标创建失败；
//   - finalizeCompletedParts（63.6%）：成功删除 + sidecar 删除失败仅告警、part 删除失败返回 false；
//   - readCopyPartBytes（61.1%）：区间切片 / 空长度 / 超长短读 ErrUnexpectedEOF / 缺失文件；
//   - listSessionParts（85%）：chunk 桶缺失报错 / 只挑本会话 part / 数值升序 / sidecar ETag 优先。

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestS3CompleteWriteParts_Branches(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	if err := f.root.MkdirAll("chunk", 0o755); err != nil {
		t.Fatalf("MkdirAll(chunk): %v", err)
	}
	uploadID := "up-write"
	plan := &s3CompletePlan{root: f.root, uploadID: uploadID, parts: []CompletePart{{PartNumber: 1, ETag: "x"}}}

	// part 缺失 ⇒ 400 + 清理临时文件。
	w := httptest.NewRecorder()
	if _, _, ok := f.svc.s3CompleteWriteParts(w, plan); ok || w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "part 1 缺失") {
		t.Fatalf("part 缺失应 400，got ok=%v code=%d body=%s", ok, w.Code, w.Body.String())
	}
	if f.exists(s3CompleteTempRel(uploadID)) {
		t.Fatal("失败后不应残留临时文件")
	}

	// ETag 不匹配 ⇒ 400 + 清理临时文件 + 保留 part（可重试）。
	data := []byte("part-one-content")
	partRel := f.partRel(uploadID, 1)
	f.writeRaw(partRel, data)
	plan.parts = []CompletePart{{PartNumber: 1, ETag: "deadbeef"}}
	w = httptest.NewRecorder()
	if _, _, ok := f.svc.s3CompleteWriteParts(w, plan); ok || w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "ETag 不匹配") {
		t.Fatalf("ETag 不匹配应 400，got ok=%v code=%d body=%s", ok, w.Code, w.Body.String())
	}
	if f.exists(s3CompleteTempRel(uploadID)) {
		t.Fatal("ETag 不匹配后不应残留临时文件")
	}
	if !f.exists(partRel) {
		t.Fatal("ETag 不匹配不得删除 part（需保留可重试）")
	}

	// 成功拼接：返回临时路径 + 各 part md5 原始字节，临时文件内容为拼接结果。
	plan.parts = []CompletePart{{PartNumber: 1, ETag: md5Hex(data)}}
	w = httptest.NewRecorder()
	tempRel, md5s, ok := f.svc.s3CompleteWriteParts(w, plan)
	if !ok || tempRel != s3CompleteTempRel(uploadID) || len(md5s) != 16 {
		t.Fatalf("拼接应成功: ok=%v temp=%q md5s=%d code=%d body=%s", ok, tempRel, len(md5s), w.Code, w.Body.String())
	}
	rc, oerr := f.root.Open(tempRel)
	if oerr != nil {
		t.Fatalf("打开临时拼接文件: %v", oerr)
	}
	got, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil || string(got) != string(data) {
		t.Fatalf("临时文件内容=%q err=%v want %q", got, rerr, data)
	}
	_ = f.root.Remove(tempRel)

	// 目标创建失败（临时路径被目录占用）⇒ 500。
	if err := f.root.MkdirAll(tempRel, 0o755); err != nil {
		t.Fatalf("MkdirAll(tempRel): %v", err)
	}
	w = httptest.NewRecorder()
	if _, _, ok := f.svc.s3CompleteWriteParts(w, plan); ok || w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "目标创建失败") {
		t.Fatalf("目标创建失败应 500，got ok=%v code=%d body=%s", ok, w.Code, w.Body.String())
	}
}

func TestFinalizeCompletedParts_Branches(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	uploadID := "up-final"
	led := f.svc.newS3PartLedger(testS3Owner, f.tenant)
	p1, p2 := f.partRel(uploadID, 1), f.partRel(uploadID, 2)
	f.writeRaw(p1, []byte("p1"))
	f.writeRaw(p2, []byte("p2"))
	// sidecar1 用非空目录占位 ⇒ root.Remove 失败（走「清理 sidecar 失败只告警」分支）。
	sidecar1 := MultipartPartETagRel(uploadID, "1")
	if err := f.root.MkdirAll(sidecar1+"/child", 0o755); err != nil {
		t.Fatalf("MkdirAll(sidecar): %v", err)
	}
	f.writeRaw(sidecar1+"/child/x", []byte("x"))

	plan := &s3CompletePlan{
		root: f.root, uploadID: uploadID, led: led,
		parts: []CompletePart{{PartNumber: 1}, {PartNumber: 2}},
	}
	if !f.svc.finalizeCompletedParts(plan) {
		t.Fatal("part 均删除成功时 finalize 应返回 true（sidecar 删除失败仅告警）")
	}
	if f.exists(p1) || f.exists(p2) {
		t.Fatal("finalize 后 part 应已删除")
	}

	// part 删除失败（非空目录占位）⇒ 返回 false（保留 meta 待清扫）。
	uploadID2 := "up-final-fail"
	p3 := f.partRel(uploadID2, 3)
	if err := f.root.MkdirAll(p3+"/child", 0o755); err != nil {
		t.Fatalf("MkdirAll(part3): %v", err)
	}
	f.writeRaw(p3+"/child/x", []byte("x"))
	plan2 := &s3CompletePlan{
		root: f.root, uploadID: uploadID2, led: f.svc.newS3PartLedger(testS3Owner, f.tenant),
		parts: []CompletePart{{PartNumber: 3}},
	}
	if f.svc.finalizeCompletedParts(plan2) {
		t.Fatal("part 删除失败时 finalize 应返回 false")
	}
}

func TestReadCopyPartBytes_Branches(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("a.bin", []byte("0123456789"))

	got, err := readCopyPartBytes(f.root, "user/a.bin", 2, 3)
	if err != nil || string(got) != "234" {
		t.Fatalf("区间读取不符: %q err=%v", got, err)
	}
	if got, err := readCopyPartBytes(f.root, "user/a.bin", 0, 0); err != nil || len(got) != 0 {
		t.Fatalf("长度 0 应返回空字节: %q %v", got, err)
	}
	if _, err := readCopyPartBytes(f.root, "user/a.bin", 0, 20); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("长度超过剩余应 ErrUnexpectedEOF，got %v", err)
	}
	if _, err := readCopyPartBytes(f.root, "user/a.bin", 8, 5); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("起点后剩余不足应 ErrUnexpectedEOF，got %v", err)
	}
	if _, err := readCopyPartBytes(f.root, "user/a.bin", 100, 1); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("起点越界应 ErrUnexpectedEOF，got %v", err)
	}
	if _, err := readCopyPartBytes(f.root, "user/missing.bin", 0, 1); err == nil {
		t.Fatal("缺失源文件应报错")
	}
}

func TestListSessionParts_ErrorAndSorting(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	// chunk 桶尚未创建 ⇒ 列举失败。
	if _, err := f.svc.listSessionParts(f.root, "up-none"); err == nil {
		t.Fatal("chunk 桶缺失应报错")
	}

	uploadID := "up-list"
	f.writeRaw(f.partRel(uploadID, 2), []byte("two"))
	f.writeRaw(f.partRel(uploadID, 1), []byte("one"))
	f.writeRaw(f.partRel("other-upload", 1), []byte("other"))
	f.svc.storePartETag(f.root, uploadID, "1", "etag-one")

	parts, err := f.svc.listSessionParts(f.root, uploadID)
	if err != nil {
		t.Fatalf("listSessionParts: %v", err)
	}
	if len(parts) != 2 || parts[0].Number != 1 || parts[1].Number != 2 {
		t.Fatalf("应只返回本会话 2 个 part 且按编号升序: %+v", parts)
	}
	if parts[0].ETag != "etag-one" {
		t.Fatalf("part1 应命中 sidecar ETag，got %q", parts[0].ETag)
	}
	if parts[1].ETag != md5Hex([]byte("two")) || parts[1].Size != 3 {
		t.Fatalf("part2 应回退重算 md5 且大小=3: %+v", parts[1])
	}
}
