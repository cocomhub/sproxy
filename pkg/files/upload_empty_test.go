// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"net/http"
	"strings"
	"testing"
)

// TestUpload_EmptyFileRejected400 锁定「0 字节上传 ⇒ 400 明确拒绝」。
//
// 真机回归（2026-12-11）：此前 0 字节落到写路径失败 ⇒ `500 保存文件失败`（用户/运维无从判断）；
// 分块路径一直是「不支持空文件」⇒ 两条路径语义必须一致。
func TestUpload_EmptyFileRejected400(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	rr := env.upload(t, "alice", "zero.txt", nil, sha256Hex(nil), 0)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("0 字节应 400，实际 %d：%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "0 字节") {
		t.Fatalf("错误文案应说明原因：%s", rr.Body.String())
	}
	// 1 字节仍可上传（不误伤）。
	if ok := env.upload(t, "alice", "one.txt", []byte("x"), sha256Hex([]byte("x")), 0); ok.Code != http.StatusOK {
		t.Fatalf("1 字节应成功，实际 %d：%s", ok.Code, ok.Body.String())
	}
}
