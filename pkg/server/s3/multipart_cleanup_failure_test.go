// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"net/http"
	"testing"
	"time"
)

// makeStuckPart 在会话 part1 位置放非空目录（root.Remove 必然失败），制造「part 删除失败」。
func makeStuckPart(t *testing.T, f *testFixture, uploadID string) {
	t.Helper()
	rel := f.partRel(uploadID, 1)
	if err := f.root.MkdirAll(rel+"/child", 0o755); err != nil {
		t.Fatalf("MkdirAll(stuck part): %v", err)
	}
	f.writeRaw(rel+"/child/keep", []byte("x"))
}

// TestMultipartAbort_PartRemoveFailureKeepsMetaForRetry：abort 删除某 part 失败时必须
// 保留会话 meta 并回 500（否则 meta 被删 → 残留 part 永久成为无主垃圾，清扫器也找不到
// 会话入口，记账永不释放）。旧实现忽略删除失败仍删 meta 并回 204。
func TestMultipartAbort_PartRemoveFailureKeepsMetaForRetry(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	const key = "EXAMPLE-mp.bin"
	uploadID := f.initiate(key)
	makeStuckPart(t, f, uploadID)
	rec := f.abortSession(key, uploadID)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("part 删除失败 abort status=%d want 500 body=%q", rec.Code, rec.Body.String())
	}
	if !f.exists(f.metaRel(uploadID)) {
		t.Fatal("part 删除失败时必须保留会话 meta（供清扫重试；否则残留 part 永久无主）")
	}
	if !f.exists(f.partRel(uploadID, 1) + "/child/keep") {
		t.Fatal("删除失败的 part 内容应保留")
	}
}

// TestSweepStaleMultipart_PartRemoveFailureKeepsMetaForRetry：过期清扫遇到 part 删除失败
// 不得删除 meta（否则下次清扫失去入口），且不得把该会话计为已清扫；meta 保留后可重试。
func TestSweepStaleMultipart_PartRemoveFailureKeepsMetaForRetry(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	uploadID := f.initiate("EXAMPLE-stale.bin")
	makeStuckPart(t, f, uploadID)
	f.ageFile(f.metaRel(uploadID), 25*time.Hour)
	if swept := f.svc.SweepStaleMultipart(f.root); swept != 0 {
		t.Fatalf("part 删除失败的会话不得计入已清扫，swept=%d want 0", swept)
	}
	if !f.exists(f.metaRel(uploadID)) {
		t.Fatal("part 删除失败时必须保留 meta 供下次清扫重试")
	}
	if !f.exists(f.partRel(uploadID, 1) + "/child/keep") {
		t.Fatal("删除失败的 part 内容应保留")
	}
}
