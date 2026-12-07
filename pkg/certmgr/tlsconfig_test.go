// Copyright The Cocomhub Authors.
// SPDX-License-Identifier: Apache-2.0

package certmgr

// tlsconfig_test.go 钉住两个证书管理器共用的 `loadTLSConfig`（2026-12-05 收敛）。
//
// 为什么值得单独钉：安全参数（`MinVersion`）与 mTLS 回调若只在一个入口更新，
// 另一个入口会**静默降级**。用例同时覆盖「加载失败时错误带上下文标签」。

import (
	"crypto/tls"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadTLSConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")
	if err := GenerateSelfSignedCert(certFile, keyFile); err != nil {
		t.Fatalf("GenerateSelfSignedCert: %v", err)
	}

	mtlsApplied := false
	tc, err := loadTLSConfig(certFile, keyFile, "加载测试证书失败", func(c *tls.Config) {
		mtlsApplied = true
		c.ClientAuth = tls.RequireAndVerifyClientCert
	})
	if err != nil {
		t.Fatalf("loadTLSConfig: %v", err)
	}
	if tc.MinVersion != tls.VersionTLS12 {
		t.Fatalf("MinVersion = %x, want TLS1.2（不得降级）", tc.MinVersion)
	}
	if len(tc.Certificates) == 0 {
		t.Fatal("必须装载证书")
	}
	if !mtlsApplied || tc.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatal("mTLS 回调必须被应用（两个管理器共用同一装配路径）")
	}
}

func TestLoadTLSConfig_MissingFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, err := loadTLSConfig(filepath.Join(dir, "nope.crt"), filepath.Join(dir, "nope.key"), "加载缺失证书失败", nil)
	if err == nil {
		t.Fatal("缺失证书文件必须报错")
	}
	if !strings.Contains(err.Error(), "加载缺失证书失败") {
		t.Fatalf("错误必须带上入口上下文: %v", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("错误链应保留底层 ErrNotExist: %v", err)
	}
}
