// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"net/http"
	"testing"
)

// TestUploadPartCopy_RejectsSameSourceAndDestination 锁定文档契约（AWS 语义）：
// x-amz-copy-source 与目标对象为同一对象（同卷同键）⇒ 400，且不留下 part。
// 旧实现直接读源并落 part，返回 200。
func TestUploadPartCopy_RejectsSameSourceAndDestination(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	data := make([]byte, 1024)
	for i := range data {
		data[i] = byte(i)
	}
	f.writeUserFile("self.bin", data)
	uploadID := f.initiate("self.bin")
	rec := f.putPartCopy("self.bin", uploadID, 1, "/self.bin", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("源=目标 应 400，got %d body=%q", rec.Code, rec.Body.String())
	}
	if f.exists(f.partRel(uploadID, 1)) {
		t.Fatal("源=目标被拒时不得落 part")
	}
}
