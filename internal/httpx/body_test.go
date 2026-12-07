// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package httpx

// body_test.go 钉住 `DrainAndVerifyBody` 的两条语义（2026-12-05 收敛为唯一实现）：
//  1. 必须**读尽** body（否则 SproxySig 的 EOF 哈希比对不触发 ⇒ 篡改被静默放行）；
//  2. 读取错误（bodyValidator 在 EOF 处报哈希不匹配）必须**上抛**给调用方拒绝请求；
//  3. nil body / nil request 安全（直调 handler 的测试路径）。

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// errBody 是「读到 EOF 时报错」的 body（模拟 bodyValidator 哈希不匹配）。
type errBody struct{ done bool }

func (e *errBody) Read(p []byte) (int, error) {
	if e.done {
		return 0, errors.New("body 哈希不匹配")
	}
	e.done = true
	return copy(p, "partial"), nil
}

func (e *errBody) Close() error { return nil }

func TestDrainAndVerifyBody(t *testing.T) {
	t.Parallel()

	t.Run("读尽 body 且无错", func(t *testing.T) {
		payload := strings.Repeat("x", 4096)
		req := &http.Request{Body: io.NopCloser(strings.NewReader(payload))}
		if err := DrainAndVerifyBody(req); err != nil {
			t.Fatalf("正常 body 不应报错: %v", err)
		}
		// 读尽：再次读应为 EOF（body 已被消费完）。
		buf := make([]byte, 1)
		if _, err := req.Body.Read(buf); err != io.EOF {
			t.Fatalf("body 应已被读尽, got err=%v", err)
		}
	})

	t.Run("哈希不匹配（EOF 处报错）必须上抛", func(t *testing.T) {
		req := &http.Request{Body: &errBody{}}
		if err := DrainAndVerifyBody(req); err == nil {
			t.Fatal("body 校验失败必须返回错误（调用方据此回 400）")
		}
	})

	t.Run("nil 安全", func(t *testing.T) {
		if err := DrainAndVerifyBody(nil); err != nil {
			t.Fatalf("nil request 应返回 nil, got %v", err)
		}
		if err := DrainAndVerifyBody(&http.Request{}); err != nil {
			t.Fatalf("nil body 应返回 nil, got %v", err)
		}
	})
}
