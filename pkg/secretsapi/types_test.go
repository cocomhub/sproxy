// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretsapi_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/secretsapi"
)

// TestWireShape 钉住密钥创建响应：`value` 必须能被客户端读到（omitempty 但非空时出现），
// `message` 缺省时不出现。
func TestWireShape(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(secretsapi.SecretCreateResponse{
		Name: "k1", Value: "material", Origin: "random",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"name":"k1","value":"material","origin":"random"}`
	if string(b) != want {
		t.Fatalf("SecretCreateResponse 线上形状漂移：\n got=%s\nwant=%s", b, want)
	}
	if !strings.Contains(string(b), `"value":"material"`) {
		t.Fatal("value 必须出现在 JSON 中（否则客户端拿不到唯一一次可见的密钥）")
	}
}
