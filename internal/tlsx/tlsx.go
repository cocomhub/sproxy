// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package tlsx 承载 TLS 配置的**共享小物**（唯一实现），供主仓与各子 module 复用。
//
// 定位：零第三方依赖（仅标准库），语义是「纯函数 + fail-closed 校验」，不含连接/装配。
package tlsx

import (
	"crypto/x509"
	"fmt"
	"os"
)

// CAPoolFromFile 读取 PEM CA 文件并构建 x509 证书池。
//
// 语义（**fail-closed**）：文件读不到、或内容里没有任何有效 PEM 证书 ⇒ 返回错误。
// 绝不静默回落系统根池 —— 调用方配了自定义 CA 就是明确要求「只信这份 CA」，
// 静默回落到系统池会让本该失败的连接意外成功（安全语义反转）。
//
// 唯一实现（2026-12-05 收敛）：此前 `pkg/client`（SDK 侧）、`cmd/sclient` 工厂、
// `pkg/tunnel/hub` 联邦三处各写一份逐字相同的实现。
func CAPoolFromFile(path string) (*x509.CertPool, error) {
	pemData, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 CA 文件 %s: %w", path, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemData) {
		return nil, fmt.Errorf("CA 文件 %s 无有效 PEM 证书", path)
	}
	return pool, nil
}
