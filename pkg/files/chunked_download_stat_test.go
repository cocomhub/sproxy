// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestChunkReadParams_CorruptEncryptedSizeFails 钉住：加密卷逻辑大小解析失败（损坏/截断
// 密文）时不得把 fileSize 当 0 返回 200 空文件；必须 500 让客户端重试/报错。
func TestChunkReadParams_CorruptEncryptedSizeFails(t *testing.T) {
	t.Parallel()
	env := newChunkedTestEnv(t)
	root := env.tnt.Root()
	if err := root.SetEncryption(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatalf("SetEncryption: %v", err)
	}
	if err := root.MkdirAll("user", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	abs, ok := root.Abs("user/bad.bin")
	if !ok {
		t.Fatal("Abs 失败")
	}
	if err := os.WriteFile(abs, []byte("not-a-cipherstream"), 0o600); err != nil {
		t.Fatalf("写损坏密文: %v", err)
	}
	_ = filepath.Separator
	svc := env.handlers(4)
	rec := httptest.NewRecorder()
	dp := DownloadPath{Filename: "bad.bin", Tenant: env.tnt, Rel: "user/bad.bin"}
	if _, _, ok := svc.chunkReadParams(rec, root, dp, 0, 4); ok {
		t.Fatal("损坏密文的逻辑大小解析失败时不应返回 ok")
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("状态=%d body=%s，want 500", rec.Code, rec.Body.String())
	}
}
