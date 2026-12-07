// Copyright The Cocomhub Authors.
// SPDX-License-Identifier: Apache-2.0

package certmgr

import (
	"crypto/tls"
	"fmt"
)

// loadTLSConfig 是从证书/私钥文件构建 `*tls.Config` 的**唯一实现**。
//
// 为什么收敛（2026-12-05）：静态文件证书管理器与自签证书管理器的 `TLSConfig()`
// 逐字相同，只有错误文案的前缀不同（「加载文件证书失败」/「加载自签证书失败」）。
// 这类重复的危险在于**安全参数漂移**：`MinVersion` 或 mTLS 回调若只在一处更新，
// 另一个入口就会静默降级。
//
// label 只用于错误文案，不影响行为。
func loadTLSConfig(certFile, keyFile, label string, mTLSFn func(*tls.Config)) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	tc := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	if mTLSFn != nil {
		mTLSFn(tc)
	}
	return tc, nil
}
