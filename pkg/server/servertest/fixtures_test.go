// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package servertest_test

import (
	"bytes"
	"io"
	"os"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/servertest"
)

// 测试用固定 AK/SK（通用假数据）。
const (
	testAK = "ak-servertest-000000000000000000"
	testSK = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// TestRing 钉住夹具语义：单 AK 快照、expire=true 时**已过期**。
func TestRing(t *testing.T) {
	t.Parallel()

	alive := servertest.Ring(t, testAK, testSK, false)
	if len(alive) != 1 || alive[0].AK != testAK || len(alive[0].Entries) != 1 {
		t.Fatalf("Ring 快照 = %+v，want 单条 AK %q 且挂 1 个 SK", alive, testAK)
	}
	if exp := alive[0].Entries[0].ExpiresAt; !exp.IsZero() && exp.Before(time.Now()) {
		t.Fatalf("expire=false 不应过期，got %v", exp)
	}

	expired := servertest.Ring(t, testAK, testSK, true)
	if len(expired) != 1 || len(expired[0].Entries) != 1 {
		t.Fatalf("expire=true 快照结构不对: %+v", expired)
	}
	if exp := expired[0].Entries[0].ExpiresAt; exp.IsZero() || !exp.Before(time.Now()) {
		t.Fatalf("expire=true 必须已过期，got %v", exp)
	}
}

// TestEncryptedRoot 钉住夹具语义：写进去的内容在磁盘上是**密文**（读回仍为明文）。
func TestEncryptedRoot(t *testing.T) {
	t.Parallel()
	rt := servertest.EncryptedRoot(t)
	if !rt.IsEncrypted() {
		t.Fatal("夹具必须开启 at-rest 加密")
	}
	const rel = "meta/user/a.txt"
	if merr := rt.MkdirAll("meta/user", 0o755); merr != nil {
		t.Fatalf("MkdirAll: %v", merr)
	}
	w, err := rt.OpenFileEncrypted(rel, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("OpenFileEncrypted: %v", err)
	}
	if _, werr := w.Write([]byte("plaintext-marker")); werr != nil {
		_ = w.Close()
		t.Fatalf("Write: %v", werr)
	}
	if cerr := w.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	// 磁盘上是密文：直接读原始字节不应出现明文标记。
	if abs, ok := rt.Abs(rel); ok {
		raw, aerr := os.ReadFile(abs)
		if aerr == nil && bytes.Contains(raw, []byte("plaintext-marker")) {
			t.Fatal("磁盘内容不得是明文（at-rest 加密未生效）")
		}
	}
	rc, err := rt.OpenDecrypted(rel)
	if err != nil {
		t.Fatalf("OpenDecrypted: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, rerr := io.ReadAll(rc)
	_ = rerr
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "plaintext-marker" {
		t.Fatalf("读回 = %q", got)
	}
}
