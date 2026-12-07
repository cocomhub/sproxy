// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package tlsx

// tlsx_test.go 钉住 CA 池构建的 fail-closed 判据（2026-12-05 收敛为唯一实现）。

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// selfSignedPEM 生成一份自签 CA 证书（测试用，密钥随用随弃；**不落库任何真实凭据**）。
func selfSignedPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "sproxy-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestCAPoolFromFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(path, selfSignedPEM(t), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	pool, err := CAPoolFromFile(path)
	if err != nil {
		t.Fatalf("有效 PEM CA 应成功: %v", err)
	}
	if pool == nil {
		t.Fatal("成功时必须返回非 nil 证书池")
	}
}

// TestCAPoolFromFile_FailClosed 锁定「绝不静默回落系统根池」：三种坏输入都必须报错。
func TestCAPoolFromFile_FailClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	cases := []struct {
		name string
		path string
		body string
	}{
		{"缺失文件", filepath.Join(dir, "missing.pem"), ""},
		{"非 PEM 内容", filepath.Join(dir, "plain.pem"), "not a pem at all"},
		{"PEM 但非证书", filepath.Join(dir, "block.pem"), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")}))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.body != "" {
				if err := os.WriteFile(tc.path, []byte(tc.body), 0o644); err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
			}
			pool, err := CAPoolFromFile(tc.path)
			if err == nil {
				t.Fatalf("坏输入必须报错（不得静默回落系统根池），got pool=%v", pool)
			}
			if pool != nil {
				t.Fatalf("失败时不得返回证书池, got %v", pool)
			}
			if !strings.Contains(err.Error(), "CA 文件") {
				t.Fatalf("错误信息应指明 CA 文件: %v", err)
			}
		})
	}
}
