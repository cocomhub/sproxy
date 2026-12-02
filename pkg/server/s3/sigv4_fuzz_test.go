// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// sigv4_fuzz_test.go 给 SigV4 Authorization 头解析加 fuzz（2026-12，设计 §4.8）。
//
// 为什么选它：这是**外部攻击面**——任何客户端都能发任意 `Authorization` 头，
// 而 `sigV4Verify` 用手写字符串切分（`SplitSeq(...", ")` + `SplitN("=")` +
// `strings.Split(..., "/")`）解析凭证。手写解析器是典型的内存安全/panic 风险点
// （越界、无限循环、超长输入），且本仓此前 6 个 fuzz 目标全在内部协议上。
//
// 断言的是**不变量**（不是具体错误文案）：
//   - 任意输入都**不 panic**，且必定返回 error（未认证就不能成功）；
//   - 返回值 ak 只在极少数情况下非空，但**绝不能**在解析异常时返回成功。

import (
	"net/http"
	"strings"
	"testing"
)

func FuzzSigV4Verify(f *testing.F) {
	seeds := []string{
		"",
		"AWS4-HMAC-SHA256",
		"AWS4-HMAC-SHA256 ",
		"AWS4-HMAC-SHA256 Credential=ak/20260101/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=abc",
		"AWS4-HMAC-SHA256 Credential=a/b/c/d/e/f/g, SignedHeaders=, Signature=",
		"AWS4-HMAC-SHA256 Credential=//, SignedHeaders=;;;;, Signature=",
		"AWS4-HMAC-SHA256 Signature=, SignedHeaders=, Credential=",
		"AWS4-HMAC-SHA256 Credential=ak, SignedHeaders=x, Signature=y",
		"AWS4-HMAC-SHA256 Credential=ak/20260101/us-east-1/s3",
		"AWS4-HMAC-SHA256=" + strings.Repeat("A", 8192),
		"aws4-hmac-sha256 Credential=x",
		"Bearer token",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, auth string) {
		// svc 的 Credentials 为 nil：任何输入都必走「凭据表不可用」分支，
		// 不会触摸存储 —— 这让本 fuzz 只压解析路径（纯函数化）。
		svc := &Service{}
		req, err := http.NewRequest(http.MethodGet, "/s3/k", nil)
		if err != nil {
			t.Skip()
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}

		ak, verr := svc.sigV4Verify(req, nil)
		if verr == nil {
			t.Fatalf("任意输入都不应验签成功（未配置凭据），got ak=%q", ak)
		}
		if ak != "" {
			t.Fatalf("失败路径不应返回 AK，got %q", ak)
		}
	})
}
