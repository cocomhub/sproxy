// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package hashx

// hashx_test.go 钉住文件/流摘要的判据（2026-12-05 收敛为唯一实现）。
//
// 该能力此前在 4 处各写一份逐字相同的「os.Open + io.Copy(sha256) + hex」
// （`cmd/sclient`、`pkg/migrate`、`pkg/volume/ext/pikpak`、`pkg/cloud`，名字还各不相同）。

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wantHex 是 payload 的期望 sha256 hex（独立算法，不复用被测实现）。
func wantHex(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func TestSHA256File(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	payload := []byte("hello-sphere")
	path := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got, err := SHA256File(path)
	if err != nil {
		t.Fatalf("SHA256File: %v", err)
	}
	if got != wantHex(payload) {
		t.Fatalf("摘要 = %q, want %q", got, wantHex(payload))
	}
	// 小写 hex（跨语言/跨工具比较的口径）。
	if got != strings.ToLower(got) || len(got) != 64 {
		t.Fatalf("摘要必须是 64 位小写 hex: %q", got)
	}
}

func TestSHA256File_EmptyAndMissing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.bin")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	got, err := SHA256File(empty)
	if err != nil {
		t.Fatalf("空文件应成功: %v", err)
	}
	if got != wantHex(nil) {
		t.Fatalf("空文件摘要 = %q, want %q", got, wantHex(nil))
	}

	// 缺失文件：必须**上抛**（不得返回空摘要冒充成功）。
	if _, err := SHA256File(filepath.Join(dir, "nope.bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("缺失文件应返回 ErrNotExist, got %v", err)
	}
}

// errReader 在读到一半时报错（模拟磁盘/网络读失败）。
type errReader struct{ n int }

func (e *errReader) Read(p []byte) (int, error) {
	if e.n > 0 {
		e.n--
		return copy(p, "half"), nil
	}
	return 0, errors.New("读失败")
}

func TestSHA256Reader_ErrorPropagates(t *testing.T) {
	t.Parallel()
	if _, err := SHA256Reader(&errReader{n: 2}); err == nil {
		t.Fatal("读失败必须上抛（不得返回半份摘要）")
	}
	got, err := SHA256Reader(strings.NewReader("hello-sphere"))
	if err != nil || got != wantHex([]byte("hello-sphere")) {
		t.Fatalf("流摘要 = %q err=%v, want %q", got, err, wantHex([]byte("hello-sphere")))
	}
}
